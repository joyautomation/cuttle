package follow

import (
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

// A person lets go on the machine, while serve runs and while it doesn't.
func TestLetGoOnTheMachine(t *testing.T) {
	t.Parallel()
	for name, runs := range map[string]bool{"serve runs": true, "serve is stopped": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b, f, v1, v2 := changed(t)
			if _, err := f.Dir.Holds(); !errors.Is(err, ErrNoHold) {
				t.Errorf("nothing is held: %v", err)
			}
			b.must(b.goBack(f, v2))
			h, err := f.Dir.Holds()
			b.must(err)
			if h.By != "ann" || h.Left != v2 || h.Units["tank"] != v1 || h.Unread != "" || h.Instance == "" {
				t.Errorf("%+v", h)
			}
			b.must(f.Dir.AskLetGo(h, " ben ", time.Now()))
			b.runs("pump="+v2, "tank="+v1)
			if runs {
				b.turn(f)
			} else {
				b.plant.runs = map[string]string{}
				f = b.start()
			}
			b.runs("pump="+v2, "tank="+v2)
			w, err := f.Dir.way(f.id.hash)
			b.must(err)
			if w.Held != nil || w.LetGo == nil || w.LetGo.By != "ben" || w.LetGo.Left != v2 || w.LetGo.At.IsZero() || f.News().Held != nil || f.Dir.AsksLetGo() {
				t.Errorf("%+v, %+v, news %+v", w, w.LetGo, f.News())
			}
		})
	}
}

func TestLetGoOnTheMachineOfWhatCantBeRead(t *testing.T) {
	t.Parallel()
	b, f, v1, v2 := changed(t)
	b.must(b.goBack(f, v2))
	b.must(os.WriteFile(f.Dir.file(backFile), []byte("{"), 0o600))
	f = b.start()
	b.runs("pump="+v2, "tank="+v1)
	h, err := f.Dir.Holds()
	b.must(err)
	if h.Unread == "" {
		t.Errorf("%+v", h)
	}
	b.must(f.Dir.AskLetGo(h, "ben", time.Now()))
	b.turn(f)
	b.runs("pump="+v2, "tank="+v2)
	if n := f.News(); n.HoldUnread != "" || f.way.LetGo == nil || f.way.LetGo.By != "ben" {
		t.Errorf("%+v, %+v", n, f.way)
	}
}

// What the person was shown is what they let go of, and a file that isn't right does nothing and isn't asked for ever.
func TestAWordThatIsNotHeeded(t *testing.T) {
	t.Parallel()
	b, f, v1, v2 := changed(t)
	b.must(b.goBack(f, v2))
	h, err := f.Dir.Holds()
	b.must(err)
	older := h
	older.Left = v1
	b.must(f.Dir.AskLetGo(older, "ben", time.Now()))
	b.turn(f)
	b.runs("pump="+v2, "tank="+v1)
	for _, s := range []string{"", "{", `{"v": 1, "joined": "x", "by": "ben", "at": "2026-12-31T18:00:00Z", "left": "` + v2 + `"}`} {
		b.must(os.WriteFile(f.Dir.file(letGoFile), []byte(s), 0o600))
		b.turn(f)
		b.runs("pump="+v2, "tank="+v1)
		if f.Dir.AsksLetGo() || f.way.Held == nil {
			t.Errorf("%q: still asked: %v, held: %+v", s, f.Dir.AsksLetGo(), f.way.Held)
		}
	}
	for _, by := range []string{"", "  ", "a\nb", strings.Repeat("x", maxBy+1)} {
		if err := f.Dir.AskLetGo(h, by, time.Now()); err == nil || f.Dir.AsksLetGo() {
			t.Errorf("by %.5q: %v", by, err)
		}
	}
}
