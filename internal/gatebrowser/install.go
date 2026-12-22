package gatebrowser

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/sys/unix"

	"github.com/joyautomation/cuttle/internal/sandbox"
)

// Limits bound what a zip may bring. The real one has about 300 files, 230 MiB
// in the largest and 300 MiB in all.
type Limits struct {
	ZipBytes   int64
	Files      int // folders count too
	FileBytes  int64
	TotalBytes int64
}

var defaultLimits = Limits{ZipBytes: 300 << 20, Files: 1000, FileBytes: 400 << 20, TotalBytes: 600 << 20}

// Installer puts the pinned browser in Root/<version>. It runs only when a
// person asks for it: nothing else in Cuttle downloads a browser.
type Installer struct {
	Pin      Pin
	Platform string
	Root     string
	Limits   Limits // zero: the default
	Client   *http.Client
	Logf     func(format string, a ...any)
}

// ErrNoHash: the pin has no hash for this platform yet.
var ErrNoHash = errors.New("this version of Cuttle can't install a browser: it doesn't have the checksum of the download yet. A later version will")

// Install downloads the zip, or reads it from the file from, and unpacks it only
// if its hash is the pin's. It returns the browser's folder. When it fails, it
// leaves everything as it was, but for empty folders when another install ran at
// the same time.
func (in *Installer) Install(ctx context.Context, from string) (dir string, err error) {
	dl, ok := in.Pin.Platforms[in.Platform]
	if !ok {
		return "", errors.New("there is no browser for this kind of machine: it needs Linux on x86-64 or arm64")
	}
	if dl.SHA256 == "" {
		return "", ErrNoHash
	}
	lim := in.Limits
	if lim == (Limits{}) {
		lim = defaultLimits
	}
	dir = filepath.Join(in.Root, in.Pin.Version)
	// First, since the sandbox wouldn't start with such a folder.
	if err := sandbox.CheckParents(dir); err != nil {
		return "", err
	}
	undo, err := makeDirs(in.Root)
	defer func() {
		if err != nil {
			undo()
		}
	}()
	if err != nil {
		return "", err
	}
	lock, err := os.Open(in.Root)
	if err != nil {
		return "", err
	}
	defer lock.Close()
	if err := unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		undo = func() {} // the other one works in these folders now
		return "", fmt.Errorf("another install is running in %s (%w)", in.Root, err)
	}
	if CheckFiles(dir, dl.SHA256) == nil {
		in.logf("%s is installed already", dir)
		return dir, nil
	}
	// What an install that was killed left behind. Nobody else holds the lock.
	for _, pat := range []string{".new-*", ".old-*"} {
		left, _ := filepath.Glob(filepath.Join(in.Root, pat))
		for _, l := range left {
			os.RemoveAll(l)
		}
	}
	stage, err := os.MkdirTemp(in.Root, ".new-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(stage) // gone by then when all went well

	zip, size, err := in.fetch(ctx, dl, from, stage, lim.ZipBytes)
	if err != nil {
		return "", err
	}
	defer zip.Close()
	in.logf("unpacking")
	if err := unpack(ctx, zip, size, stage, "chrome-headless-shell-"+in.Platform, dl.SHA256, lim); err != nil {
		return "", err
	}
	if err := swap(stage, dir); err != nil {
		return "", err
	}
	return dir, nil
}

func (in *Installer) logf(f string, a ...any) {
	if in.Logf != nil {
		in.Logf(f, a...)
	}
}

// makeDirs makes the folders of path that aren't there, for this user alone to
// write to whatever the umask. undo removes those it made, if they are empty.
// One that another install makes at the same time is that one's.
func makeDirs(path string) (undo func(), err error) {
	var made []string
	undo = func() {
		for i := len(made) - 1; i >= 0; i-- {
			os.Remove(made[i])
		}
	}
	var missing []string
	for p := path; ; p = filepath.Dir(p) {
		if _, err := os.Lstat(p); err == nil {
			break
		} else if !errors.Is(err, fs.ErrNotExist) {
			return undo, err
		}
		missing = append(missing, p)
	}
	for i := len(missing) - 1; i >= 0; i-- {
		if err := os.Mkdir(missing[i], 0o700); errors.Is(err, fs.ErrExist) {
			continue
		} else if err != nil {
			return undo, err
		}
		made = append(made, missing[i])
		if err := os.Chmod(missing[i], 0o755); err != nil {
			return undo, err
		}
	}
	return undo, nil
}

// fetch copies the zip into a file of ours without a name, and hashes what it
// writes. So what gets unpacked is what was hashed, whatever happens to from
// meanwhile.
func (in *Installer) fetch(ctx context.Context, dl Download, from, tmp string, limit int64) (_ *os.File, size int64, err error) {
	var src io.ReadCloser
	if from != "" {
		// Without O_NONBLOCK a pipe would hang here.
		f, err := os.OpenFile(from, os.O_RDONLY|unix.O_NONBLOCK, 0)
		if err != nil {
			return nil, 0, err
		}
		if fi, err := f.Stat(); err != nil || !fi.Mode().IsRegular() {
			f.Close()
			return nil, 0, fmt.Errorf("%s is not a file", from)
		}
		src = f
	} else {
		in.logf("downloading %s", dl.URL)
		if src, err = in.get(ctx, dl.URL); err != nil {
			return nil, 0, err
		}
	}
	defer src.Close()
	f, err := os.CreateTemp(tmp, ".zip-")
	if err != nil {
		return nil, 0, err
	}
	defer func() {
		if err != nil {
			f.Close()
		}
	}()
	if err := os.Remove(f.Name()); err != nil {
		return nil, 0, err
	}
	h := sha256.New()
	size, err = io.Copy(io.MultiWriter(f, h), io.LimitReader(src, limit+1))
	if err != nil {
		return nil, 0, fmt.Errorf("reading the zip: %w", err)
	}
	if size > limit {
		return nil, 0, fmt.Errorf("the zip is larger than %d bytes", limit)
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != dl.SHA256 {
		return nil, 0, fmt.Errorf("this is not the zip that Cuttle knows, and nothing was unpacked: its sha256 is %s and must be %s (the zip is at %s)", got, dl.SHA256, dl.URL)
	}
	return f, size, nil
}

// get follows no redirect: the pin names the file itself.
func (in *Installer) get(ctx context.Context, url string) (io.ReadCloser, error) {
	c := http.Client{Timeout: 30 * time.Minute}
	if in.Client != nil {
		c = *in.Client
	}
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.Do(req)
	if err != nil {
		return nil, fmt.Errorf("the download failed: %w. On a machine without internet, fetch the zip elsewhere and give it with --from", err)
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, fmt.Errorf("the download failed: %s answered %s", url, resp.Status)
	}
	return resp.Body, nil
}

// swap puts stage at dir. A folder that is there already is one that
// CheckFiles found fault with; it comes back if the new one can't take its place.
func swap(stage, dir string) error {
	old := filepath.Join(filepath.Dir(dir), ".old-"+filepath.Base(stage))
	switch err := os.Rename(dir, old); {
	case errors.Is(err, fs.ErrNotExist):
		return os.Rename(stage, dir)
	case err != nil:
		return err
	}
	if err := os.Rename(stage, dir); err != nil {
		return errors.Join(err, os.Rename(old, dir))
	}
	return os.RemoveAll(old)
}
