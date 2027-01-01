package serve

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// testHookLookedAt runs between the look at a file of a run and its opening.
var testHookLookedAt = func() {}

var (
	errTwoNames = errors.New("the file has a second name, by a hard link, as a backup made with cp -al gives it; to end that, " +
		"delete this file in the backup, not here, and make backups with cp -a")
	errChanging = errors.New("the file is replaced again and again")
)

// readRun reads the file name in root, the folder that a unit runs in: exports/<export>/units/<unit>. The unit
// can write there, also while this reads. So no link is followed, neither at the end nor at one of those folders
// (an os.Root follows one that stays inside it, to another unit's folder say), nothing is waited for, and a file
// with a second name isn't taken, as it may be another one than the unit's.
func readRun(root, name string, most int64) ([]byte, error) {
	path := filepath.Join(root, name)
	dir, err := openRun(root)
	if err != nil {
		return nil, err
	}
	defer unix.Close(dir)
	f, err := openOwn(dir, name, path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return readOpen(f, path, most)
}

// openRun opens root, each of its last three folders without following a link.
func openRun(root string) (int, error) {
	const folder = unix.O_RDONLY | unix.O_DIRECTORY | unix.O_CLOEXEC
	units := filepath.Dir(root)
	export := filepath.Dir(units)
	at := filepath.Dir(export)
	fd, err := retry(func() (int, error) { return unix.Open(at, folder, 0) })
	if err != nil {
		return -1, &fs.PathError{Op: "open", Path: at, Err: err}
	}
	for _, p := range []string{export, units, root} {
		next, err := retry(func() (int, error) { return unix.Openat(fd, filepath.Base(p), folder|unix.O_NOFOLLOW, 0) })
		unix.Close(fd)
		if err != nil {
			return -1, &fs.PathError{Op: "open", Path: p, Err: err}
		}
		fd = next
	}
	return fd, nil
}

// openOwn opens the regular file name in dir, if that is its only name. The count is taken before the file is
// opened too: a second name can be gone again by the time of the second look. naut replaces its file at each
// save, so another file than the one looked at only means another look.
func openOwn(dir int, name, path string) (*os.File, error) {
	fail := func(op string, err error) (*os.File, error) { return nil, &fs.PathError{Op: op, Path: path, Err: err} }
	for range 10 {
		var was, is unix.Stat_t
		if _, err := retry(func() (int, error) { return 0, unix.Fstatat(dir, name, &was, unix.AT_SYMLINK_NOFOLLOW) }); err != nil {
			return fail("stat", err)
		}
		if was.Mode&unix.S_IFMT != unix.S_IFREG {
			return nil, notRegular(path)
		}
		if was.Nlink > 1 {
			return fail("open", errTwoNames)
		}
		testHookLookedAt()
		fd, err := retry(func() (int, error) {
			return unix.Openat(dir, name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
		})
		if errors.Is(err, unix.ELOOP) || errors.Is(err, unix.ENXIO) { // a link, or a socket
			return nil, notRegular(path)
		}
		if err != nil {
			return fail("open", err)
		}
		f := os.NewFile(uintptr(fd), path)
		if _, err := retry(func() (int, error) { return 0, unix.Fstat(fd, &is) }); err != nil {
			f.Close()
			return fail("stat", err)
		}
		if is.Dev == was.Dev && is.Ino == was.Ino && is.Nlink <= 1 { // 0: naut has replaced it since
			return f, nil
		}
		f.Close()
	}
	return fail("open", errChanging)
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
