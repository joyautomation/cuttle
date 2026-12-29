package builder

import (
	"archive/tar"
	"io"
	"io/fs"
	"os"
	"path/filepath"
)

// writeContextTar builds <round>/context.tar from the round dir:
// job.json, brief.md, cuttle/context.md, cuttle/naut-guide.md, cuttle/attachments/…, and the
// export as tree/…, regular files only at 0644 or 0755. Everything in it
// was written by Cuttle. It is written to a temp file, fsynced and
// renamed, so that context.tar existing means it is complete; a retried
// fetch gets the same bytes.
func writeContextTar(dir string) error {
	tmp, err := os.CreateTemp(dir, ".tmp-context-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	tw := tar.NewWriter(tmp)
	add := func(name, src string) error {
		fi, err := os.Lstat(src)
		if err != nil {
			return err
		}
		if !fi.Mode().IsRegular() {
			return nil
		}
		mode := int64(0o644)
		if fi.Mode()&0o100 != 0 {
			mode = 0o755
		}
		if err := tw.WriteHeader(&tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: mode, Size: fi.Size()}); err != nil {
			return err
		}
		f, err := os.Open(src)
		if err != nil {
			return err
		}
		defer f.Close()
		_, err = io.Copy(tw, f)
		return err
	}
	for _, n := range []string{"job.json", "brief.md"} {
		if err := add(n, filepath.Join(dir, n)); err != nil {
			tmp.Close()
			return err
		}
	}
	for _, sub := range []struct{ src, as string }{{"cuttle", "cuttle"}, {"export", "tree"}} {
		root := filepath.Join(dir, sub.src)
		err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			rel, err := filepath.Rel(root, p)
			if err != nil {
				return err
			}
			return add(sub.as+"/"+filepath.ToSlash(rel), p)
		})
		if err != nil {
			tmp.Close()
			return err
		}
	}
	if err := tw.Close(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp.Name(), filepath.Join(dir, "context.tar")); err != nil {
		return err
	}
	return syncDir(dir)
}
