package patcher

import (
	"bytes"
	"errors"
	"fmt"
	"slices"
	"strings"
)

const (
	murmurMultiplier = 0xc6a4a7935bd1e995
	murmurSeed       = 0x1337b33f
	recordSize       = 20 // both file and directory records
)

type bundleRecord struct {
	name string
	size int
}

// bundleIndex is a decoded _.index.bin. files holds 20-byte records:
// path hash (u64), bundle number, offset and size (u32 each).
type bundleIndex struct {
	bundles        []bundleRecord
	files          []byte
	directories    []byte
	pathsBundleRaw []byte
	paths          []byte
	format         bundleFormat
}

type fileEntry struct {
	bundle, offset, size int
}

func murmurPath(path string) uint64 {
	b := []byte(strings.ToLower(path))
	hash := murmurSeed ^ uint64(len(b))*murmurMultiplier
	for ; len(b) >= 8; b = b[8:] {
		word := le.Uint64(b) * murmurMultiplier
		word = (word ^ word>>47) * murmurMultiplier
		hash = (hash ^ word) * murmurMultiplier
	}
	if len(b) > 0 {
		var tail uint64
		for i, c := range b {
			tail |= uint64(c) << (8 * i)
		}
		hash = (hash ^ tail) * murmurMultiplier
	}
	hash = (hash ^ hash>>47) * murmurMultiplier
	return hash ^ hash>>47
}

func parsePathBlock(data []byte) ([]string, error) {
	var paths, prefixes []string
	buildingPrefixes := false
	for len(data) > 0 {
		if len(data) < 4 {
			return nil, errors.New("Truncated path entry prefix index")
		}
		prefixIndex := int(le.Uint32(data))
		data = data[4:]
		if prefixIndex == 0 {
			buildingPrefixes = !buildingPrefixes
			if buildingPrefixes {
				prefixes = nil
			}
			continue
		}
		end := bytes.IndexByte(data, 0)
		if end < 0 {
			return nil, errors.New("Unterminated path string in bundle index")
		}
		full := string(data[:end])
		if prefixIndex <= len(prefixes) {
			full = prefixes[prefixIndex-1] + full
		}
		if buildingPrefixes {
			prefixes = append(prefixes, full)
		} else {
			paths = append(paths, full)
		}
		data = data[end+1:]
	}
	return paths, nil
}

func parseIndexFile(b []byte) (*bundleIndex, error) {
	data, format, err := decodeBundle(b)
	if err != nil {
		return nil, err
	}
	index := &bundleIndex{format: format}

	truncated := false
	take := func(n int) []byte {
		if truncated || n > len(data) {
			truncated = true
			return nil
		}
		part := data[:n:n]
		data = data[n:]
		return part
	}
	readU32 := func() int {
		if part := take(4); part != nil {
			return int(le.Uint32(part))
		}
		return 0
	}

	for count := readU32(); count > 0 && !truncated; count-- {
		name := string(take(readU32()))
		index.bundles = append(index.bundles, bundleRecord{name, readU32()})
	}
	index.files = take(readU32() * recordSize)
	index.directories = take(readU32() * recordSize)
	if truncated {
		return nil, errors.New("Truncated bundle index")
	}
	index.pathsBundleRaw = data
	index.paths, _, err = decodeBundle(data)
	return index, err
}

// forEachPath calls fn with every path in the index, lower-cased.
func (x *bundleIndex) forEachPath(fn func(string)) error {
	for record := range slices.Chunk(x.directories, recordSize) {
		start, size := int(le.Uint32(record[8:])), int(le.Uint32(record[12:]))
		if start+size > len(x.paths) {
			return fmt.Errorf("Invalid directory path table range (%d..%d > %d)", start, start+size, len(x.paths))
		}
		paths, err := parsePathBlock(x.paths[start : start+size])
		if err != nil {
			return err
		}
		for _, path := range paths {
			fn(strings.ToLower(path))
		}
	}
	return nil
}

// locate returns the byte offset of each path's record within files.
func (x *bundleIndex) locate(paths []string) (map[string]int, error) {
	wanted := make(map[uint64]string, len(paths))
	for _, path := range paths {
		wanted[murmurPath(path)] = path
	}
	locations := make(map[string]int, len(paths))
	for cursor := 0; cursor < len(x.files) && len(wanted) > 0; cursor += recordSize {
		hash := le.Uint64(x.files[cursor:])
		path, ok := wanted[hash]
		if !ok {
			continue
		}
		delete(wanted, hash)
		entry := x.entry(cursor)
		if entry.bundle >= len(x.bundles) || entry.offset+entry.size > x.bundles[entry.bundle].size || entry.size == 0 {
			return nil, fmt.Errorf("Invalid indexed asset range for %s", path)
		}
		locations[path] = cursor
	}
	for _, path := range wanted {
		return nil, fmt.Errorf("Missing %d required indexed asset(s), including %s", len(wanted), path)
	}
	return locations, nil
}

func (x *bundleIndex) entry(cursor int) fileEntry {
	return fileEntry{
		bundle: int(le.Uint32(x.files[cursor+8:])),
		offset: int(le.Uint32(x.files[cursor+12:])),
		size:   int(le.Uint32(x.files[cursor+16:])),
	}
}

func (x *bundleIndex) setEntry(cursor int, e fileEntry) {
	le.PutUint32(x.files[cursor+8:], uint32(e.bundle))
	le.PutUint32(x.files[cursor+12:], uint32(e.offset))
	le.PutUint32(x.files[cursor+16:], uint32(e.size))
}

func (x *bundleIndex) hasBundle(name string) bool {
	return slices.ContainsFunc(x.bundles, func(b bundleRecord) bool { return b.name == name })
}

func (x *bundleIndex) serialize() []byte {
	out := le.AppendUint32(nil, uint32(len(x.bundles)))
	for _, bundle := range x.bundles {
		out = le.AppendUint32(out, uint32(len(bundle.name)))
		out = append(out, bundle.name...)
		out = le.AppendUint32(out, uint32(bundle.size))
	}
	out = slices.Grow(out, len(x.files)+len(x.directories)+len(x.pathsBundleRaw)+8)
	out = le.AppendUint32(out, uint32(len(x.files)/recordSize))
	out = append(out, x.files...)
	out = le.AppendUint32(out, uint32(len(x.directories)/recordSize))
	out = append(out, x.directories...)
	return append(out, x.pathsBundleRaw...)
}
