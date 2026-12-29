package patcher

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strings"
	"unicode/utf16"
)

// Content.ggpk is a chain of records, each starting with its length (u32) and a 4-byte tag:
//
//	GGPK  version (u32), offset of the root directory (u64), offset of the first free record (u64)
//	FILE  name length (u32), SHA-256 of the content, name, content
//	PDIR  name length (u32), entry count (u32), SHA-256 of the entries' digests, name, entries
//	FREE  offset of the next free record (u64), unused bytes
//
// Names are zero-terminated UTF-32. Entries are a name hash (u32) and a record offset (u64), sorted by hash.
const (
	packVersion     = 4
	packRootField   = 12
	packFreeField   = 20
	packHeaderSize  = 28
	packFreeHeader  = 16
	packEntrySize   = 12
	packMaxNameSize = 1000
)

var errPackChanged = errors.New("Content.ggpk 已被其他程式變動（可能是官方啟動器更新了遊戲），請重新執行。")

type digest = [sha256.Size]byte

type packRecord struct {
	isDir     bool
	name      string
	digest    digest
	data, end int64 // content or entries
}

type packEntry struct {
	hash   uint32
	offset int64
}

// packStore reads the tree below root. The patch never changes existing records: it writes new ones
// into unused space and then points the header at a new root directory.
type packStore struct {
	file       *os.File
	root       int64
	rootDigest digest // when the pack was opened; covers the content of every file
}

// packBackup is what it takes to undo a patch.
type packBackup struct {
	OriginalRoot       int64  `json:"originalRoot"`
	OriginalRootDigest string `json:"originalRootDigest"`
	OriginalSize       int64  `json:"originalSize"`
	PatchedRoot        int64  `json:"patchedRoot"`
	PatchedSize        int64  `json:"patchedSize"`
	PatchOffset        int64  `json:"patchOffset"`
	// The free record whose tail holds the patch, or 0 if the patch was added to the end of the file.
	FreeOffset int64 `json:"freeOffset"`
	FreeLength int64 `json:"freeLength"`
}

func openPack(path string) (*packStore, error) {
	file, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return nil, err
	}
	header := make([]byte, packHeaderSize)
	if _, err := file.ReadAt(header, 0); err != nil {
		file.Close()
		return nil, err
	}
	if string(header[4:8]) != "GGPK" || le.Uint32(header[8:]) != packVersion {
		file.Close()
		return nil, fmt.Errorf("不支援的 Content.ggpk 格式：%s", path)
	}
	s := &packStore{file: file, root: int64(le.Uint64(header[packRootField:]))}
	root, err := s.find("")
	if err != nil {
		file.Close()
		return nil, err
	}
	s.rootDigest = root.digest
	return s, nil
}

func (s *packStore) close() error { return s.file.Close() }

func (s *packStore) read(offset, length int64) ([]byte, error) {
	b := make([]byte, length)
	if _, err := s.file.ReadAt(b, offset); err != nil {
		return nil, fmt.Errorf("無法讀取 Content.ggpk（位置 %d）：%w", offset, err)
	}
	return b, nil
}

func (s *packStore) readField(offset int64) (int64, error) {
	b, err := s.read(offset, 8)
	if err != nil {
		return 0, err
	}
	return int64(le.Uint64(b)), nil
}

func (s *packStore) writeField(offset int64, value []byte) error {
	if _, err := s.file.WriteAt(value, offset); err != nil {
		return err
	}
	return s.file.Sync()
}

func (s *packStore) size() (int64, error) { return s.file.Seek(0, io.SeekEnd) }

func (s *packStore) record(offset int64) (packRecord, error) {
	head, err := s.read(offset, 12)
	if err != nil {
		return packRecord{}, err
	}
	record := packRecord{end: offset + int64(le.Uint32(head))}
	nameSize := int64(le.Uint32(head[8:]))
	digestAt := offset + 12
	switch string(head[4:8]) {
	case "PDIR":
		record.isDir = true
		digestAt += 4
	case "FILE":
	default:
		nameSize = 0
	}
	if nameSize < 1 || nameSize > packMaxNameSize {
		return record, fmt.Errorf("Content.ggpk 的紀錄無效（位置 %d）", offset)
	}
	b, err := s.read(digestAt, sha256.Size+nameSize*4)
	if err != nil {
		return record, err
	}
	copy(record.digest[:], b)
	name := make([]rune, nameSize-1)
	for i := range name {
		name[i] = rune(le.Uint32(b[sha256.Size+i*4:]))
	}
	record.name = string(name)
	record.data = digestAt + int64(len(b))
	if record.data > record.end {
		return record, fmt.Errorf("Content.ggpk 的紀錄無效（位置 %d）", offset)
	}
	return record, nil
}

func (s *packStore) entries(dir packRecord) ([]packEntry, error) {
	b, err := s.read(dir.data, dir.end-dir.data)
	if err != nil {
		return nil, err
	}
	entries := make([]packEntry, len(b)/packEntrySize)
	for i := range entries {
		entry := b[i*packEntrySize:]
		entries[i] = packEntry{le.Uint32(entry), int64(le.Uint64(entry[4:]))}
	}
	return entries, nil
}

// find returns the record at a path below the root.
func (s *packStore) find(path string) (packRecord, error) {
	current, err := s.record(s.root)
	if err != nil || path == "" {
		return current, err
	}
	for name := range strings.SplitSeq(path, "/") {
		entries, err := s.entries(current)
		if err != nil {
			return current, err
		}
		hash := packNameHash(name)
		i := slices.IndexFunc(entries, func(e packEntry) bool { return e.hash == hash })
		if i < 0 {
			return current, fmt.Errorf("Content.ggpk 缺少 %s，請先用官方啟動器完成下載或更新。", path)
		}
		if current, err = s.record(entries[i].offset); err != nil {
			return current, err
		}
	}
	return current, nil
}

func (s *packStore) readFile(path string) ([]byte, error) {
	record, err := s.find(path)
	if err != nil {
		return nil, err
	}
	data, err := s.read(record.data, record.end-record.data)
	if err != nil {
		return nil, err
	}
	if sha256.Sum256(data) != record.digest {
		return nil, fmt.Errorf("Content.ggpk 內的 %s 校驗不符，請用官方啟動器修復檔案。", path)
	}
	return data, nil
}

func (s *packStore) readIndex() ([]byte, error) { return s.readFile("Bundles2/" + indexFileName) }

func (s *packStore) readBundle(name string) ([]byte, error) {
	return s.readFile("Bundles2/" + name + bundleSuffix)
}

// allocate finds unused space for new records: the tail of a free record, such as the one the
// launcher leaves when it removes a patch, or else the end of the file.
func (s *packStore) allocate(length int64) (*packBackup, error) {
	root, err := s.find("")
	if err != nil {
		return nil, err
	}
	if root.digest != s.rootDigest {
		return nil, errPackChanged
	}
	size, err := s.size()
	if err != nil {
		return nil, err
	}
	backup := &packBackup{
		OriginalRoot: s.root, OriginalRootDigest: hex.EncodeToString(root.digest[:]), OriginalSize: size,
		PatchedSize: size + length, PatchOffset: size,
	}
	free, err := s.readField(packFreeField)
	if err != nil {
		return nil, err
	}
	for free != 0 {
		header, err := s.read(free, packFreeHeader)
		if err != nil {
			return nil, err
		}
		if string(header[4:8]) != "FREE" {
			return nil, fmt.Errorf("Content.ggpk 的可用空間紀錄無效（位置 %d）", free)
		}
		if freeLength := int64(le.Uint32(header)); freeLength >= length+packFreeHeader {
			backup.FreeOffset, backup.FreeLength = free, freeLength
			backup.PatchOffset = free + freeLength - length
			backup.PatchedSize = size
			break
		}
		free = int64(le.Uint64(header[8:]))
	}
	return backup, nil
}

func (s *packStore) stage(index, overlay []byte, state *backupState, save func() error) (store, error) {
	records, err := s.patchRecords(index, overlay)
	if err != nil {
		return nil, err
	}
	blob, _ := records(0)
	backup, err := s.allocate(int64(len(blob)))
	if err != nil {
		return nil, err
	}
	blob, backup.PatchedRoot = records(backup.PatchOffset)
	state.Pack = backup
	if err := save(); err != nil {
		return nil, err
	}
	if _, err := s.file.WriteAt(blob, backup.PatchOffset); err != nil {
		return nil, err
	}
	return &packStore{file: s.file, root: backup.PatchedRoot}, s.file.Sync()
}

// patchRecords returns a function that lays out the new files, and the directories leading to them,
// for a given offset in the pack. It returns the records and the offset of the new root directory.
func (s *packStore) patchRecords(index, overlay []byte) (func(int64) ([]byte, int64), error) {
	root, err := s.find("")
	if err != nil {
		return nil, err
	}
	bundles, err := s.find("Bundles2")
	if err != nil {
		return nil, err
	}
	rootEntries, err := s.entries(root)
	if err != nil {
		return nil, err
	}
	bundleEntries, err := s.entries(bundles)
	if err != nil {
		return nil, err
	}
	existing := map[int64]digest{}
	for _, entry := range slices.Concat(rootEntries, bundleEntries) {
		record, err := s.record(entry.offset)
		if err != nil {
			return nil, err
		}
		existing[entry.offset] = record.digest
	}

	return func(base int64) ([]byte, int64) {
		digests := maps.Clone(existing)
		var blob []byte
		add := func(record []byte, sum digest) int64 {
			offset := base + int64(len(blob))
			blob = append(blob, record...)
			digests[offset] = sum
			return offset
		}
		newBundles := withEntry(bundleEntries, indexFileName, add(fileRecord(indexFileName, index)))
		if overlay != nil {
			_, fileName, _ := strings.Cut(overlayBundle+bundleSuffix, "/")
			files := withEntry(nil, fileName, add(fileRecord(fileName, overlay)))
			newBundles = withEntry(newBundles, overlayDirName, add(dirRecord(overlayDirName, files, digests)))
		}
		newRoot := withEntry(rootEntries, bundles.name, add(dirRecord(bundles.name, newBundles, digests)))
		rootOffset := add(dirRecord(root.name, newRoot, digests))
		return blob, rootOffset
	}, nil
}

// withEntry returns a copy of entries in which name refers to the record at offset.
func withEntry(entries []packEntry, name string, offset int64) []packEntry {
	hash := packNameHash(name)
	at, found := slices.BinarySearchFunc(entries, hash, func(e packEntry, h uint32) int { return cmp.Compare(e.hash, h) })
	entries = slices.Clone(entries)
	if !found {
		return slices.Insert(entries, at, packEntry{hash, offset})
	}
	entries[at].offset = offset
	return entries
}

func fileRecord(name string, data []byte) ([]byte, digest) {
	sum := sha256.Sum256(data)
	return encodeRecord("FILE", name, nil, sum, data), sum
}

func dirRecord(name string, entries []packEntry, digests map[int64]digest) ([]byte, digest) {
	var data, sums []byte
	for _, entry := range entries {
		data = le.AppendUint32(data, entry.hash)
		data = le.AppendUint64(data, uint64(entry.offset))
		sum := digests[entry.offset]
		sums = append(sums, sum[:]...)
	}
	sum := sha256.Sum256(sums)
	return encodeRecord("PDIR", name, le.AppendUint32(nil, uint32(len(entries))), sum, data), sum
}

func encodeRecord(tag, name string, count []byte, sum digest, data []byte) []byte {
	runes := append([]rune(name), 0)
	length := 12 + len(count) + len(sum) + len(runes)*4 + len(data)
	b := make([]byte, 0, length)
	b = le.AppendUint32(b, uint32(length))
	b = append(b, tag...)
	b = le.AppendUint32(b, uint32(len(runes)))
	b = append(b, count...)
	b = append(b, sum[:]...)
	for _, r := range runes {
		b = le.AppendUint32(b, uint32(r))
	}
	return append(b, data...)
}

// packNameHash is MurmurHash2 of the lower-case UTF-16 name.
func packNameHash(name string) uint32 {
	const multiplier = 0x5bd1e995
	var b []byte
	for _, unit := range utf16.Encode([]rune(strings.ToLower(name))) {
		b = le.AppendUint16(b, unit)
	}
	hash := uint32(len(b))
	for ; len(b) >= 4; b = b[4:] {
		word := le.Uint32(b) * multiplier
		hash = hash*multiplier ^ (word^word>>24)*multiplier
	}
	if len(b) > 0 { // UTF-16 leaves either nothing or two bytes
		hash = (hash ^ uint32(le.Uint16(b))) * multiplier
	}
	hash = (hash ^ hash>>13) * multiplier
	return hash ^ hash>>15
}

func (s *packStore) commit(state *backupState, ready func() error) error {
	if err := ready(); err != nil {
		return err
	}
	pack := state.Pack
	if err := s.expect(pack.OriginalRoot, pack.PatchedSize); err != nil {
		return err
	}
	if pack.FreeOffset != 0 {
		// Take the space first: a run that stops here leaves it unused rather than used twice.
		if err := s.setFreeLength(pack.FreeOffset, pack.PatchOffset-pack.FreeOffset); err != nil {
			return err
		}
	}
	return s.setRoot(pack.PatchedRoot)
}

func (s *packStore) revert(state *backupState, ready func() error) error {
	pack := state.Pack
	if pack == nil {
		return errors.New("備份紀錄缺少 Content.ggpk 的還原資訊，請用官方啟動器修復檔案。")
	}
	original, err := (&packStore{file: s.file, root: pack.OriginalRoot}).readIndex()
	if err != nil {
		return err
	}
	if sha256Hex(original) != state.OriginalIndexSHA256 {
		return errors.New("Content.ggpk 內的原版索引校驗不符，已停止還原。請用官方啟動器修復檔案。")
	}
	if err := ready(); err != nil {
		return err
	}
	if err := s.expect(pack.PatchedRoot, pack.PatchedSize); err != nil {
		return err
	}
	if err := s.setRoot(pack.OriginalRoot); err != nil {
		return err
	}
	return s.release(pack)
}

// cleanup releases the space of an interrupted run, unless the launcher has changed the pack since.
func (s *packStore) cleanup(state *backupState) error {
	pack := state.Pack
	if pack == nil || state.CommitState != statePending || s.root != pack.OriginalRoot {
		return nil
	}
	root, err := s.find("")
	if err != nil {
		return err
	}
	size, err := s.size()
	if err != nil {
		return err
	}
	if hex.EncodeToString(root.digest[:]) != pack.OriginalRootDigest || size < pack.OriginalSize || size > pack.PatchedSize {
		return nil
	}
	return s.release(pack)
}

// release gives back the space taken by allocate. Nothing may refer to it any more.
func (s *packStore) release(pack *packBackup) error {
	if pack.FreeOffset != 0 {
		return s.setFreeLength(pack.FreeOffset, pack.FreeLength)
	}
	if err := s.file.Truncate(pack.OriginalSize); err != nil {
		return err
	}
	return s.file.Sync()
}

// expect fails if the pack is not in the state this program left it in.
func (s *packStore) expect(root, size int64) error {
	currentRoot, err := s.readField(packRootField)
	if err != nil {
		return err
	}
	currentSize, err := s.size()
	if err != nil {
		return err
	}
	if currentRoot != root || currentSize != size {
		return errPackChanged
	}
	return nil
}

func (s *packStore) setRoot(root int64) error {
	// Even if this fails, the new root may have reached the file, so its space must count as used.
	s.root = root
	return s.writeField(packRootField, le.AppendUint64(nil, uint64(root)))
}

func (s *packStore) setFreeLength(offset, length int64) error {
	return s.writeField(offset, le.AppendUint32(nil, uint32(length)))
}
