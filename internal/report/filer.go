package report

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptrace"
	"net/textproto"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/store"
)

// FiledPath takes an instance's requests: POST files one, GET lists those that it filed.
const FiledPath = Prefix + "requests"

const (
	// A page gives up a request without files after 15 s, and one with files after 5 min
	// (api.ts). The instance answers before that, so that the page hears what is known.
	fileTime   = 12 * time.Second
	uploadTime = 4*time.Minute + 30*time.Second
	// listApart is the least time between two lists: the builder takes one a second.
	listApart = 1100 * time.Millisecond
	// listKept is how long an answer is given to every page that asks.
	listKept  = 5 * time.Second
	maxAnswer = 1 << 20
	maxRows   = 50
)

// Filer files requests on the builder for the people at this instance's pages, and reads back
// the ones it filed. Nothing is kept here: without the builder's answer there is no request
// that anybody knows of, and the page keeps the text. What answers may be something else than
// the builder, so its words are never shown, and what it lists is checked.
type Filer struct {
	Server string       // as Sender's
	HTTP   *http.Client // the same
	Token  func() (string, error)

	once sync.Once
	turn chan struct{} // held by the one that lists
	// Of the last list: its answer, when it came, and how many creates had ended when it was asked.
	last  api.FiledList
	err   error
	ended time.Time
	seen  uint64

	creates atomic.Uint64 // that have ended, also without an answer
}

func (f *Filer) init() { f.once.Do(func() { f.turn = make(chan struct{}, 1) }) }

func say(code, why string) error { return &api.Error{Code: code, Message: why} }

var (
	errNoBuilder = say(api.CodeNoBuilder, "The builder can't be reached, so nothing was sent. What you typed stays in this page only: send it again later")
	errNoList    = say(api.CodeNoBuilder, "The builder can't be reached, so its answer to requests from here can't be shown")
	errNoAnswer  = say(api.CodeNoAnswer, "The builder didn't answer: it may or may not have the request")
	errListBusy  = say(api.CodeBusy, "The builder is busy with other calls of this instance, so its answer to requests from here can't be shown now")
	errBusy      = say(api.CodeBusy, "The builder is busy with other requests of this instance, and has not taken this one. Send it again in a moment")
)

// Create files in on the builder, from the page of unit ("": the instance's front). An error
// other than api.CodeNoAnswer means that nothing was filed.
func (f *Filer) Create(ctx context.Context, unit string, in api.CreateInput) (api.FiledResponse, error) {
	var out api.FiledResponse
	if in.Personal || len(in.Refs) > 0 {
		return out, say(api.CodeValidation, "a request from an instance can't be kept to one person's runner")
	}
	body, size, ct, err := form(unit, in)
	if err != nil {
		return out, err
	}
	limit := fileTime
	if len(in.Attachments) > 0 {
		limit = uploadTime
	}
	// A list that was asked before the end of this may not have it.
	defer f.creates.Add(1)
	status, data, sent, err := f.call(ctx, limit, http.MethodPost, body, size, ct)
	var e *api.Error
	switch {
	case errors.As(err, &e): // the token's file
		return out, e
	case err != nil && !sent:
		return out, errNoBuilder
	case err != nil:
		return out, errNoAnswer
	case status == http.StatusOK || status == http.StatusCreated:
		if json.Unmarshal(data, &out) != nil || !store.ValidID(out.ID) {
			return api.FiledResponse{}, errNoAnswer
		}
		out.Front = pageOf(out.Front)
		return out, nil
	case status >= 200 && status < 300: // no builder says this
		return out, errNoAnswer
	}
	code := codeOf(data)
	switch {
	case code == api.CodeBusy:
		return out, errBusy
	case status >= 500: // it can have failed after the request was filed
		return out, errNoAnswer
	case code == api.CodeTooManyOpen:
		return out, say(code, "This instance has as many open requests as it may have. Nothing was sent: once one of them is decided on the builder, send this again")
	case code == api.CodeTooManyToday:
		return out, say(code, "This instance has filed as many requests today as it may. Nothing was sent: send this again after midnight UTC")
	case code == api.CodeBadType:
		return out, say(code, "The builder doesn't take one of the files. Nothing was sent")
	case status == http.StatusRequestEntityTooLarge:
		return out, say(api.CodeTooLarge, "The builder, or the proxy before it, doesn't take so much at once. Nothing was sent: send less text, or fewer or smaller files")
	case code == api.CodeValidation && status == http.StatusBadRequest:
		return out, say(code, "The builder doesn't take this request. Nothing was sent. Either its text is too long, or the newest go-ahead gives this unit to another instance")
	}
	return out, refusal(status, code)
}

// Filed are the requests that this instance filed, newest first. Pages that ask at about the
// same time share one answer, but none gets one from before the end of the last create.
func (f *Filer) Filed(ctx context.Context) (api.FiledList, error) {
	f.init()
	select {
	case f.turn <- struct{}{}:
	case <-ctx.Done():
		return api.FiledList{}, errNoList
	}
	defer func() { <-f.turn }()
	if !f.ended.IsZero() && time.Since(f.ended) < listKept && f.seen == f.creates.Load() {
		return f.last, f.err
	}
	for try := 0; ; try++ {
		if wait := listApart - time.Since(f.ended); !f.ended.IsZero() && wait > 0 {
			select {
			case <-time.After(wait):
			case <-ctx.Done():
				return api.FiledList{}, errNoList
			}
		}
		seen := f.creates.Load()
		l, err := f.list(ctx)
		f.ended = time.Now()
		if errors.Is(err, errListBusy) && try == 0 { // another call was just before this one
			continue
		}
		if ctx.Err() != nil { // the page left: no news about the builder
			f.seen = seen - 1
			return l, err
		}
		f.last, f.err, f.seen = l, err, seen
		return l, err
	}
}

func (f *Filer) list(ctx context.Context) (api.FiledList, error) {
	status, data, _, err := f.call(ctx, callTime, http.MethodGet, nil, 0, "")
	var e *api.Error
	switch {
	case errors.As(err, &e):
		return api.FiledList{}, e
	case err != nil:
		return api.FiledList{}, errNoList
	case status == http.StatusOK:
		var l api.FiledList
		if json.Unmarshal(data, &l) != nil {
			return api.FiledList{}, errNoList
		}
		return checked(l), nil
	}
	switch code := codeOf(data); {
	case code == api.CodeBusy:
		return api.FiledList{}, errListBusy
	case status >= 500:
		return api.FiledList{}, errNoList
	default:
		return api.FiledList{}, refusal(status, code)
	}
}

// refusal says why the builder takes no request of this instance at all.
func refusal(status int, code string) error {
	why := "The builder takes no request from this instance"
	switch {
	case status == http.StatusUnauthorized:
		why += ": it doesn't know the token. Make a new one there with cuttle instance-token add --requests, and put it into the file"
	case code == api.CodeNoGoAhead:
		why += " yet: it has signed no go-ahead that says which units are whose"
	case code == api.CodeWrongInstance:
		why += ": the newest go-ahead doesn't name it"
	case status == http.StatusForbidden && code == api.CodeForbidden:
		return say(api.CodeNoRight, "Requests are made and approved on the builder: this instance's token is only for reports")
	default:
		why += ": what answers at the address of --report is an older Cuttle, or not the builder"
	}
	return say(api.CodeNotTaken, why)
}

// call asks the builder once. sent is false when nothing of it can have arrived.
func (f *Filer) call(ctx context.Context, limit time.Duration, method string, body io.Reader, size int64, ct string) (status int, data []byte, sent bool, err error) {
	// The file is read each time, as Sender does.
	tok, err := f.Token()
	if err != nil { // its words name a file of this machine: the front's page has them
		return 0, nil, false, say(api.CodeNotTaken, "This instance can't read its token for the builder: its own Cuttle page says why")
	}
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	var conn atomic.Bool
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{GotConn: func(httptrace.GotConnInfo) { conn.Store(true) }})
	req, err := http.NewRequestWithContext(ctx, method, f.Server+FiledPath, body)
	if err != nil {
		return 0, nil, false, err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	if body != nil {
		req.ContentLength = size
		req.Header.Set("Content-Type", ct)
		if limit == uploadTime { // with files: a refusal then comes before they are sent
			req.Header.Set("Expect", "100-continue")
		}
	}
	resp, err := f.HTTP.Do(req)
	if err != nil {
		return 0, nil, conn.Load(), err
	}
	defer resp.Body.Close()
	data, err = io.ReadAll(io.LimitReader(resp.Body, maxAnswer+1))
	if err == nil && len(data) > maxAnswer {
		err = errors.New("the answer is too long")
	}
	if err != nil && resp.StatusCode >= 400 { // the status is enough
		data, err = nil, nil
	}
	return resp.StatusCode, data, true, err
}

func codeOf(data []byte) string {
	var b api.ErrorBody
	if json.Unmarshal(data, &b) != nil {
		return ""
	}
	return b.Error.Code
}

// form is the body of a create, as the builder's front reads one, with its size: -1 when a
// file doesn't say its own.
func form(unit string, in api.CreateInput) (body io.Reader, size int64, ct string, err error) {
	where, err := json.Marshal(in.Where)
	if err != nil {
		return nil, 0, "", err
	}
	var buf bytes.Buffer
	var parts []io.Reader
	mw := multipart.NewWriter(&buf)
	flush := func() {
		b := bytes.Clone(buf.Bytes())
		buf.Reset()
		parts = append(parts, bytes.NewReader(b))
		if size >= 0 {
			size += int64(len(b))
		}
	}
	mw.WriteField("text", in.Text) // a bytes.Buffer takes all
	mw.WriteField("where", string(where))
	mw.WriteField("unit", unit)
	for _, a := range in.Attachments {
		name := "attachments"
		if a.Kind == store.Crop {
			name = "crop"
		}
		h := textproto.MIMEHeader{}
		h.Set("Content-Disposition", mime.FormatMediaType("form-data", map[string]string{"name": name, "filename": a.Name}))
		h.Set("Content-Type", a.Mime)
		if _, err := mw.CreatePart(h); err != nil {
			return nil, 0, "", err
		}
		flush()
		parts = append(parts, a.Body)
		if s, ok := a.Body.(io.Seeker); !ok {
			size = -1
		} else if n, err := s.Seek(0, io.SeekEnd); err != nil {
			return nil, 0, "", err
		} else if _, err := s.Seek(0, io.SeekStart); err != nil {
			return nil, 0, "", err
		} else if size >= 0 {
			size += n
		}
	}
	mw.Close()
	flush()
	return io.MultiReader(parts...), size, mw.FormDataContentType(), nil
}

var word = regexp.MustCompile(`^[a-z_-]{1,32}$`)

// checked is l without what a builder doesn't send.
func checked(l api.FiledList) api.FiledList {
	out := api.FiledList{Requests: []api.FiledRequest{}, Front: pageOf(l.Front)}
	for _, r := range l.Requests {
		if len(out.Requests) == maxRows {
			break
		}
		if !store.ValidID(r.ID) || !word.MatchString(string(r.State)) || r.Waiting != "" && !word.MatchString(r.Waiting) || len(r.Unit) > 64 || plain(r.Unit) != r.Unit {
			continue
		}
		r.Title = plain(r.Title)
		if t := []rune(r.Title); len(t) > 200 {
			r.Title = string(t[:200])
		}
		out.Requests = append(out.Requests, r)
	}
	return out
}

// plain is s without what can make it read other than it is written, as the front cleans a title.
func plain(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.In(r, unicode.Cc, unicode.Cf, unicode.Zl, unicode.Zp) {
			return -1
		}
		return r
	}, s)
}

// pageOf is front when it is an http(s) origin and nothing more, or else "".
func pageOf(front string) string {
	u, err := url.Parse(front)
	if err != nil || u.Scheme != "http" && u.Scheme != "https" || u.Hostname() == "" || u.User != nil || !strings.EqualFold(front, u.Scheme+"://"+u.Host) {
		return ""
	}
	return front
}
