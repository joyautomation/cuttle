package gatebrowser

import (
	"archive/zip"
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/joyautomation/cuttle/internal/sandbox"
)

// browserFile is the browser's own program, the one file of the zip that is run.
const browserFile = "chrome-headless-shell"

// listFile holds the hash of every other file in the folder. Its first line is
// the hash of the zip they came from.
const listFile = "files.sha256"

// unpack writes the zip's files into dir, with the launcher and the list. The
// zip has the right hash by now. All the same it is read as if a stranger had
// made it: everything it names is judged before the first file is written, and
// os.Root keeps every write in dir. The modes are ours, never the zip's.
func unpack(ctx context.Context, r io.ReaderAt, size int64, dir, top, zipSum string, lim Limits) error {
	z, err := zip.NewReader(r, size)
	if err != nil {
		return fmt.Errorf("the zip: %w", err)
	}
	files, err := judge(z.File, top, lim)
	if err != nil {
		return fmt.Errorf("the zip: %w", err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	sums := map[string]string{}
	write := func(name string, mode fs.FileMode, src io.Reader) error {
		if err := makeDirsIn(root, path.Dir(name)); err != nil {
			return err
		}
		f, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return err
		}
		defer f.Close()
		h := sha256.New()
		// For a file of the zip this fails at the first byte past the size that
		// judge saw.
		if _, err := io.Copy(io.MultiWriter(f, h), src); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		sums[name] = hex.EncodeToString(h.Sum(nil))
		if err := f.Chmod(mode); err != nil {
			return err
		}
		return f.Close()
	}
	for _, name := range slices.Sorted(maps.Keys(files)) {
		if err := ctx.Err(); err != nil {
			return err
		}
		f := files[name]
		if f.Mode().IsDir() {
			if err := makeDirsIn(root, name); err != nil {
				return err
			}
			continue
		}
		mode := fs.FileMode(0o644)
		if name == browserFile {
			mode = 0o755
		}
		src, err := f.Open()
		if err != nil {
			return fmt.Errorf("the zip: %s: %w", name, err)
		}
		err = write(name, mode, src)
		src.Close()
		if err != nil {
			return fmt.Errorf("the zip: %w", err)
		}
	}
	if sums[browserFile] == "" {
		return fmt.Errorf("the zip has no %s", browserFile)
	}
	if err := write(sandbox.BrowserLauncher, 0o755, strings.NewReader(sandbox.BrowserLauncherText)); err != nil {
		return err
	}
	var list bytes.Buffer
	fmt.Fprintf(&list, "zip %s\n", zipSum)
	for _, name := range slices.Sorted(maps.Keys(sums)) {
		fmt.Fprintf(&list, "%s  %s\n", sums[name], name)
	}
	if err := write(listFile, 0o644, &list); err != nil {
		return err
	}
	return root.Chmod(".", 0o755)
}

// judge returns the zip's entries by their path under top, the one folder that
// holds everything, or says why the zip won't do.
func judge(entries []*zip.File, top string, lim Limits) (map[string]*zip.File, error) {
	if len(entries) > lim.Files {
		return nil, fmt.Errorf("it holds more than %d files", lim.Files)
	}
	files := map[string]*zip.File{}
	var total uint64
	for _, f := range entries {
		full, isDir := strings.CutSuffix(f.Name, "/")
		// Links, devices, pipes and sockets have a type; so has a folder.
		if t := f.Mode().Type(); t != 0 && t != fs.ModeDir || t.IsDir() != isDir {
			return nil, fmt.Errorf("%q is neither a file nor a folder", f.Name)
		}
		if full == top && isDir {
			continue
		}
		name, ok := strings.CutPrefix(full, top+"/")
		if !ok || !filepath.IsLocal(name) || path.Clean(name) != name || strings.ContainsFunc(name, func(r rune) bool { return r < ' ' || r == 0x7f || r == '\\' }) {
			return nil, fmt.Errorf("%q is not a plain path in the folder %s", f.Name, top)
		}
		if name == sandbox.BrowserLauncher || name == listFile {
			return nil, fmt.Errorf("it holds a file %s, which Cuttle writes itself", name)
		}
		if files[name] != nil {
			return nil, fmt.Errorf("it holds %q twice", name)
		}
		if f.UncompressedSize64 > uint64(lim.FileBytes) {
			return nil, fmt.Errorf("%s is larger than %d bytes", name, lim.FileBytes)
		}
		if total += f.UncompressedSize64; total > uint64(lim.TotalBytes) {
			return nil, fmt.Errorf("its files are larger than %d bytes together", lim.TotalBytes)
		}
		files[name] = f
	}
	return files, nil
}

func makeDirsIn(root *os.Root, dir string) error {
	if dir == "." || dir == "/" {
		return nil
	}
	if err := makeDirsIn(root, path.Dir(dir)); err != nil {
		return err
	}
	if err := root.Mkdir(dir, 0o700); errors.Is(err, fs.ErrExist) {
		return nil // a file by that name fails at the next step
	} else if err != nil {
		return err
	}
	return root.Chmod(dir, 0o755)
}

// ErrNotInstalled: there is no folder for this version.
var ErrNotInstalled = errors.New("the browser is not installed")

// CheckFiles compares the folder with the list that the install wrote: the same
// files, no more and no fewer, from the zip with this hash. It finds a disk that
// went bad and a change made by mistake. Someone who can write to the folder can
// change the list too.
func CheckFiles(dir, zipSum string) error {
	if _, err := os.Lstat(dir); errors.Is(err, fs.ErrNotExist) {
		return ErrNotInstalled
	}
	b, err := os.ReadFile(filepath.Join(dir, listFile))
	if err != nil {
		return err
	}
	lines := bufio.NewScanner(bytes.NewReader(b))
	if !lines.Scan() || lines.Text() != "zip "+zipSum {
		return fmt.Errorf("%s is from another download than this Cuttle's", dir)
	}
	want := map[string]string{}
	for lines.Scan() {
		sum, name, ok := strings.Cut(lines.Text(), "  ")
		if !ok {
			return fmt.Errorf("%s: a line that isn't a hash and a name", filepath.Join(dir, listFile))
		}
		want[name] = sum
	}
	if err := lines.Err(); err != nil {
		return err
	}
	err = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		name, err := filepath.Rel(dir, p)
		if err != nil || name == listFile {
			return err
		}
		if want[name] == "" || !d.Type().IsRegular() {
			return fmt.Errorf("%s doesn't belong there", p)
		}
		sum, err := sumOf(p)
		if err == nil && sum != want[name] {
			err = fmt.Errorf("%s has changed", p)
		}
		delete(want, name)
		return err
	})
	if err != nil {
		return err
	}
	for name := range want {
		return fmt.Errorf("%s is missing", filepath.Join(dir, name))
	}
	return nil
}

func sumOf(p string) (string, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	_, err = io.Copy(h, f)
	return hex.EncodeToString(h.Sum(nil)), err
}
