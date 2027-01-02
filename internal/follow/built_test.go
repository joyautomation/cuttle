package follow

import (
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/reef/internal/contract"
	"github.com/joyautomation/reef/internal/gitws"
	"github.com/joyautomation/reef/internal/goahead"
)

// leads is a box with pump and tank on v1 that was made the builder, and its follower's half, whose loop has ended.
func leads(t *testing.T) (b *promoBox, f *Follower, v1 string) {
	t.Helper()
	b = newPromoBox(t)
	v1 = b.version(map[string]string{"system.yaml": sysPump, "units/pump/nautilus.yaml": "name: pump\n"})
	b.sign(nil)
	b.fresh()
	b.start()
	if _, _, err, _ := b.promote(b.mine, yes); err != nil {
		t.Fatal(err)
	}
	f = b.comes()
	b.runs("pump="+v1, "tank="+v1)
	return b, f, v1
}

// comes is a start on a machine where nothing runs.
func (b *promoBox) comes() *Follower {
	b.t.Helper()
	b.plant.runs, b.plant.reqs = map[string]string{}, nil
	return b.start()
}

// own has b's repo hold the version v, as its builder's half would have made it there.
func (b *promoBox) own(f *Follower, v string) *gitws.Repo {
	b.t.Helper()
	b.git(f.Dir.Repo(), "fetch", "-q", b.src, "+"+v+":refs/heads/main")
	return f.Repo.(*repoSteps).Repo
}

// brings is the builder's apply of v. The units in no don't take it.
func (b *promoBox) brings(f *Follower, v string, no ...string) {
	b.t.Helper()
	b.own(f, v)
	_, err := f.Built(ctx, contract.ApplyRequest{Commit: v}, func() (contract.ApplyResult, error) {
		res := contract.ApplyResult{Commit: v, OK: len(no) == 0}
		for _, u := range slices.Sorted(maps.Keys(b.plant.runs)) {
			x := contract.UnitApply{Unit: u, Action: contract.ActionRestart, OK: !slices.Contains(no, u), Commit: v}
			if !x.OK {
				x.Commit, x.RolledBack, x.Error = b.plant.runs[u], true, "it isn't well"
			}
			b.plant.runs[u] = x.Commit
			res.Units = append(res.Units, x)
		}
		return res, nil
	})
	if err != nil {
		b.t.Fatal(err)
	}
	for n, u := range f.st.Units {
		if u.Good != "" && f.st.Files[u.Good] == "" {
			b.t.Errorf("no hash is kept of what %s ran, %s, so it couldn't start on it", n, u.Good)
		}
	}
}

// signs saves b's own go-ahead for v, the newest version, and sends it to the git server.
func (b *promoBox) signs(f *Follower, v string, moves ...goahead.Move) {
	b.t.Helper()
	repo := b.own(f, v)
	refs, err := repo.GoRefs(ctx)
	if err != nil {
		b.t.Fatal(err)
	}
	last, _, err := repo.ReadGoAhead(ctx, refs["go"])
	if err != nil {
		b.t.Fatal(err)
	}
	was, err := f.id.keys.Open(last, []byte(b.git(f.Dir.Repo(), "cat-file", "blob", refs["go"]+":go.sig")+"\n"))
	if err != nil {
		b.t.Fatal(err)
	}
	r := b.record()
	r.Term, r.Number, r.Builder, r.Key, r.Prev = was.Term, was.Number+1, "b", b.mine.ID(), goahead.Hash(last)
	r.Moves = moves
	rec, sig, err := b.mine.Sign(r)
	if err != nil {
		b.t.Fatal(err)
	}
	c, err := repo.WriteGoAhead(ctx, rec, sig, []string{refs["go"], v})
	if err != nil {
		b.t.Fatal(err)
	}
	if err := repo.SetGoRef(ctx, "go", c); err != nil {
		b.t.Fatal(err)
	}
	b.git(b.server, "fetch", "-q", f.Dir.Repo(), "+"+c+":refs/reef/go")
}

// well fails when the last start had something to warn of.
func (b *promoBox) well() {
	b.t.Helper()
	for _, l := range b.log {
		if strings.Contains(l, "WARNING") {
			b.t.Error(l)
		}
	}
}

// At a start at which the builder can't build, each unit is on what it ran: also several changes after the promote, and
// whether the git server answers or not. One that didn't take a change isn't tried on it again.
func TestTheUnitsOfABuilderThatCantBuildStayOnWhatTheyRan(t *testing.T) {
	t.Parallel()
	for _, away := range []bool{true, false} {
		b, f, v1 := leads(t)
		v2 := b.version(map[string]string{"units/tank/nautilus.yaml": tankTwo})
		b.signs(f, v2)
		b.brings(f, v2)
		v3 := b.version(map[string]string{"units/tank/nautilus.yaml": tankThree})
		b.signs(f, v3)
		b.brings(f, v3)
		b.down = away
		f = b.comes()
		b.runs("pump="+v3, "tank="+v3)
		b.well()
		if n := f.News(); n.Builder != "b" || n.Commit != v3 {
			t.Errorf("away %v: it obeys %+v", away, n)
		}

		// tank doesn't take the next one, and the one after that is pump's alone.
		v4 := b.version(map[string]string{"units/tank/nautilus.yaml": unitY + "# four\n"})
		b.signs(f, v4)
		b.brings(f, v4, "tank")
		for range 2 { // what the first start saved is right for the second one
			f = b.comes()
			b.runs("pump="+v4, "tank="+v3)
			if r := b.plant.reqs[0]; r.Stay["tank"] != v3 || r.Why["tank"] != "" {
				t.Errorf("away %v: tank didn't take it, and the start asks for %+v", away, r)
			}
			b.turn(f)
			b.runs("pump="+v4, "tank="+v3)
		}
		v5 := b.version(map[string]string{"units/pump/nautilus.yaml": "name: pump\n# two\n"})
		b.signs(f, v5)
		b.brings(f, v5, "tank")
		f = b.comes()
		b.runs("pump="+v5, "tank="+v3)
		if v1 == v3 || f.st.Units["tank"].Refused != v5 {
			t.Errorf("away %v: %+v", away, f.st.Units)
		}
	}
}

// What is signed and what the units run can differ: the push comes before the apply, or after it. The units stay.
func TestAChangeOfTheBuildersThatIsHalfway(t *testing.T) {
	t.Parallel()
	t.Run("signed and not brought", func(t *testing.T) {
		t.Parallel()
		b, f, v1 := leads(t)
		v2 := b.version(map[string]string{"units/tank/nautilus.yaml": tankTwo})
		b.signs(f, v2)
		f = b.comes()
		b.runs("pump="+v2, "tank="+v1)
		if r := b.plant.reqs[0]; r.Stay["tank"] != v1 || r.Why["tank"] == "" {
			t.Errorf("%+v", r)
		}
		if u := f.st.Units["tank"]; u.Refused != "" || u.Good != v1 {
			t.Errorf("it never had its turn: %+v", u)
		}
		b.says("tank is on " + v1 + ", the version before " + v2 + ": not tried: this instance is the builder")
		// Another own go-ahead for the same version, heard later, brings tank nothing either.
		b.signs(f, v2)
		b.turn(f)
		b.runs("pump="+v2, "tank="+v1)
		// A person's hold and what comes after it: then it is to have what is approved.
		if err := f.putWay(way{LetGo: &word{"ann", time.Now().Add(time.Minute), v2}}); err != nil {
			t.Fatal(err)
		}
		b.comes()
		b.runs("pump="+v2, "tank="+v2)
	})
	t.Run("brought and not signed", func(t *testing.T) {
		t.Parallel()
		b, f, v1 := leads(t)
		// An old word to let go, newer than the go-ahead, doesn't take the unit back.
		if err := f.putWay(way{LetGo: &word{"ann", time.Now().Add(time.Minute), v1}}); err != nil {
			t.Fatal(err)
		}
		v2 := b.version(map[string]string{"units/tank/nautilus.yaml": tankTwo})
		b.brings(f, v2)
		for _, b.down = range []bool{true, false} {
			b.comes()
			b.runs("pump="+v1, "tank="+v2)
			b.says("tank is on " + v2 + ", which it ran last, and not on " + v1)
		}
	})
}

// says fails when the log hasn't what, or says of a unit that it stayed.
func (b *promoBox) says(what string) {
	b.t.Helper()
	all := strings.Join(b.log, "\n")
	if !strings.Contains(all, what) || strings.Contains(all, "stays on") || strings.Contains(all, "hasn't had") {
		b.t.Errorf("no %q in %s", what, all)
	}
}

// A unit that nobody holds stays on what it ran too, while another one is held.
func TestAHoldOnABuilderThatCantBuild(t *testing.T) {
	t.Parallel()
	b, f, v1 := leads(t)
	v2 := b.version(map[string]string{"units/tank/nautilus.yaml": tankTwo})
	b.signs(f, v2)
	b.brings(f, v2)
	f = b.comes()
	if err := b.goBack(f, v2); err != nil {
		t.Fatal(err)
	}
	b.runs("pump="+v2, "tank="+v1)
	b.down = true
	f = b.comes()
	b.runs("pump="+v2, "tank="+v1)
	if err := f.Held(); err == nil || !strings.Contains(err.Error(), "ann holds units here") {
		t.Errorf("%v", err)
	}
	if err := b.letGo(f, v2); err != nil {
		t.Fatal(err)
	}
	b.runs("pump="+v2, "tank="+v2)
	b.comes()
	b.runs("pump="+v2, "tank="+v2)
}

// One that didn't take the change that the person left stays too, when a go-ahead came since that changes another machine.
func TestAHoldBesideAUnitThatStayed(t *testing.T) {
	t.Parallel()
	b, f, v1 := leads(t)
	v2 := b.version(map[string]string{"units/tank/nautilus.yaml": tankTwo, "units/pump/nautilus.yaml": "name: pump\n# two\n"})
	b.signs(f, v2)
	b.brings(f, v2, "pump")
	f = b.comes()
	if err := b.goBack(f, v2); err != nil {
		t.Fatal(err)
	}
	b.runs("pump="+v1, "tank="+v1)
	v3 := b.version(map[string]string{"units/lift/nautilus.yaml": "name: lift\n"}) // on no machine yet
	b.signs(f, v3)
	f = b.comes()
	if f.Held() == nil {
		t.Error("the hold has ended")
	}
	b.runs("pump="+v1, "tank="+v1)
}

// Only a newer go-ahead of its own is taken from its own repo.
func TestWhatTheBuildersRepoHasIsChecked(t *testing.T) {
	t.Parallel()
	b, f, v1 := leads(t)
	v2 := b.version(map[string]string{"units/tank/nautilus.yaml": tankTwo})
	repo := b.own(f, v2)
	r := b.record()
	r.Number += 5
	rec, sig, err := b.key.Sign(r) // of the builder before it
	if err != nil {
		t.Fatal(err)
	}
	for _, x := range []struct {
		sig  []byte
		says string
	}{{sig, "it is one of a"}, {[]byte(strings.Repeat("A", len(sig)-1) + "\n"), "WARNING"}} {
		c, err := repo.WriteGoAhead(ctx, rec, x.sig, []string{v2})
		if err == nil {
			err = repo.SetGoRef(ctx, "go", c)
		}
		if err != nil {
			t.Fatal(err)
		}
		b.log, b.down = nil, true
		b.comes()
		b.runs("pump="+v1, "tank="+v1)
		if !strings.Contains(strings.Join(b.log, "\n"), x.says) {
			t.Errorf("no %q in %q", x.says, b.log)
		}
	}
}
