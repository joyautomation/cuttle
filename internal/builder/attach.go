package builder

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/store"
)

// Attachment limits.
const (
	MaxAttachments    = 10       // uploads; the crop is one more
	MaxAttachmentSize = 20 << 20 // bytes, each
	filesPath         = "/_cuttle/files/"
	tokenBytes        = 16 // 128 bits
)

var attachMimes = map[string]bool{
	"image/png": true, "image/jpeg": true, "application/pdf": true,
	"image/svg+xml": true, "text/plain": true, "text/csv": true,
}

// sniffed are the types whose content must look like what they claim.
var sniffed = map[string]bool{"image/png": true, "image/jpeg": true, "application/pdf": true}

var attachIDPattern = regexp.MustCompile(`^a[0-9]{1,2}$`)

// staged is a request's uploads, written to a directory of their own
// before the request has an id.
type staged struct {
	dir    string
	atts   []store.Attachment
	tokens []string
	sums   []string // the SHA-256 of each file
}

// stage checks the uploads and writes them to a new directory under dir.
// The caller renames it to dir/<id> once the request has one, or removes
// it.
func stage(dir string, ups []api.Upload) (*staged, error) {
	crops, files := 0, 0
	for _, u := range ups {
		switch u.Kind {
		case store.Crop:
			crops++
		case store.Upload:
			files++
		default:
			return nil, verr("unknown attachment kind")
		}
	}
	if crops > 1 || files > MaxAttachments {
		return nil, &api.Error{Code: api.CodeTooLarge, Message: fmt.Sprintf("at most %d attachments and one crop", MaxAttachments)}
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	tmp, err := os.MkdirTemp(dir, ".stage-")
	if err != nil {
		return nil, err
	}
	st := &staged{dir: tmp, atts: []store.Attachment{}, sums: []string{}}
	for i, u := range ups {
		id := fmt.Sprintf("a%d", i+1)
		a, sum, err := stageOne(tmp, id, u)
		if err != nil {
			os.RemoveAll(tmp)
			return nil, err
		}
		tok := make([]byte, tokenBytes)
		if _, err := rand.Read(tok); err != nil {
			os.RemoveAll(tmp)
			return nil, err
		}
		st.atts, st.sums = append(st.atts, a), append(st.sums, sum)
		st.tokens = append(st.tokens, hex.EncodeToString(tok))
	}
	return st, nil
}

func stageOne(dir, id string, u api.Upload) (a store.Attachment, sum string, err error) {
	mt, _, err := mime.ParseMediaType(u.Mime)
	if err != nil || !attachMimes[strings.ToLower(mt)] {
		return store.Attachment{}, "", &api.Error{Code: api.CodeBadType, Message: "attachments may be png, jpeg, pdf, svg, txt or csv"}
	}
	mt = strings.ToLower(mt)
	if u.Kind == store.Crop && mt != "image/png" && mt != "image/jpeg" {
		return store.Attachment{}, "", &api.Error{Code: api.CodeBadType, Message: "the crop must be png or jpeg"}
	}
	if u.Body == nil {
		return store.Attachment{}, "", verr("an attachment has no body")
	}
	f, err := os.OpenFile(filepath.Join(dir, id), os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return store.Attachment{}, "", err
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, h), io.LimitReader(u.Body, MaxAttachmentSize+1))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return store.Attachment{}, "", err
	}
	if n > MaxAttachmentSize {
		return store.Attachment{}, "", &api.Error{Code: api.CodeTooLarge, Message: "attachments are 20 MB at most"}
	}
	if sniffed[mt] {
		head := make([]byte, 512)
		rf, err := os.Open(filepath.Join(dir, id))
		if err != nil {
			return store.Attachment{}, "", err
		}
		k, _ := io.ReadFull(rf, head)
		rf.Close()
		if got, _, _ := mime.ParseMediaType(http.DetectContentType(head[:k])); got != mt {
			return store.Attachment{}, "", &api.Error{Code: api.CodeBadType, Message: "the file's content is not " + mt}
		}
	}
	return store.Attachment{ID: id, Name: attachName(u.Name, id), Mime: mt, Size: n, Kind: u.Kind}, hex.EncodeToString(h.Sum(nil)), nil
}

// recordAttachment is an attachment as the record file on main shows it:
// no url, whose token is the right to read the file (a
// type with no url key, not a blanked one).
type recordAttachment struct {
	ID   string               `json:"id"`
	Name string               `json:"name"`
	Mime string               `json:"mime"`
	Size int64                `json:"size"`
	Kind store.AttachmentKind `json:"kind"`
}

func forRecord(as []store.Attachment) []recordAttachment {
	out := make([]recordAttachment, len(as))
	for i, a := range as {
		out[i] = recordAttachment{ID: a.ID, Name: a.Name, Mime: a.Mime, Size: a.Size, Kind: a.Kind}
	}
	return out
}

// fileURL is an attachment's cookieless path. The token in it is the only
// right to the file.
func fileURL(reqID, attID, token string) string {
	return filesPath + reqID + "/" + attID + "/" + token
}

// errNoFile is every refusal of Attachment: one answer for a wrong id, a
// wrong token and a missing file.
var errNoFile = &api.Error{Code: api.CodeNotFound, Message: "no such file"}

// Attachment implements api.Service: the cookieless path. Every miss is
// the same not_found.
func (s *Service) Attachment(ctx context.Context, requestID, attachmentID, token string) (store.Attachment, io.ReadCloser, error) {
	if !store.ValidID(requestID) || !attachIDPattern.MatchString(attachmentID) || len(token) != 2*tokenBytes {
		return store.Attachment{}, nil, errNoFile
	}
	r, err := s.Store.Get(requestID)
	if err != nil {
		return store.Attachment{}, nil, errNoFile
	}
	for _, a := range r.Attachments {
		if a.ID != attachmentID {
			continue
		}
		want := strings.TrimPrefix(a.URL, filesPath+requestID+"/"+attachmentID+"/")
		if len(want) != len(token) || want == a.URL || subtle.ConstantTimeCompare([]byte(want), []byte(token)) != 1 {
			return store.Attachment{}, nil, errNoFile
		}
		f, err := openRegular(filepath.Join(s.Attachments, requestID, attachmentID))
		if err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				s.Logf("service: attachment %s/%s: %v", requestID, attachmentID, err)
			}
			return store.Attachment{}, nil, errNoFile
		}
		return a, f, nil
	}
	return store.Attachment{}, nil, errNoFile
}

// openRegular opens a file that must be regular, without following a
// symlink at its last component. The directories above it are Cuttle's own.
func openRegular(p string) (*os.File, error) {
	f, err := os.OpenFile(p, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		f.Close()
		return nil, errors.Join(err, store.ErrNotRegular)
	}
	return f, nil
}
