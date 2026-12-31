package builder

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"

	"github.com/joyautomation/cuttle/internal/api"
	"github.com/joyautomation/cuttle/internal/authz"
	"github.com/joyautomation/cuttle/internal/runnertoken"
	"github.com/joyautomation/cuttle/internal/store"
)

// Requests that an instance which follows this builder files for the people at its pages
// (api.FollowerIntake). The instance is known by its token. All else that it says is its word:
// a stolen box can say it too. So such a request is marked (Request.FromInstance), counted, and
// decided here like any other.

// The most requests that one instance may have open, and file in one UTC day.
const (
	MaxInstanceOpen   = 10
	MaxInstancePerDay = 20
)

// maxFiled is how many requests Filed gives.
const maxFiled = 50

// InstanceBy is By of an instance's request. No person's name has a space. An instance has one
// login today, runnertoken.Owner, so it isn't asked for a name that it could make up.
func InstanceBy(instance string) string { return runnertoken.Owner + " on " + instance }

// itsUnit refuses a request from an instance that the newest go-ahead doesn't name, and one
// from the page of a unit that isn't the instance's there. "" is its front.
func (s *Service) itsUnit(ctx context.Context, instance, unit string) error {
	if s.UnitsOf == nil {
		return &api.Error{Code: api.CodeWrongInstance, Message: "no instance follows this Cuttle"}
	}
	its, err := s.UnitsOf(ctx, instance)
	if err != nil {
		return err
	}
	if unit != "" && !its[unit] {
		return verr("the newest go-ahead doesn't give this instance such a unit")
	}
	return nil
}

// MayFile implements api.FollowerIntake. Create asks all of it again. An instance at its limit
// that filed something a moment ago is let through: it may be asking for the answer it missed.
func (s *Service) MayFile(ctx context.Context, c api.Caller) error {
	if err := only(c, authz.Follower); err != nil {
		return err
	}
	if err := s.itsUnit(ctx, c.Instance, ""); err != nil {
		return err
	}
	f := filer{instance: c.Instance}
	s.createMu.Lock()
	defer s.createMu.Unlock()
	no := s.mayFile(f, nil)
	if no == nil {
		return nil
	}
	x, err := s.index(f)
	if err != nil {
		return err
	}
	for _, id := range x.open {
		if r, err := s.Store.Get(id); err == nil && !r.State.Terminal() && s.Now().Sub(r.CreatedAt) < refileTime {
			return nil
		}
	}
	return no
}

// Filed implements api.FollowerIntake: newest first.
func (s *Service) Filed(ctx context.Context, c api.Caller) ([]api.FiledRequest, error) {
	if err := only(c, authz.Follower); err != nil {
		return nil, err
	}
	if err := s.itsUnit(ctx, c.Instance, ""); err != nil {
		return nil, err
	}
	all, err := s.Store.List()
	if err != nil {
		return nil, err
	}
	out := []api.FiledRequest{}
	var view *waitView
	for _, r := range all {
		if r.FromInstance != c.Instance {
			continue
		}
		if len(out) == maxFiled {
			break
		}
		x := api.FiledRequest{ID: r.ID, Title: listTitle(r), State: r.Shown(), Unit: r.Where.Unit, CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt}
		if r.State == store.Queued && needsAgent(r) {
			if view == nil {
				v, err := s.Builder.waitView(ctx)
				if err != nil {
					s.Logf("service: why requests wait is unread: %v", err)
				}
				view = &v
			}
			if w := s.Builder.waiting(*view, r, ""); w != nil {
				x.Waiting = w.Why
			}
		}
		out = append(out, x)
	}
	return out, nil
}

// sameFiles says whether was has the files of st, in their order and to the byte.
func (s *Service) sameFiles(was store.Request, st *staged) (bool, error) {
	if len(was.Attachments) != len(st.atts) {
		return false, nil
	}
	for i, a := range was.Attachments {
		if b := st.atts[i]; a.Name != b.Name || a.Mime != b.Mime || a.Kind != b.Kind || a.Size != b.Size {
			return false, nil
		}
	}
	for i, a := range was.Attachments {
		same, err := sameBytes(filepath.Join(s.Attachments, was.ID, a.ID), filepath.Join(st.dir, st.atts[i].ID))
		if err != nil || !same {
			return false, err
		}
	}
	return true, nil
}

func sameBytes(a, b string) (bool, error) {
	x, err := os.Open(a)
	if err != nil {
		return false, err
	}
	defer x.Close()
	y, err := os.Open(b)
	if err != nil {
		return false, err
	}
	defer y.Close()
	p, q := make([]byte, 64<<10), make([]byte, 64<<10)
	for {
		n, err := io.ReadFull(x, p)
		if err != nil && err != io.EOF && err != io.ErrUnexpectedEOF {
			return false, err
		}
		m, err := io.ReadFull(y, q)
		if err != nil && err != io.EOF && err != io.ErrUnexpectedEOF {
			return false, err
		}
		if !bytes.Equal(p[:n], q[:m]) {
			return false, nil
		}
		if n < len(p) {
			return true, nil
		}
	}
}
