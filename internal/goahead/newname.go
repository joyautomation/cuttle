package goahead

import "fmt"

// ByNewName is what a person does to have another unit in the place of unit on the instance to, while from has it or may run
// it. It is two changes, and in this order: a new name passes each check, so with one change both controllers could run.
func ByNewName(unit, from, to string) string {
	return fmt.Sprintf("do it in two changes: first take %[1]s out of system.yaml, and only when it has ended on %[2]s, put it on %[3]s with a new name", unit, from, to)
}
