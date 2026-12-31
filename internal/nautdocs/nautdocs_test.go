package nautdocs

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const renew = "internal/nautdocs/renew.sh"

// The pages are those of the Nautilus that Cuttle is built for.
func TestThePagesAreThoseOfThePin(t *testing.T) {
	pin, err := os.ReadFile("../../overlay/diagram/NAUTILUS_PIN")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(pin), "\ncommit="+Commit+"\n") {
		t.Errorf("NAUTILUS_PIN has another commit than %s: run %s, and look at what has changed in the pages", Commit, renew)
	}
	for _, s := range []string{"`LOCAL_TIME`", "`TON`", "## Standard function blocks"} {
		if !strings.Contains(Functions, s) {
			t.Errorf("the functions lack %q", s)
		}
	}
	if !strings.Contains(Alarms, "\nalarms:\n") {
		t.Error("the page on alarms has no alarms: section")
	}
}

func TestThePagesAreCopies(t *testing.T) {
	src := os.Getenv("CUTTLE_TEST_NAUT_SRC")
	if src == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("in CI this test must run, not skip: CUTTLE_TEST_NAUT_SRC is not set")
		}
		t.Skip("set CUTTLE_TEST_NAUT_SRC to the Nautilus source at the pinned commit")
	}
	for p, page := range map[string]string{"docs/functions.md": Functions, "website/src/content/docs/guides/alarms.md": Alarms} {
		if b, err := os.ReadFile(filepath.Join(src, p)); err != nil || string(b) != page {
			t.Errorf("%s isn't the one of Nautilus: run %s (%v)", p, renew, err)
		}
	}
}
