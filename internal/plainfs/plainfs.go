// Package plainfs reads a folder that someone else may have made, and may be writing to. It is an io/fs.FS
// that follows no symbolic link below its root, opens regular files and folders only, so that a pipe or a
// device holds nobody, and reads no more than MaxFile of a file.
package plainfs

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"sort"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

// MaxFile is how large one file may be. What reef gap reads is some kilobytes, and a few megabytes where a
// large cluster lists its instances.
const MaxFile = 32 << 20

// maxName bounds a name, and with it how deep folders are entered.
const maxName = 4096

var (
	// ErrLink is the error for a symbolic link below the root, wherever it leads.
	ErrLink = errors.New("is a link, and no link is followed")
	// ErrNotRegular is the error for a pipe, a socket or a device.
	ErrNotRegular = errors.New("is neither a file nor a folder")
	// ErrTooLarge is the error for a file over MaxFile.
	ErrTooLarge = fmt.Errorf("is larger than %d MiB", MaxFile>>20)
)

// FS is one folder. A hard link is a file like any other to it: nothing tells which name is the first.
type FS struct {
	root *os.File
	// lookedAt runs between the look at an entry and its opening, for a test.
	lookedAt func(name string)
}

var (
	_ fs.ReadDirFS  = (*FS)(nil)
	_ fs.ReadFileFS = (*FS)(nil)
	_ fs.StatFS     = (*FS)(nil)
)

// Open opens the folder dir, which may be a link itself: the person names it.
func Open(dir string) (*FS, error) {
	fd, err := retry(func() (int, error) { return unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0) })
	if err != nil {
		return nil, &fs.PathError{Op: "open", Path: dir, Err: err}
	}
	return &FS{root: os.NewFile(uintptr(fd), dir)}, nil
}

// Close closes the folder. Files that were opened in it stay open.
func (f *FS) Close() error { return f.root.Close() }

// parent opens the folder that name is in, each step without following a link. The caller closes it.
func (f *FS) parent(name string) (int, error) {
	fd, err := retry(func() (int, error) { return unix.FcntlInt(f.root.Fd(), unix.F_DUPFD_CLOEXEC, 0) })
	if err != nil {
		return -1, err
	}
	steps := strings.Split(name, "/")
	for _, s := range steps[:len(steps)-1] {
		next, err := openAt(fd, s, unix.O_DIRECTORY)
		if errors.Is(err, unix.ENOTDIR) || errors.Is(err, unix.ELOOP) {
			// O_DIRECTORY says "not a folder" of a link too.
			if st, serr := statAt(fd, s); serr == nil && st.Mode().Type() == fs.ModeSymlink {
				err = ErrLink
			}
		}
		unix.Close(fd)
		if err != nil {
			return -1, err
		}
		fd = next
	}
	return fd, nil
}

// at calls do with the folder that name is in and name's last step.
func (f *FS) at(op, name string, do func(dir int, base string) error) error {
	fail := func(err error) error { return &fs.PathError{Op: op, Path: name, Err: err} }
	if !fs.ValidPath(name) || strings.IndexByte(name, 0) >= 0 {
		return fail(fs.ErrInvalid)
	}
	if len(name) > maxName {
		return fail(unix.ENAMETOOLONG)
	}
	dir, err := f.parent(name)
	if err != nil {
		return fail(err)
	}
	defer unix.Close(dir)
	if err := do(dir, path.Base(name)); err != nil {
		return fail(err)
	}
	return nil
}

// Open opens a regular file or a folder.
func (f *FS) Open(name string) (fs.File, error) {
	var out *file
	err := f.at("open", name, func(dir int, base string) error {
		// The look comes first, as the opening of a device can do something. What counts is what was opened.
		was, err := statAt(dir, base)
		if err != nil {
			return err
		}
		if err := plain(was); err != nil {
			return err
		}
		if f.lookedAt != nil {
			f.lookedAt(name)
		}
		fd, err := openAt(dir, base, unix.O_NONBLOCK)
		if errors.Is(err, unix.ELOOP) {
			return ErrLink
		}
		if errors.Is(err, unix.ENXIO) { // a socket
			return ErrNotRegular
		}
		if err != nil {
			return err
		}
		o := os.NewFile(uintptr(fd), name)
		var st unix.Stat_t
		_, err = retry(func() (int, error) { return 0, unix.Fstat(fd, &st) })
		is := info(base, &st)
		if err == nil {
			err = plain(is)
		}
		if err != nil {
			o.Close()
			return err
		}
		out = &file{File: o, name: name, info: is, left: MaxFile}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// plain says whether what i is of may be opened.
func plain(i fs.FileInfo) error {
	switch {
	case i.Mode().Type() == fs.ModeSymlink:
		return ErrLink
	case i.Mode().IsRegular() && i.Size() > MaxFile:
		return ErrTooLarge
	case !i.IsDir() && !i.Mode().IsRegular():
		return ErrNotRegular
	}
	return nil
}

// Stat is of a file or a folder, or of a pipe and the like. Of a link it is an error.
func (f *FS) Stat(name string) (fs.FileInfo, error) {
	var out fs.FileInfo
	err := f.at("stat", name, func(dir int, base string) (err error) {
		if out, err = statAt(dir, base); err == nil && out.Mode().Type() == fs.ModeSymlink {
			err = ErrLink
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// ReadFile reads a whole file.
func (f *FS) ReadFile(name string) ([]byte, error) {
	o, err := f.Open(name)
	if err != nil {
		return nil, err
	}
	defer o.Close()
	return io.ReadAll(o)
}

// ReadDir lists a folder by name. A link in it is an entry of the type fs.ModeSymlink.
func (f *FS) ReadDir(name string) ([]fs.DirEntry, error) {
	o, err := f.Open(name)
	if err != nil {
		return nil, err
	}
	defer o.Close()
	return o.(*file).ReadDir(-1)
}

// file is an open file or folder.
type file struct {
	*os.File
	name    string
	info    fs.FileInfo
	left    int64 // what may still be read
	entries []fs.DirEntry
	listed  bool
}

func (f *file) Stat() (fs.FileInfo, error) { return f.info, nil }

// Read counts, as a file can grow while it is read.
func (f *file) Read(p []byte) (int, error) {
	if f.info.IsDir() {
		return 0, &fs.PathError{Op: "read", Path: f.name, Err: unix.EISDIR}
	}
	if int64(len(p)) > f.left+1 {
		p = p[:f.left+1]
	}
	n, err := f.File.Read(p)
	if f.left -= int64(n); f.left < 0 {
		return 0, &fs.PathError{Op: "read", Path: f.name, Err: ErrTooLarge}
	}
	return n, err
}

// WriteTo hides the one of os.File, which doesn't count.
func (f *file) WriteTo(w io.Writer) (int64, error) { return io.Copy(w, struct{ io.Reader }{f}) }

// ReadDir looks at each entry from the open folder, never by a path.
func (f *file) ReadDir(n int) ([]fs.DirEntry, error) {
	if !f.listed {
		names, err := f.File.Readdirnames(-1)
		if err != nil {
			return nil, &fs.PathError{Op: "readdir", Path: f.name, Err: errors.Unwrap(err)}
		}
		sort.Strings(names)
		for _, name := range names {
			i, err := statAt(int(f.File.Fd()), name)
			if errors.Is(err, fs.ErrNotExist) {
				continue // gone since
			}
			if err != nil {
				return nil, &fs.PathError{Op: "stat", Path: path.Join(f.name, name), Err: err}
			}
			f.entries = append(f.entries, fs.FileInfoToDirEntry(i))
		}
		f.listed = true
	}
	if n <= 0 {
		n = len(f.entries)
	} else if len(f.entries) == 0 {
		return nil, io.EOF
	}
	n = min(n, len(f.entries))
	out := f.entries[:n:n]
	f.entries = f.entries[n:]
	return out, nil
}

func openAt(dir int, name string, flags int) (int, error) {
	return retry(func() (int, error) {
		return unix.Openat(dir, name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC|flags, 0)
	})
}

func statAt(dir int, name string) (fs.FileInfo, error) {
	var st unix.Stat_t
	if _, err := retry(func() (int, error) { return 0, unix.Fstatat(dir, name, &st, unix.AT_SYMLINK_NOFOLLOW) }); err != nil {
		return nil, err
	}
	return info(name, &st), nil
}

// retry calls f again when a signal cut it off.
func retry(f func() (int, error)) (int, error) {
	for {
		n, err := f()
		if !errors.Is(err, unix.EINTR) {
			return n, err
		}
	}
}

type fileInfo struct {
	name string
	size int64
	mode fs.FileMode
	at   time.Time
}

func info(name string, st *unix.Stat_t) fileInfo {
	m := fs.FileMode(uint32(st.Mode) & 0o777)
	switch uint32(st.Mode) & unix.S_IFMT {
	case unix.S_IFREG:
	case unix.S_IFDIR:
		m |= fs.ModeDir
	case unix.S_IFLNK:
		m |= fs.ModeSymlink
	case unix.S_IFIFO:
		m |= fs.ModeNamedPipe
	case unix.S_IFSOCK:
		m |= fs.ModeSocket
	default:
		m |= fs.ModeDevice
	}
	return fileInfo{name, st.Size, m, time.Unix(st.Mtim.Unix())}
}

func (i fileInfo) Name() string       { return i.name }
func (i fileInfo) Size() int64        { return i.size }
func (i fileInfo) Mode() fs.FileMode  { return i.mode }
func (i fileInfo) ModTime() time.Time { return i.at }
func (i fileInfo) IsDir() bool        { return i.mode.IsDir() }
func (i fileInfo) Sys() any           { return nil }
