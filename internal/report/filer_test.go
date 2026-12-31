package report

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/store"
)

func filerTo(url string) *Filer {
	return &Filer{Server: url, HTTP: &http.Client{Transport: &http.Transport{ExpectContinueTimeout: 5 * time.Second},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		Token: func() (string, error) { return "tok", nil }}
}

func codeIs(t *testing.T, what string, err error, want string) {
	t.Helper()
	var e *api.Error
	if want == "" && err == nil {
		return
	}
	if !errors.As(err, &e) || e.Code != want {
		t.Errorf("%s: %v, not %q", what, err, want)
	} else if strings.Contains(e.Message, "SECRET") {
		t.Errorf("%s: the words of whoever answers there: %s", what, e.Message)
	}
}

// What goes to the builder is what its front reads, byte for byte.
func TestAFilersForm(t *testing.T) {
	type part struct{ name, file, ct, body string }
	var got []part
	var length int64
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got, length = nil, r.ContentLength
		if r.Method != "POST" || r.RequestURI != "/_cuttle/instance/v1/requests" || r.Header.Get("Authorization") != "Bearer tok" || r.Header.Get("Origin") != "" {
			t.Errorf("%s %s %v", r.Method, r.URL, r.Header)
		}
		mr, err := r.MultipartReader()
		if err != nil {
			t.Error(err)
			return
		}
		for {
			p, err := mr.NextPart()
			if err == io.EOF {
				break
			}
			if err != nil {
				t.Error(err)
				return
			}
			b, _ := io.ReadAll(p)
			ct, _, _ := mime.ParseMediaType(p.Header.Get("Content-Type"))
			got = append(got, part{p.FormName(), p.FileName(), ct, string(b)})
		}
		w.WriteHeader(201)
		io.WriteString(w, `{"id":"r-20261231-0004","front":"https://cuttle.example"}`)
	}))
	defer s.Close()
	in := func(second io.Reader) api.CreateInput {
		return api.CreateInput{Text: "Wider\nthan \"this\"", Where: api.WhereInput{Page: "/pumps", Element: "p-1"}, Attachments: []api.Upload{
			{Name: `a "b" ü.csv`, Mime: "text/csv", Kind: store.Upload, Body: strings.NewReader("1,2\n")},
			{Name: "crop.png", Mime: "image/png", Kind: store.Crop, Body: second}}}
	}
	want := []part{{"text", "", "", "Wider\nthan \"this\""}, {"where", "", "", `{"page":"/pumps","element":"p-1"}`}, {"unit", "", "", "well"},
		{"attachments", `a "b" ü.csv`, "text/csv", "1,2\n"}, {"crop", "crop.png", "image/png", "\x89PNG"}}
	for name, c := range map[string]struct {
		r     io.Reader
		sized bool
	}{"files": {strings.NewReader("\x89PNG"), true}, "no size": {io.MultiReader(strings.NewReader("\x89PNG")), false}} {
		out, err := filerTo(s.URL).Create(t.Context(), "well", in(c.r))
		if err != nil || out.ID != "r-20261231-0004" || out.Front != "https://cuttle.example" || out.Already {
			t.Errorf("%s: %+v %v", name, out, err)
		}
		if fmt.Sprint(got) != fmt.Sprint(want) || (length > 0) != c.sized {
			t.Errorf("%s: %q, %d bytes", name, got, length)
		}
	}
	got = nil
	x := in(strings.NewReader(""))
	x.Personal = true
	if _, err := filerTo(s.URL).Create(t.Context(), "well", x); err == nil || got != nil {
		t.Errorf("only my runner: %v, sent %v", err, got)
	}
}

// Each answer is said for what it is: nothing was sent, or nobody knows.
func TestAFilersAnswers(t *testing.T) {
	var mu sync.Mutex // a handler may still be ending when the next one is set
	var status int
	var body string
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		mu.Lock()
		defer mu.Unlock()
		if status == 0 { // it took all, and says nothing
			c, _, _ := w.(http.Hijacker).Hijack()
			c.Close()
			return
		}
		w.WriteHeader(status)
		io.WriteString(w, body)
	}))
	defer s.Close()
	said := func(code string) string { return `{"error":{"code":"` + code + `","message":"SECRET"}}` }
	for _, c := range []struct {
		status            int
		body              string
		create, list, say string
	}{
		{200, `{"id":"r-20261231-0001","already":true}`, "", "", ""},
		{201, `{"id":"../x"}`, api.CodeNoAnswer, "", ""},
		{201, `SECRET`, api.CodeNoAnswer, api.CodeNoAnswer, ""},
		{202, `{"id":"r-20261231-0001"}`, api.CodeNoAnswer, api.CodeNotTaken, ""},
		{204, "", api.CodeNoAnswer, api.CodeNotTaken, ""},
		{0, "", api.CodeNoAnswer, api.CodeNoBuilder, ""},
		{503, said(api.CodeBusy), api.CodeBusy, api.CodeBusy, ""},
		{503, "SECRET", api.CodeNoAnswer, api.CodeNoBuilder, ""},
		{500, said(api.CodeInternal), api.CodeNoAnswer, api.CodeNoBuilder, ""},
		{409, said(api.CodeTooManyOpen), api.CodeTooManyOpen, api.CodeNotTaken, "as many open requests"},
		{409, said(api.CodeTooManyToday), api.CodeTooManyToday, api.CodeNotTaken, "midnight UTC"},
		{400, said(api.CodeValidation), api.CodeValidation, api.CodeNotTaken, "Nothing was sent"},
		{415, said(api.CodeBadType), api.CodeBadType, api.CodeNotTaken, "one of the files"},
		{413, "<html>SECRET", api.CodeTooLarge, api.CodeNotTaken, "proxy"},
		{401, said(api.CodeUnauthenticated), api.CodeNotTaken, api.CodeNotTaken, "doesn't know the token"},
		{403, said(api.CodeForbidden), api.CodeNoRight, api.CodeNoRight, "made and approved on the builder"},
		{409, said(api.CodeNoGoAhead), api.CodeNotTaken, api.CodeNotTaken, "no go-ahead"},
		{403, said(api.CodeWrongInstance), api.CodeNotTaken, api.CodeNotTaken, "doesn't name it"},
		{404, "SECRET", api.CodeNotTaken, api.CodeNotTaken, "older Cuttle"},
		{302, "SECRET", api.CodeNotTaken, api.CodeNotTaken, "not the builder"},
	} {
		mu.Lock()
		status, body = c.status, c.body
		mu.Unlock()
		what := fmt.Sprintf("%d %s", c.status, c.body)
		out, err := filerTo(s.URL).Create(t.Context(), "", api.CreateInput{Text: "x"})
		codeIs(t, "create "+what, err, c.create)
		if err == nil && (out.ID != "r-20261231-0001" || !out.Already) {
			t.Errorf("%s: %+v", what, out)
		}
		if err != nil && !strings.Contains(err.Error(), c.say) {
			t.Errorf("%s: %v", what, err)
		}
		if c.status != 201 && c.create != api.CodeBusy { // the busy one is asked again after a second: TestAFilersList
			_, err = filerTo(s.URL).Filed(t.Context())
			codeIs(t, "list "+what, err, c.list)
		}
	}

	status, body = 200, `{"id":"r-20261231-0001","front":"javascript:x","requests":[{"id":"../x","state":"queued"}]}`
	if out, err := filerTo(s.URL).Create(t.Context(), "", api.CreateInput{Text: "x"}); err != nil || out.Front != "" {
		t.Errorf("a front that is no address: %+v %v", out, err)
	}
	if l, err := filerTo(s.URL).Filed(t.Context()); err != nil || len(l.Requests) != 0 || l.Front != "" {
		t.Errorf("a list that no builder sends: %+v %v", l, err)
	}

	gone := filerTo("http://127.0.0.1:1")
	_, err := gone.Create(t.Context(), "", api.CreateInput{Text: "x"})
	codeIs(t, "nobody there", err, api.CodeNoBuilder)
	_, err = gone.Filed(t.Context())
	codeIs(t, "nobody there", err, api.CodeNoBuilder)
	gone.Token = func() (string, error) { return "", errors.New("SECRET /home/x/token") }
	_, err = gone.Create(t.Context(), "", api.CreateInput{Text: "x"})
	codeIs(t, "no token", err, api.CodeNotTaken)
}

// A refusal comes before the files are sent, and is heard.
func TestARefusalBeforeTheFiles(t *testing.T) {
	var read atomic.Int64
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(409)
		io.WriteString(w, `{"error":{"code":"too_many_open","message":""}}`)
	}))
	defer s.Close()
	big := &counted{Reader: bytes.NewReader(make([]byte, 20<<20)), n: &read}
	_, err := filerTo(s.URL).Create(t.Context(), "", api.CreateInput{Text: "x", Attachments: []api.Upload{{Name: "a.pdf", Mime: "application/pdf", Kind: store.Upload, Body: big}}})
	codeIs(t, "at the limit", err, api.CodeTooManyOpen)
	if n := read.Load(); n != 0 {
		t.Errorf("%d bytes of the file were read", n)
	}
}

// Only one with files waits for the go to send its body: some proxies answer that wait badly.
func TestOnlyFilesWaitForTheGo(t *testing.T) {
	var expect atomic.Value
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		expect.Store(r.Header.Get("Expect"))
		io.Copy(io.Discard, r.Body)
		io.WriteString(w, `{"id":"r-20261231-0001"}`)
	}))
	defer s.Close()
	for want, in := range map[string]api.CreateInput{
		"": {Text: "x"}, "100-continue": {Text: "x", Attachments: []api.Upload{{Name: "a.txt", Mime: "text/plain", Kind: store.Upload, Body: strings.NewReader("x")}}},
	} {
		if _, err := filerTo(s.URL).Create(t.Context(), "", in); err != nil || expect.Load() != want {
			t.Errorf("not %q: %q %v", want, expect.Load(), err)
		}
	}
}

type counted struct {
	*bytes.Reader
	n *atomic.Int64
}

func (c *counted) Read(p []byte) (int, error) {
	n, err := c.Reader.Read(p)
	c.n.Add(int64(n))
	return n, err
}

// Hides bytes.Reader's own, which would pass by Read.
func (c *counted) WriteTo(w io.Writer) (int64, error) {
	return io.Copy(w, struct{ io.Reader }{c})
}

func TestTheListIsChecked(t *testing.T) {
	for in, want := range map[string]string{"https://c.example": "https://c.example", "http://c.example:8080": "http://c.example:8080", "": "",
		"javascript:alert(1)": "", "https://me@c.example": "", "https://c.example/x": "", "ftp://c.example": "", "https://c.example?x": "", "//c.example": "", "https://": ""} {
		if got := pageOf(in); got != want {
			t.Errorf("%q: %q", in, got)
		}
	}
	l := api.FiledList{Requests: []api.FiledRequest{{ID: "../x", State: "queued"}, {ID: "r-20261231-0001", State: "<b>"}, {ID: "r-20261231-0002", State: "queued", Waiting: "a b"},
		{ID: "r-20261231-0003", State: "queued", Unit: strings.Repeat("u", 65)}, {ID: "r-20261231-0005", State: "queued", Unit: "we\u202ell"},
		{ID: "r-20261231-0004", State: "queued", Waiting: "runner", Title: "\u202e\x1b\x00\u2028\u2029\u200b\n" + strings.Repeat("ü", 300)}}}
	for i := range 99 {
		l.Requests = append(l.Requests, api.FiledRequest{ID: fmt.Sprintf("r-20261230-%04d", i), State: "applied"})
	}
	got := checked(l)
	if len(got.Requests) != maxRows || got.Requests[0].ID != "r-20261231-0004" || got.Requests[0].Title != strings.Repeat("ü", 200) {
		t.Errorf("%d rows, the first %+v", len(got.Requests), got.Requests[0])
	}
	if b, _ := json.Marshal(checked(api.FiledList{})); !strings.Contains(string(b), `"requests":[]`) {
		t.Errorf("none: %s", b)
	}
}

// lists is a builder on a fake clock. It takes one list a second, as the real one does.
type lists struct {
	mu   sync.Mutex
	n    int
	last time.Time
	rows int  // created so far
	hang bool // no answer to a create
	down bool
	slow time.Duration
}

func (l *lists) RoundTrip(r *http.Request) (*http.Response, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	w := httptest.NewRecorder()
	switch {
	case l.down:
		return nil, &net.OpError{Op: "dial", Err: errors.New("refused")}
	case r.Method == "POST":
		io.Copy(io.Discard, r.Body)
		l.rows++
		if l.hang {
			<-r.Context().Done()
			return nil, r.Context().Err()
		}
		fmt.Fprintf(w, `{"id":"r-20261231-%04d"}`, l.rows)
	case !l.last.IsZero() && time.Since(l.last) < time.Second:
		w.WriteHeader(503)
		io.WriteString(w, `{"error":{"code":"busy","message":""}}`)
	default:
		l.n++
		l.last = time.Now()
		time.Sleep(l.slow)
		if err := r.Context().Err(); err != nil {
			return nil, err
		}
		var out api.FiledList
		for i := range l.rows {
			out.Requests = append(out.Requests, api.FiledRequest{ID: fmt.Sprintf("r-20261231-%04d", i+1), State: "queued"})
		}
		json.NewEncoder(w).Encode(out)
	}
	return w.Result(), nil
}

// Many pages share one answer, and nobody is shown one from before a create.
func TestAFilersList(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := &lists{slow: 100 * time.Millisecond}
		f := &Filer{Server: "http://b", HTTP: &http.Client{Transport: b}, Token: func() (string, error) { return "tok", nil }}
		rows := func(want int) {
			t.Helper()
			l, err := f.Filed(t.Context())
			if err != nil || len(l.Requests) != want {
				t.Errorf("%d rows, not %d: %v", len(l.Requests), want, err)
			}
		}
		asked := func(want int) {
			t.Helper()
			if b.n != want {
				t.Errorf("the builder was asked %d times, not %d", b.n, want)
			}
		}
		var all sync.WaitGroup
		for range 20 {
			all.Go(func() { rows(0) })
		}
		all.Wait()
		asked(1)
		time.Sleep(listKept + time.Second)
		rows(0)
		asked(2)

		if _, err := f.Create(t.Context(), "", api.CreateInput{Text: "x"}); err != nil {
			t.Fatal(err)
		}
		rows(1)
		asked(3)
		b.hang = true
		_, err := f.Create(t.Context(), "", api.CreateInput{Text: "x"})
		if err == nil {
			t.Error("no answer, and no error")
		}
		rows(2)
		asked(4)

		// Something else of this instance has just listed: asked again after a second.
		time.Sleep(time.Minute)
		b.last = time.Now()
		rows(2)
		asked(5)

		// A page that leaves takes no answer from the others.
		time.Sleep(time.Minute)
		ctx, cancel := context.WithTimeout(t.Context(), b.slow/2)
		if _, err := f.Filed(ctx); err == nil {
			t.Error("a list that took too long came")
		}
		cancel()
		rows(2)
		asked(7)

		// Without the builder all pages hear so at once, and it is asked again later.
		time.Sleep(time.Minute)
		b.down = true
		for range 3 {
			_, err := f.Filed(t.Context())
			codeIs(t, "down", err, api.CodeNoBuilder)
		}
		b.down = false
		time.Sleep(listKept + time.Second)
		rows(2)
	})
}

// A create that a list overlaps: that list isn't the answer for who asks after it.
func TestAListDuringACreate(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := &lists{}
		f := &Filer{Server: "http://b", HTTP: &http.Client{Transport: b}, Token: func() (string, error) { return "tok", nil }}
		if _, err := f.Filed(t.Context()); err != nil {
			t.Fatal(err)
		}
		b.rows = 1
		f.creates.Add(1) // the create ended
		if l, err := f.Filed(t.Context()); err != nil || len(l.Requests) != 1 {
			t.Errorf("%+v %v", l, err)
		}
	})
}
