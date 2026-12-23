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
	"strings"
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
	unlock, err := lockRoot(in.Root)
	if err != nil {
		return "", err
	}
	defer func() { unlock(err != nil) }()
	have := Check(dir, dl.SHA256)
	if have == nil {
		in.logf("%s is installed already", dir)
		return dir, nil
	}
	// What an install that was killed left behind. Nobody else holds the lock.
	ents, err := os.ReadDir(in.Root)
	if err != nil {
		return "", err
	}
	for _, e := range ents {
		if strings.HasPrefix(e.Name(), ".new-") || strings.HasPrefix(e.Name(), ".old-") {
			os.RemoveAll(filepath.Join(in.Root, e.Name()))
		}
	}
	stage, err := os.MkdirTemp(in.Root, ".new-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(stage) // gone by then when all went well

	// Another version of Cuttle's, and else as it was installed: the zip isn't
	// needed again. (Check looks at the launcher after the owners and modes.)
	if errors.Is(have, sandbox.ErrLauncher) && checkFiles(dir, dl.SHA256) == nil {
		in.logf("the browser is there, and gets this Cuttle's launcher")
		if err := relaunch(stage, dir); err != nil {
			return "", err
		}
		return dir, Check(dir, dl.SHA256)
	}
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

// testHook, when set, runs where another install can come between two steps.
var testHook = func(at string) {}

// lockRoot makes root and the folders above it where they are missing, and locks
// it for this install. unlock takes the folders it made away again when the
// install failed, before it lets go of the lock: after that they may be another
// install's.
func lockRoot(root string) (unlock func(failed bool), err error) {
	for range 10 {
		undo, err := makeDirs(root)
		if errors.Is(err, fs.ErrNotExist) {
			continue // a failing install has just taken a folder away
		}
		if err != nil {
			undo()
			return nil, err
		}
		testHook("made")
		lock, err := os.Open(root)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			undo()
			return nil, err
		}
		testHook("opened")
		if err := unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
			lock.Close()
			return nil, fmt.Errorf("another install is running in %s (%w)", root, err)
		}
		// The lock may be on a folder that was taken away before we had it.
		is, err1 := lock.Stat()
		now, err2 := os.Stat(root)
		if err1 != nil || err2 != nil || !os.SameFile(is, now) {
			lock.Close()
			continue
		}
		return func(failed bool) {
			if failed {
				undo()
			}
			testHook("undone")
			lock.Close()
			testHook("unlocked")
		}, nil
	}
	return nil, fmt.Errorf("another install keeps changing %s: try again", root)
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
		testHook("make")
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
	size, err = io.Copy(io.MultiWriter(f, h), io.LimitReader(untilDone{ctx, src}, limit+1))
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

// untilDone is a reader that ends with ctx: a copy of a file doesn't look at it.
type untilDone struct {
	ctx context.Context
	io.Reader
}

func (r untilDone) Read(b []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.Reader.Read(b)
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

// relaunch gives the browser in dir this Cuttle's launcher, and its list the hash
// of it. Cut off in between, the two don't fit, and the next install starts anew.
func relaunch(stage, dir string) error {
	list, err := os.ReadFile(filepath.Join(dir, listFile))
	if err != nil {
		return err
	}
	var out strings.Builder
	for l := range strings.Lines(string(list)) {
		if strings.HasSuffix(l, "  "+sandbox.BrowserLauncher+"\n") {
			h := sha256.Sum256([]byte(sandbox.BrowserLauncherText))
			l = hex.EncodeToString(h[:]) + "  " + sandbox.BrowserLauncher + "\n"
		}
		out.WriteString(l)
	}
	for _, f := range []struct {
		name, text string
		mode       fs.FileMode
	}{{sandbox.BrowserLauncher, sandbox.BrowserLauncherText, 0o755}, {listFile, out.String(), 0o644}} {
		p := filepath.Join(stage, f.name)
		if err := os.WriteFile(p, []byte(f.text), 0o600); err != nil {
			return err
		}
		if err := os.Chmod(p, f.mode); err != nil { // whatever the umask
			return err
		}
		if err := os.Rename(p, filepath.Join(dir, f.name)); err != nil {
			return err
		}
	}
	return nil
}

// swap puts stage at dir. A folder that is there already is one that
// Check found fault with; it comes back if the new one can't take its place.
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
