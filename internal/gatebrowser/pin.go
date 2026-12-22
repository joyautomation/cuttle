// Package gatebrowser installs the browser that the gate opens a unit's
// screens in: Chrome's headless shell, one version for every machine, checked
// against a hash that is part of Cuttle.
package gatebrowser

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"time"
)

//go:embed pin.json
var pinFile []byte

// Pin is the one version Cuttle uses.
type Pin struct {
	Version string `json:"version"`
	// Released is the day Google released the version, not the day it was
	// written here: the browser's age counts from it.
	Released  Day                 `json:"released"`
	Platforms map[string]Download `json:"platforms"`
}

// Download is one platform's zip. SHA256 is empty until somebody has computed
// it, since Google publishes none, and then nothing can be installed.
type Download struct {
	URL    string `json:"url"`
	SHA256 string `json:"sha256"`
}

// Day is a date, as 2026-12-17.
type Day struct{ time.Time }

func (d *Day) UnmarshalJSON(b []byte) (err error) {
	d.Time, err = time.Parse(`"`+time.DateOnly+`"`, string(b))
	return err
}

var (
	versionRE = regexp.MustCompile(`^[0-9]+(\.[0-9]+){3}$`)
	sha256RE  = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// Pinned is the pin this Cuttle was built with.
func Pinned() (Pin, error) { return parsePin(pinFile) }

func parsePin(b []byte) (Pin, error) {
	var p Pin
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if err := d.Decode(&p); err != nil {
		return Pin{}, fmt.Errorf("the browser's pin: %w", err)
	}
	if !versionRE.MatchString(p.Version) || p.Released.IsZero() || len(p.Platforms) == 0 {
		return Pin{}, fmt.Errorf("the browser's pin needs a version, a date and a download")
	}
	for name, dl := range p.Platforms {
		if u, err := url.Parse(dl.URL); err != nil || u.Scheme != "https" || u.Host == "" {
			return Pin{}, fmt.Errorf("the browser's pin: %s: %q is not an https address", name, dl.URL)
		}
		if dl.SHA256 != "" && !sha256RE.MatchString(dl.SHA256) {
			return Pin{}, fmt.Errorf("the browser's pin: %s: %q is not a sha256", name, dl.SHA256)
		}
	}
	return p, nil
}

// Platform is this machine's name in the pin, or "".
func Platform() string {
	return map[string]string{"linux/amd64": "linux64", "linux/arm64": "linux-arm64"}[runtime.GOOS+"/"+runtime.GOARCH]
}

// DefaultRoot is the folder with a folder for each version. It isn't under
// /usr, which every sandbox sees. The path has no link up to the home folder,
// since the sandbox takes no path with a link in it.
func DefaultRoot() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	if !filepath.IsAbs(home) {
		return "", fmt.Errorf("$HOME is %q, which is not a full path", home)
	}
	if home, err = filepath.EvalSymlinks(home); err != nil {
		return "", err
	}
	return filepath.Join(home, ".local", "share", "cuttle", "browser"), nil
}
