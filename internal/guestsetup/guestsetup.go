// Package guestsetup prints the script that makes a fresh Ubuntu guest ready
// for `cuttle runner`. It runs nothing: a person reads the script and runs it.
package guestsetup

import (
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode"

	"github.com/joyautomation/cuttle/internal/sandbox"
)

//go:embed setup.sh
var template string

// What the script installs beside cuttle. The sums are those that the makers
// publish: Anthropic in the release's manifest.json, Go on go.dev/dl.
// Tests hold them to the README, to the versions that the runner takes and to
// overlay/diagram/NAUTILUS_PIN.
const (
	claudeVersion  = "2.1.346"
	claudeSumAMD64 = "b76dfbed1b73751a5485bb8d44ea15325854909ac82010a77143b6210c220d06"
	claudeSumARM64 = "da5e5a2b886c5d1322ceaeb7f187007f7fb43bed5420e570d8de7f136d2f9efb"

	goVersion  = "1.27.5"
	goSumAMD64 = "174b28eaedab04ef98bf14ee72d24122d14f66fcde618c76028b61d9f88fff91"
	goSumARM64 = "6646f0fca41f88090aef3ebbfc2b93a80b33c329f16f8a140302809eea0ebbdb"

	nautRepo   = "https://github.com/joyautomation/nautilus.git"
	nautCommit = "ebe6bf2b0a9309fb394b4f6e626f272c30f058df"
)

// Script is the setup that installs the program at exe, which is the cuttle
// that prints it. The script names that file and its sum, so it needs no
// download of cuttle and installs no other.
func Script(exe string) (string, error) {
	exe, err := filepath.EvalSymlinks(exe)
	if err != nil {
		return "", err
	}
	if !filepath.IsAbs(exe) {
		return "", fmt.Errorf("%q isn't a full path", exe)
	}
	// A person reads the script in a terminal, which such a character could fool.
	if strings.ContainsFunc(exe, func(r rune) bool { return !unicode.IsPrint(r) || r == unicode.ReplacementChar }) {
		return "", fmt.Errorf("the path %q has a character that can't be shown: move cuttle to another folder", exe)
	}
	sum, err := sumOf(exe)
	if err != nil {
		return "", err
	}
	s := strings.NewReplacer(
		"@CUTTLE_FROM@", quote(exe), "@CUTTLE_SUM@", sum,
		"@CLAUDE_VERSION@", claudeVersion, "@CLAUDE_SUM_AMD64@", claudeSumAMD64, "@CLAUDE_SUM_ARM64@", claudeSumARM64,
		"@GO_VERSION@", goVersion, "@GO_SUM_AMD64@", goSumAMD64, "@GO_SUM_ARM64@", goSumARM64,
		"@NAUT_REPO@", nautRepo, "@NAUT_COMMIT@", nautCommit,
		"@SANDBOX_SETUP@", strings.TrimSuffix(sandbox.UbuntuSetup, "\n"),
	).Replace(template)
	return s, nil
}

func sumOf(file string) (string, error) {
	f, err := os.Open(file)
	if err != nil {
		return "", err
	}
	defer f.Close()
	if fi, err := f.Stat(); err != nil || !fi.Mode().IsRegular() {
		return "", errors.Join(err, fmt.Errorf("%s isn't a file", file))
	}
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// quote is s as one word of sh, whatever is in it.
func quote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
