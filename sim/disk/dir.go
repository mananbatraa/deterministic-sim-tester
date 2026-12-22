package disk

import (
	"slices"
	"strings"
)

type entry struct {
	name string
	file *file
}

// directory is a list of files, sorted by name.
type directory []entry

func (d directory) find(name string) (int, bool) {
	return slices.BinarySearchFunc(d, name, func(e entry, n string) int { return strings.Compare(e.name, n) })
}

func (d directory) lookup(name string) *file {
	if i, ok := d.find(name); ok {
		return d[i].file
	}
	return nil
}

// dirChange is an unsynced change of a directory: the name removed goes away
// and then file appears as added. Either may be missing.
type dirChange struct {
	seq     uint64
	removed string
	added   string
	file    *file
}

func (d *directory) apply(c dirChange) {
	if i, ok := d.find(c.removed); ok {
		*d = slices.Delete(*d, i, i+1)
	}
	if c.file == nil {
		return
	}
	if i, ok := d.find(c.added); ok {
		(*d)[i].file = c.file
	} else {
		*d = slices.Insert(*d, i, entry{c.added, c.file})
	}
}
