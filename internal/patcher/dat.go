package patcher

import (
	"bytes"
	"errors"
	"fmt"
	"regexp"
	"strings"
)

var datSeparator = bytes.Repeat([]byte{0xbb}, 8)

// stableStringIDTables have a language-independent string ID in their first column.
var stableStringIDTables = map[string]bool{
	"baseitemtypes.datcl64":           true,
	"passiveskills.datcl64":           true,
	"mods.datcl64":                    true,
	"itemclasses.datcl64":             true,
	"clientstrings.datcl64":           true,
	"clientstrings2.datcl64":          true,
	"activeskills.datcl64":            true,
	"ascendancy.datcl64":              true,
	"quest.datcl64":                   true,
	"questtrackergroup.datcl64":       true,
	"mappins.datcl64":                 true,
	"completionnotifications.datcl64": true,
	"worldareas.datcl64":              true,
	"endgamemapobjectives.datcl64":    true,
}

// fixedRowKeySizes gives the length of the leading row bytes that must match across languages.
var fixedRowKeySizes = map[string]int{
	"queststates.datcl64": 20, // Quest reference and state order.
	"endgamemaps.datcl64": 16, // Unique WorldAreas reference.
}

var stringIDPattern = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_./:-]+$`)

type datLayout struct {
	rows, separator, rowBytes int
}

func parseDatLayout(asset []byte) (datLayout, error) {
	if len(asset) < 12 {
		return datLayout{}, fmt.Errorf("DATCL64 asset too short (%d bytes)", len(asset))
	}
	layout := datLayout{rows: int(le.Uint32(asset))}
	found := bytes.Index(asset[4:], datSeparator)
	if found < 0 || layout.rows > 0 && found%layout.rows != 0 {
		return datLayout{}, errors.New("Invalid DATCL64 row layout")
	}
	layout.separator = found + 4
	if layout.rows > 0 {
		layout.rowBytes = found / layout.rows
	}
	return layout, nil
}

// readDatString reads the string referenced by a row's first column, or "" if it is not a valid string.
func readDatString(asset []byte, row int, layout datLayout) string {
	if layout.rowBytes < 8 {
		return ""
	}
	value := le.Uint64(asset[4+row*layout.rowBytes:])
	if value > uint64(len(asset)) {
		return ""
	}
	var text strings.Builder
	offset := layout.separator + int(value)
	for letters := 0; offset+4 <= len(asset) && letters <= 240; letters++ {
		code := le.Uint32(asset[offset:])
		if code == 0 {
			return text.String()
		}
		if code < 0x20 || code > 0x10ffff || code >= 0xd800 && code <= 0xdfff {
			return ""
		}
		text.WriteRune(rune(code))
		offset += 4
	}
	return ""
}

func verifyQuestStateFlags(original, localized []byte, layout datLayout) error {
	if layout.rows > 0 && layout.rowBytes < 52 {
		return errors.New("Invalid quest state flag columns")
	}
	flags := func(asset []byte, field int) ([]byte, error) {
		count, offset := le.Uint64(asset[field:]), le.Uint64(asset[field+8:])
		if count == 0 {
			return nil, nil
		}
		data := asset[layout.separator:]
		if offset < 8 || offset > uint64(len(data)) || count > (uint64(len(data))-offset)/16 {
			return nil, errors.New("Quest flag list outside its data table")
		}
		return data[offset : offset+count*16], nil
	}
	for row := range layout.rows {
		for _, column := range []int{20, 36} {
			field := 4 + row*layout.rowBytes + column
			before, err := flags(original, field)
			if err != nil {
				return err
			}
			after, err := flags(localized, field)
			if err != nil {
				return err
			}
			if !bytes.Equal(before, after) {
				return fmt.Errorf("Quest state flags differ in row %d", row)
			}
		}
	}
	return nil
}

// isCompatibleTable reports whether localized can stand in for original without breaking row references.
func isCompatibleTable(tableName string, original, localized []byte) (bool, error) {
	name := strings.ToLower(tableName)
	before, err := parseDatLayout(original)
	if err != nil {
		return false, err
	}
	after, err := parseDatLayout(localized)
	if err != nil {
		return false, err
	}
	if before.rows != after.rows || before.rowBytes != after.rowBytes {
		return false, nil
	}

	if keySize, ok := fixedRowKeySizes[name]; ok {
		if before.rows > 0 && keySize > before.rowBytes {
			return false, nil
		}
		for row := range before.rows {
			start := 4 + row*before.rowBytes
			if !bytes.Equal(original[start:start+keySize], localized[start:start+keySize]) {
				return false, nil
			}
		}
	} else if stableStringIDTables[name] {
		hasSharedKey := false
		for row := range before.rows {
			key := readDatString(original, row, before)
			if !stringIDPattern.MatchString(key) {
				continue
			}
			if key != readDatString(localized, row, after) {
				return false, nil
			}
			hasSharedKey = true
		}
		if before.rows > 0 && !hasSharedKey {
			return false, nil
		}
	}

	if name == "queststates.datcl64" {
		if err := verifyQuestStateFlags(original, localized, before); err != nil {
			return false, err
		}
	}
	return true, nil
}
