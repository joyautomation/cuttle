package front

import (
	"context"
	"net/http"

	"github.com/joyautomation/reef/internal/api"
)

// Role is what the front serves as a builder, or as an instance that follows one. All else stays when the
// role changes: the listener, the sessions, the count of refused logins. See the fields of Front for each.
type Role struct {
	Service    api.Service
	Here       Here
	Instance   func(ctx context.Context) api.InstanceStatus
	Runner     http.Handler
	Instances  http.Handler
	ServiceAPI http.Handler
	Agent      http.Handler
}

// turned is a role, and the end of it.
type turned struct {
	Role
	over chan struct{}
}

// Turn has every request from here on served by r. One that is under way ends with the role that it began
// with, but for the streams: those end now, and the page asks for a new one.
func (f *Front) Turn(r Role) {
	f.init()
	old := f.turned.Swap(&turned{r, make(chan struct{})})
	if old != nil {
		close(old.over)
	} else {
		close(f.firstOver)
	}
}

// role is what serves now. A request asks once, so that it is served by one role. Until the first Turn it
// is the fields of f.
func (f *Front) role() turned {
	if t := f.turned.Load(); t != nil {
		return *t
	}
	return turned{Role{f.Service, f.Here, f.Instance, f.Runner, f.Instances, f.ServiceAPI, f.Agent}, f.firstOver}
}

// byRole is the handler that pick gives of the role that serves when a request comes, or 404 when there is none.
func (f *Front) byRole(pick func(Role) http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		orNone(pick(f.role().Role)).ServeHTTP(w, r)
	})
}
