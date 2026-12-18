package front

import (
	"net/http/httptest"
	"testing"

	"github.com/joyautomation/cuttle/internal/session"
)

func TestSignedIn(t *testing.T) {
	f := &Front{User: "admin"}
	id := f.newSession()
	for name, c := range map[string]struct {
		header, value string
		want          bool
	}{
		"the session":        {"Cookie", session.CookieName + "=" + id, true},
		"shadowed":           {"Cookie", session.CookieName + "=x; " + session.CookieName + "=" + id, true},
		"no cookie":          {"X-Other", "x", false},
		"another value":      {"Cookie", session.CookieName + "=" + id[1:] + "0", false},
		"empty":              {"Cookie", session.CookieName + "=", false},
		"the id as a bearer": {"Authorization", "Bearer " + id, false},
		"another cookie":     {"Cookie", "other=" + id, false},
	} {
		r := httptest.NewRequest("PUT", "/api/program", nil)
		r.Header.Set(c.header, c.value)
		user, ok := f.SignedIn(r)
		if ok != c.want || (user == "admin") != c.want {
			t.Errorf("%s: %q %v", name, user, ok)
		}
	}
}
