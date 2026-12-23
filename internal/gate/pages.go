package gate

import (
	"io/fs"
	"os"
	"path"
	"strings"
)

// ownPages lists the pages of the unit's own app by the names that naut gives
// them. app is the app's folder in the unit, as appDir has it.
func ownPages(udir, app string) (pages []string, err error) {
	unit, err := os.OpenRoot(udir)
	if err != nil {
		return nil, err
	}
	defer unit.Close()
	// Links aren't followed, by naut neither.
	routes := path.Join(app, "src", "routes")
	err = fs.WalkDir(unit.FS(), routes, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || d.Name() != "+page.svelte" {
			return err
		}
		pages = append(pages, "/"+strings.TrimPrefix(strings.TrimPrefix(path.Dir(p), routes), "/"))
		return nil
	})
	return pages, err
}
