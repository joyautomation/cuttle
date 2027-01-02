package gap

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"

	"github.com/joyautomation/reef/internal/manifest"
)

// designFiles lists the files that the design's hash covers, in the order of a walk. named are the files that the
// design names. What is no part of the design is passed over by its name, so that nothing there is opened or
// followed. What is part of it and isn't a file or a folder is listed: to read it is then an error.
func designFiles(fsys fs.FS, format manifest.Format, named []string) ([]string, error) {
	var out []string
	err := fs.WalkDir(fsys, ".", func(p string, d fs.DirEntry, err error) error {
		dir := d != nil && d.IsDir()
		if p != "." && !format.InDesign(p, dir, named) {
			if dir {
				return fs.SkipDir
			}
			return nil
		}
		if err != nil {
			return err
		}
		if (dir || d.Type().IsRegular()) && !format.RightKind(p, dir) {
			if dir {
				return &fs.PathError{Op: "read", Path: p, Err: errors.New("is a folder, and a file belongs there")}
			}
			return &fs.PathError{Op: "read", Path: p, Err: errors.New("is a file, and a folder belongs there")}
		}
		if !dir {
			out = append(out, p)
		}
		return nil
	})
	return out, err
}

// hashDesign hashes the paths and contents of the design's files. What can't be read, as a link, is an error: the
// hash says which design was judged.
func hashDesign(fsys fs.FS, format manifest.Format, named []string) (string, error) {
	files, err := designFiles(fsys, format, named)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	for _, p := range files {
		b, err := fs.ReadFile(fsys, p)
		if err != nil {
			return "", err
		}
		fmt.Fprintf(h, "%s\x00%d\x00", p, len(b))
		h.Write(b)
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil)), nil
}

// namedFiles are the files that the site manifest names.
func namedFiles(m *manifest.Manifest) []string {
	var out []string
	for _, n := range m.NamedFiles() {
		out = append(out, n.File)
	}
	return out
}
