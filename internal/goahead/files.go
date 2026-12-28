package goahead

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
)

// Files makes the hash of a version's files. The files go in by path, in byte order.
// Every field has a fixed size or its length before it, so no two sets of files give the
// same bytes. Git's own ids are SHA-1, and agents write the files.
type Files struct {
	h    hash.Hash
	left int
	last string
	err  error
}

// NewFiles is for n files.
func NewFiles(n int) *Files {
	f := &Files{h: sha256.New(), left: n}
	f.h.Write([]byte("cuttle files v1\n"))
	f.size(n)
	return f
}

func (f *Files) size(n int) {
	var b [8]byte
	binary.BigEndian.PutUint64(b[:], uint64(n))
	f.h.Write(b[:])
}

// Add is the next file.
func (f *Files) Add(path string, exec bool, content []byte) error {
	switch {
	case f.err != nil:
	case path == "" || path <= f.last:
		f.err = fmt.Errorf("go-ahead: the file %q is out of order or there twice", path)
	case f.left == 0:
		f.err = errors.New("go-ahead: more files than were counted")
	}
	if f.err != nil {
		return f.err
	}
	f.left, f.last = f.left-1, path
	mode := "100644"
	if exec {
		mode = "100755"
	}
	f.h.Write([]byte(mode))
	f.size(len(path))
	f.h.Write([]byte(path))
	f.size(len(content))
	f.h.Write(content)
	return nil
}

// Sum is the hash, once every file is in.
func (f *Files) Sum() (string, error) {
	if f.err == nil && f.left != 0 {
		f.err = errors.New("go-ahead: fewer files than were counted")
	}
	if f.err != nil {
		return "", f.err
	}
	return hex.EncodeToString(f.h.Sum(nil)), nil
}

// SumDir is the hash of an exported version: the regular files below dir, which must
// hold nothing else but directories.
func SumDir(dir string) (string, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return "", err
	}
	defer root.Close()
	exec := map[string]bool{}
	var paths []string
	err = fs.WalkDir(root.FS(), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		if !d.Type().IsRegular() {
			return fmt.Errorf("go-ahead: %s is not a regular file", filepath.Join(dir, p))
		}
		st, err := d.Info()
		if err != nil {
			return err
		}
		exec[p] = st.Mode().Perm()&0o100 != 0
		paths = append(paths, p)
		return nil
	})
	if err != nil {
		return "", err
	}
	sort.Strings(paths) // the walk goes by folder: a/b before a.c
	f := NewFiles(len(paths))
	for _, p := range paths {
		data, err := root.ReadFile(p)
		if err != nil {
			return "", err
		}
		if err := f.Add(p, exec[p], data); err != nil {
			return "", err
		}
	}
	return f.Sum()
}
