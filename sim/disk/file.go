package disk

import (
	"cmp"
	"slices"
)

// version is a state of a sector that has not been made durable.
type version struct {
	seq  uint64
	data []byte // the whole sector, or nil for zeros
}

// sector is a sector with unsynced changes.
type sector struct {
	index    int
	versions []version // oldest first
}

// resize is an unsynced change of a file's size.
type resize struct {
	seq    uint64
	size   int
	shrink bool
}

// file is the content of a file. It does not know its name.
type file struct {
	cache   []byte   // what the operating system shows
	durable []byte   // what is on the disk
	dirty   []sector // sorted by index
	resizes []resize // oldest first
}

// sectorsFor returns how many sectors hold size bytes.
func sectorsFor(size, sectorSize int) int { return (size + sectorSize - 1) / sectorSize }

// write changes the cached content. If more than limit unsynced states of a
// sector or of the size pile up, some of those in the middle are forgotten. A
// limit of zero keeps them all, which is necessary while a sync is in progress:
// it refers to the states of the moment when it began.
func (f *file) write(seq uint64, off int, p []byte, sectorSize, limit int) {
	if len(p) == 0 {
		return
	}
	end := off + len(p)
	if end > len(f.cache) {
		f.setSize(seq, end, limit)
	}
	copy(f.cache[off:end], p)

	first, last := off/sectorSize, (end-1)/sectorSize
	// One copy of all sectors touched, shared by their versions. It is never
	// written to again.
	image := make([]byte, (last-first+1)*sectorSize)
	copy(image, f.cache[first*sectorSize:])
	for i := first; i <= last; i++ {
		start := (i - first) * sectorSize
		f.addVersion(i, version{seq, image[start : start+sectorSize : start+sectorSize]}, limit)
	}
}

// truncate changes the size of the cached content.
func (f *file) truncate(seq uint64, size, sectorSize, limit int) {
	old := len(f.cache)
	if size == old {
		return
	}
	f.setSize(seq, size, limit)
	if size > old {
		return
	}
	// What was cut off must not come back when the file grows again.
	for i := size / sectorSize; i < sectorsFor(old, sectorSize); i++ {
		var data []byte
		if start := i * sectorSize; start < size {
			data = make([]byte, sectorSize)
			copy(data, f.cache[start:size])
		}
		f.addVersion(i, version{seq, data}, limit)
	}
}

func (f *file) setSize(seq uint64, size, limit int) {
	shrink := size < len(f.cache)
	if shrink {
		f.cache = f.cache[:size]
	} else {
		f.cache = append(f.cache, make([]byte, size-len(f.cache))...)
	}
	if limit > 0 && !shrink && len(f.resizes) >= limit && !f.shrinking() {
		f.resizes = slices.Delete(f.resizes, 1, 2)
	}
	f.resizes = append(f.resizes, resize{seq, size, shrink})
}

func (f *file) shrinking() bool {
	return slices.ContainsFunc(f.resizes, func(r resize) bool { return r.shrink })
}

func (f *file) findDirty(index int) (int, bool) {
	return slices.BinarySearchFunc(f.dirty, index, func(s sector, i int) int { return cmp.Compare(s.index, i) })
}

func (f *file) addVersion(index int, v version, limit int) {
	i, ok := f.findDirty(index)
	if !ok {
		f.dirty = slices.Insert(f.dirty, i, sector{index: index})
	}
	s := &f.dirty[i]
	// An unsynced shrink refers to the version it created, so then all stay.
	if limit > 0 && len(s.versions) >= limit && !f.shrinking() {
		s.versions = slices.Delete(s.versions, 1, 2)
	}
	s.versions = append(s.versions, v)
}

// dirtyUpTo returns how many sectors have unsynced versions up to seq limit.
func (f *file) dirtyUpTo(limit uint64) int {
	n := 0
	for i := range f.dirty {
		if f.dirty[i].versions[0].seq <= limit {
			n++
		}
	}
	return n
}

// clean reports whether everything is durable, or lost for good.
func (f *file) clean() bool { return len(f.dirty) == 0 && len(f.resizes) == 0 }

// everything picks the newest of n changes, which is what a sync does.
func everything(n int) int { return n }

// settle ends the uncertainty about all changes up to seq limit. pick(n)
// returns how many of n successive changes reached the disk, from 0 to n; it is
// asked once for the size and once per sector. The other changes are forgotten.
// settle returns the sectors it wrote and how many did not reach their newest
// state.
func (f *file) settle(limit uint64, sectorSize int, pick func(n int) int) (written []int, stale int) {
	n := 0
	for n < len(f.resizes) && f.resizes[n].seq <= limit {
		n++
	}
	size := len(f.durable)
	chosen := pick(n)
	if chosen > 0 {
		size = f.resizes[chosen-1].size
	}
	// Cutting off the end of a file and zeroing it go together. If the cut
	// happened, the zeros are there; if not, nothing written after it is.
	var after, before uint64 = 0, limit + 1
	for i, r := range f.resizes[:n] {
		if r.shrink && i < chosen {
			after = r.seq
		} else if r.shrink {
			before = r.seq
			break
		}
	}
	f.resizes = slices.Delete(f.resizes, 0, n)

	f.durable = resized(f.durable, max(size, len(f.durable)))
	left := f.dirty[:0]
	for _, s := range f.dirty {
		var lo, hi, all int
		for _, v := range s.versions {
			if v.seq <= after {
				lo++
			}
			if v.seq < before {
				hi++
			}
			if v.seq <= limit {
				all++
			}
		}
		if all > 0 {
			k := lo + pick(hi-lo)
			if k > 0 {
				f.store(s.index*sectorSize, sectorSize, s.versions[k-1].data)
				written = append(written, s.index)
			}
			if k < all {
				stale++
			}
			s.versions = slices.Delete(s.versions, 0, all)
		}
		if len(s.versions) > 0 {
			left = append(left, s)
		}
	}
	clear(f.dirty[len(left):])
	f.dirty = left
	f.durable = resized(f.durable, size)
	return written, stale
}

// store puts a sector on the disk, as far as it lies within the file.
func (f *file) store(start, sectorSize int, data []byte) {
	if start >= len(f.durable) {
		return
	}
	dst := f.durable[start:min(start+sectorSize, len(f.durable))]
	if data == nil {
		clear(dst)
		return
	}
	copy(dst, data)
}

// resized cuts b off or extends it with zeros.
func resized(b []byte, size int) []byte {
	if size <= len(b) {
		return b[:size]
	}
	return append(b, make([]byte, size-len(b))...)
}

// reload drops the cache, as a reboot does. All changes must be settled.
func (f *file) reload() { f.cache = slices.Clone(f.durable) }

// flip inverts one bit on the disk. Reads see it at once unless the sector was
// written to since the last sync.
func (f *file) flip(bit, sectorSize int) {
	at, mask := bit/8, byte(1)<<(bit%8)
	f.durable[at] ^= mask
	if _, dirty := f.findDirty(at / sectorSize); !dirty && at < len(f.cache) {
		f.cache[at] ^= mask
	}
}
