package gatebrowser

import (
	"errors"
	"io/fs"
	"os"

	"github.com/joyautomation/cuttle/internal/sandbox"
)

// ErrNotInstalled: there is no folder for this version.
var ErrNotInstalled = errors.New("the browser is not installed")

// Check says whether the folder holds the browser of the zip with this hash and
// may be used: ErrNotInstalled, or an error that says what is wrong. A render
// checks the owners, the modes and the launcher again by itself, but not the
// files' hashes.
func Check(dir, zipSum string) error {
	if _, err := os.Lstat(dir); errors.Is(err, fs.ErrNotExist) {
		return ErrNotInstalled
	}
	if err := sandbox.CheckBrowser(dir); err != nil {
		return err
	}
	return checkFiles(dir, zipSum)
}
