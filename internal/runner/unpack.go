package runner

// Unpacking a round's context.tar. The archive comes from
// the server, so it is read as if hostile: through an os.Root on a fresh
// dir, regular files and directories only, every name checked, every size
// counted as it arrives. Even a hostile server can't make the runner write
// outside the round dir.

import (
	"archive/tar"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
)

// Caps on a context archive. The tree is an export of main (ingest's caps),
// plus context.md, naut's guide and the attachments (10 of at most 20 MiB).
const (
	ctxMaxEntries = 25_000
	ctxMaxBytes   = 512 << 20 // the whole stream, headers included
	ctxMaxFile    = 32 << 20
	ctxMaxPath    = 1024
	ctxMaxDepth   = 40
)

var errBadContext = errors.New("the server's context archive breaks the rules")

// countReader counts bytes read and refuses past a cap.
type countReader struct {
	r   io.Reader
	n   int64
	max int64
}

func (c *countReader) Read(p []byte) (int, error) {
	if c.n >= c.max {
		return 0, fmt.Errorf("%w: over %d bytes", errBadContext, c.max)
	}
	if int64(len(p)) > c.max-c.n {
		p = p[:c.max-c.n]
	}
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

// checkName refuses any name that isn't a plain relative path.
func checkName(name string) (string, error) {
	n := strings.TrimSuffix(name, "/")
	if n == "" || len(n) > ctxMaxPath || strings.HasPrefix(n, "/") || strings.ContainsRune(n, 0) {
		return "", fmt.Errorf("%w: entry %q", errBadContext, name)
	}
	parts := strings.Split(n, "/")
	if len(parts) > ctxMaxDepth {
		return "", fmt.Errorf("%w: entry %q is too deep", errBadContext, name)
	}
	for _, c := range parts {
		if c == "" || c == "." || c == ".." || len(c) > 255 {
			return "", fmt.Errorf("%w: entry %q", errBadContext, name)
		}
	}
	return n, nil
}

// unpackContext writes the archive into dst, which must be a fresh empty
// directory. Files are made O_EXCL at 0644 (0755 with the owner's execute
// bit), directories at 0755: the sandbox reads them as another uid's view.
func unpackContext(r io.Reader, dst string) error {
	root, err := os.OpenRoot(dst)
	if err != nil {
		return err
	}
	defer root.Close()
	tr := tar.NewReader(&countReader{r: r, max: ctxMaxBytes})
	seen := map[string]bool{}
	for n := 0; ; n++ {
		h, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return fmt.Errorf("%w: %v", errBadContext, err)
		}
		if n >= ctxMaxEntries {
			return fmt.Errorf("%w: over %d entries", errBadContext, ctxMaxEntries)
		}
		name, err := checkName(h.Name)
		if err != nil {
			return err
		}
		if seen[name] {
			return fmt.Errorf("%w: %q twice", errBadContext, name)
		}
		seen[name] = true
		switch h.Typeflag {
		case tar.TypeDir:
			if err := root.MkdirAll(name, 0o755); err != nil {
				return fmt.Errorf("%w: %v", errBadContext, err)
			}
		case tar.TypeReg:
			if h.Size < 0 || h.Size > ctxMaxFile {
				return fmt.Errorf("%w: %q is over %d bytes", errBadContext, name, ctxMaxFile)
			}
			if i := strings.LastIndexByte(name, '/'); i > 0 {
				if err := root.MkdirAll(name[:i], 0o755); err != nil {
					return fmt.Errorf("%w: %v", errBadContext, err)
				}
			}
			mode := os.FileMode(0o644)
			if h.Mode&0o100 != 0 {
				mode = 0o755
			}
			f, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
			if err != nil {
				return fmt.Errorf("%w: %v", errBadContext, err)
			}
			got, err := io.Copy(f, io.LimitReader(tr, h.Size))
			if cerr := f.Close(); err == nil {
				err = cerr
			}
			if err != nil {
				return err
			}
			if got != h.Size {
				return fmt.Errorf("%w: %q is short", errBadContext, name)
			}
		default:
			return fmt.Errorf("%w: %q is not a file or directory", errBadContext, name)
		}
	}
}
