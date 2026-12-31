package system

// Readers are the units of the repo at dir that import from the Sparkplug node of unit, sorted.
// sure is false when a unit, or a file that it imports by, couldn't be read, or names what it reads in
// a way that can't be told from here: another may be a reader too.
func Readers(dir, unit string) (readers []string, sure bool, err error) {
	c, err := open(dir)
	if err != nil {
		return nil, false, err
	}
	defer c.root.Close()
	units := map[string]*unitInfo{}
	names := c.unitDirs()
	for _, u := range names {
		units[u] = c.loadUnit(u)
	}
	sure = true
	for _, f := range c.findings {
		// An opcua-client import is one of IDRemoteOther.
		if !f.Warning && (f.ID == IDManifest || f.ID == "cuttle/truncated" || f.ID == IDImport || f.ID == IDRemoteOther) {
			sure = false
		}
	}
	of := units[unit]
	if of == nil || !of.publishes {
		return nil, sure, nil
	}
	for _, u := range names {
		for _, im := range units[u].imports {
			if u != unit && im.group == of.group && im.node == of.edge {
				readers = append(readers, u)
				break
			}
		}
	}
	return readers, sure, nil
}
