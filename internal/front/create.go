package front

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/store"
)

const (
	maxFile    = 20 << 20
	maxFiles   = 10
	maxText    = 64 << 10
	maxWhere   = 16 << 10
	maxBool    = 16
	maxUnit    = 64
	maxRefs    = 16 << 10
	maxRequest = maxFiles*maxFile + maxFile + 1<<20
)

var allowedMime = map[string]string{
	"image/png": ".png", "image/jpeg": ".jpg", "application/pdf": ".pdf",
	"image/svg+xml": ".svg", "text/plain": ".txt", "text/csv": ".csv",
}

var allowedExt = map[string]bool{".png": true, ".jpg": true, ".jpeg": true, ".pdf": true, ".svg": true, ".txt": true, ".csv": true}

func verr(code, msg string) error { return &api.Error{Code: code, Message: msg} }

// createFrom says who sends a create: a browser page, a service or an instance.
type createFrom int

const (
	fromBrowser createFrom = iota
	fromService
	fromInstance
)

// parseCreate reads the multipart body of POST /requests: parts "text",
// "where" (JSON), "attachments" (repeated) and "crop" (at most one). A
// service sends "text", "refs" (JSON) and "attachments" only: it has no
// page, and a browser sends no refs. An instance sends what a browser does but "personal", and
// "unit", the unit whose page it was there. Files are spooled to temp files in
// spoolDir so memory stays small; cleanup removes them.
func parseCreate(w http.ResponseWriter, r *http.Request, spoolDir string, from createFrom) (api.CreateInput, func(), error) {
	var in api.CreateInput
	var files []*os.File
	cleanup := func() {
		for _, f := range files {
			f.Close()
			os.Remove(f.Name())
		}
	}
	mt, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mt != "multipart/form-data" || params["boundary"] == "" {
		return in, cleanup, verr(api.CodeValidation, "send multipart/form-data")
	}
	mr := multipart.NewReader(http.MaxBytesReader(w, r.Body, maxRequest), params["boundary"])
	seen := map[string]bool{}
	crop := false
	for {
		p, err := mr.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			var mbe *http.MaxBytesError
			if errors.As(err, &mbe) {
				return in, cleanup, verr(api.CodeTooLarge, "request too large")
			}
			return in, cleanup, verr(api.CodeValidation, "malformed multipart body")
		}
		name := p.FormName()
		if from == fromService && (name == "where" || name == "crop") || from != fromBrowser && name == "personal" ||
			from != fromService && name == "refs" || from != fromInstance && name == "unit" {
			return in, cleanup, verr(api.CodeValidation, "unknown part "+clean(name, false))
		}
		switch name {
		case "refs":
			if seen[name] {
				return in, cleanup, verr(api.CodeValidation, "refs sent twice")
			}
			seen[name] = true
			b, err := readCapped(p, maxRefs)
			if err != nil {
				return in, cleanup, err
			}
			dec := json.NewDecoder(bytes.NewReader(b))
			dec.DisallowUnknownFields()
			if err := dec.Decode(&in.Refs); err != nil || dec.More() {
				return in, cleanup, verr(api.CodeValidation, "refs is not a JSON array of {kind, id}")
			}
			if err := store.ValidRefs(in.Refs); err != nil {
				return in, cleanup, verr(api.CodeValidation, err.Error())
			}
		case "unit":
			if seen[name] {
				return in, cleanup, verr(api.CodeValidation, "unit sent twice")
			}
			seen[name] = true
			b, err := readCapped(p, maxUnit)
			if err != nil {
				return in, cleanup, err
			}
			in.Unit = string(b) // compared with the names of its units, so not cleaned
		case "text":
			if seen[name] {
				return in, cleanup, verr(api.CodeValidation, "text sent twice")
			}
			seen[name] = true
			b, err := readCapped(p, maxText)
			if err != nil {
				return in, cleanup, err
			}
			in.Text = clean(string(b), true)
		case "personal":
			if seen[name] {
				return in, cleanup, verr(api.CodeValidation, "personal sent twice")
			}
			seen[name] = true
			b, err := readCapped(p, maxBool)
			if err != nil {
				return in, cleanup, err
			}
			// Exactly one of two words: a value read wrong would send the
			// request to a pool runner its person meant to keep it from.
			switch string(b) {
			case "true":
				in.Personal = true
			case "false":
			default:
				return in, cleanup, verr(api.CodeValidation, `personal is "true" or "false"`)
			}
		case "where":
			if seen[name] {
				return in, cleanup, verr(api.CodeValidation, "where sent twice")
			}
			seen[name] = true
			b, err := readCapped(p, maxWhere)
			if err != nil {
				return in, cleanup, err
			}
			if err := json.Unmarshal(b, &in.Where); err != nil {
				return in, cleanup, verr(api.CodeValidation, "where is not valid JSON")
			}
			in.Where.Page = clean(in.Where.Page, false)
			in.Where.Element = clean(in.Where.Element, false)
			in.Where.File = clean(in.Where.File, false)
		case "attachments", "crop":
			if name == "crop" {
				if crop {
					return in, cleanup, verr(api.CodeValidation, "one crop at most")
				}
				crop = true
			} else if countKind(in.Attachments, store.Upload) >= maxFiles {
				return in, cleanup, verr(api.CodeTooLarge, "at most 10 attachments")
			}
			up, f, err := spool(p, name, spoolDir)
			if f != nil {
				files = append(files, f)
			}
			if err != nil {
				return in, cleanup, err
			}
			in.Attachments = append(in.Attachments, up)
		default:
			return in, cleanup, verr(api.CodeValidation, "unknown part "+clean(name, false))
		}
	}
	if strings.TrimSpace(in.Text) == "" {
		return in, cleanup, verr(api.CodeValidation, "text is empty")
	}
	return in, cleanup, nil
}

func countKind(us []api.Upload, k store.AttachmentKind) int {
	n := 0
	for _, u := range us {
		if u.Kind == k {
			n++
		}
	}
	return n
}

func readCapped(r io.Reader, max int64) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r, max+1))
	if err != nil {
		return nil, verr(api.CodeValidation, "unreadable part")
	}
	if int64(len(b)) > max {
		return nil, verr(api.CodeTooLarge, "field too large")
	}
	return b, nil
}

// uploadPrefix starts the name of each file that spool makes.
const uploadPrefix = "cuttle-upload-"

// ClearSpool removes the uploads that a process which was killed left in dir. The caller holds
// the state directory's lock and takes no upload yet. Links are not followed, and stay.
func ClearSpool(dir string) error {
	switch i, err := os.Lstat(dir); {
	case errors.Is(err, os.ErrNotExist):
		return nil
	case err != nil:
		return err
	case !i.IsDir():
		return nil
	}
	left, err := os.ReadDir(dir)
	for _, e := range left {
		if e.Type().IsRegular() && strings.HasPrefix(e.Name(), uploadPrefix) {
			err = errors.Join(err, os.Remove(filepath.Join(dir, e.Name())))
		}
	}
	return err
}

func spool(p *multipart.Part, name, dir string) (api.Upload, *os.File, error) {
	ct, _, _ := mime.ParseMediaType(p.Header.Get("Content-Type"))
	ext := strings.ToLower(filepath.Ext(p.FileName()))
	if _, ok := allowedMime[ct]; !ok || !allowedExt[ext] {
		return api.Upload{}, nil, verr(api.CodeBadType, "attachments may be png, jpeg, pdf, svg, txt or csv")
	}
	if dir == "" {
		return api.Upload{}, nil, errors.New("no spool directory configured")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return api.Upload{}, nil, err
	}
	fl, err := os.CreateTemp(dir, uploadPrefix)
	if err != nil {
		return api.Upload{}, nil, err
	}
	return finishSpool(p, name, ct, fl)
}

func finishSpool(p *multipart.Part, name, ct string, f *os.File) (api.Upload, *os.File, error) {
	n, err := io.Copy(f, io.LimitReader(p, maxFile+1))
	if err != nil {
		return api.Upload{}, f, verr(api.CodeValidation, "unreadable file")
	}
	if n > maxFile {
		return api.Upload{}, f, verr(api.CodeTooLarge, "attachments are 20 MB at most")
	}
	// Every type must look like what it claims.
	head := make([]byte, 4096)
	m, _ := f.ReadAt(head, 0)
	if !sniffOK(ct, head[:m]) {
		return api.Upload{}, f, verr(api.CodeBadType, "file content is not "+ct)
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return api.Upload{}, f, err
	}
	kind := store.Upload
	if name == "crop" {
		kind = store.Crop
	}
	return api.Upload{Name: clean(filepath.Base(p.FileName()), false), Mime: ct, Kind: kind, Body: f}, f, nil
}

// sniffOK checks the head of a file against the type it claims. png, jpeg
// and pdf by signature; svg must be XML with an <svg element; txt and csv
// must be UTF-8 text with no NUL.
func sniffOK(ct string, head []byte) bool {
	switch ct {
	case "image/png", "image/jpeg", "application/pdf":
		got, _, _ := mime.ParseMediaType(http.DetectContentType(head))
		return got == ct
	case "image/svg+xml":
		t := strings.ToLower(string(bytes.TrimPrefix(head, []byte("\xef\xbb\xbf"))))
		t = strings.TrimLeftFunc(t, unicode.IsSpace)
		return utf8.Valid(trimRune(head)) && (strings.HasPrefix(t, "<svg") || (strings.HasPrefix(t, "<?xml") || strings.HasPrefix(t, "<!--") || strings.HasPrefix(t, "<!doctype svg")) && strings.Contains(t, "<svg"))
	case "text/plain", "text/csv":
		return !bytes.Contains(head, []byte{0}) && utf8.Valid(trimRune(head))
	}
	return false
}

// trimRune drops a rune cut off at the end of a fixed-size head.
func trimRune(b []byte) []byte {
	for i := 1; i <= utf8.UTFMax && i <= len(b); i++ {
		if r, size := utf8.DecodeLastRune(b[:len(b)-i+1]); r == utf8.RuneError && size <= 1 {
			continue
		}
		break
	}
	if !utf8.Valid(b) {
		for i := 1; i < utf8.UTFMax && i < len(b); i++ {
			if utf8.Valid(b[:len(b)-i]) {
				return b[:len(b)-i]
			}
		}
	}
	return b
}

// clean strips control characters (keeping newlines and tabs in free text)
// and caps the length.
func clean(s string, multiline bool) string {
	var b strings.Builder
	n := 0
	for _, r := range s {
		if unicode.IsControl(r) && !(multiline && (r == '\n' || r == '\t')) {
			continue
		}
		// Line and paragraph separators and format characters (bidi
		// overrides, zero-width joiners) can disguise text.
		if unicode.In(r, unicode.Zl, unicode.Zp, unicode.Cf) {
			continue
		}
		if n++; n > 500 && !multiline {
			break
		}
		b.WriteRune(r)
	}
	return b.String()
}
