package patcher

import (
	"bytes"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf16"
)

const sourceLanguage = "Traditional Chinese"

var (
	csdLanguage    = regexp.MustCompile(`^lang\s+"([^"]+)"$`)
	csdStatKeys    = regexp.MustCompile(`^\d+\s+\S`)
	csdVariantText = regexp.MustCompile(`"(?:[^"\\]|\\.)*"`)
	csdCount       = regexp.MustCompile(`^\d+$`)
)

// csdLine keeps the raw UTF-16LE bytes next to the decoded, trimmed text, so untouched content is
// always written back byte for byte.
type csdLine struct {
	text string
	raw  []byte
	eol  []byte // nil on the last line
}

type csdEdit struct {
	start, end int
	lines      []csdLine
}

type csdStats struct {
	withTraditional, changed, inserted, fallback int
}

func splitCsdLines(b []byte) []csdLine {
	var lines []csdLine
	units := make([]uint16, 0, 256)
	start := 0
	add := func(end, eolEnd int) {
		units = units[:0]
		for i := start; i < end; i += 2 {
			units = append(units, le.Uint16(b[i:]))
		}
		lines = append(lines, csdLine{
			text: strings.TrimSpace(string(utf16.Decode(units))),
			raw:  b[start:end:end],
			eol:  b[end:eolEnd:eolEnd],
		})
		start = eolEnd
	}
	for i := 0; i < len(b); i += 2 {
		if le.Uint16(b[i:]) != '\n' {
			continue
		}
		end := i
		if i-2 >= start && le.Uint16(b[i-2:]) == '\r' {
			end = i - 2
		}
		add(end, i+2)
	}
	add(len(b), len(b))
	lines[len(lines)-1].eol = nil
	return lines
}

func skipBlankLines(lines []csdLine, first, limit int) int {
	for first < limit && lines[first].text == "" {
		first++
	}
	return first
}

func csdLanguageName(line csdLine) string {
	if match := csdLanguage.FindStringSubmatch(line.text); match != nil {
		return match[1]
	}
	return ""
}

// readVariants returns the line range holding a variant count and that many variant lines.
func readVariants(lines []csdLine, first, limit int, path string) (start, end, count int, err error) {
	start = skipBlankLines(lines, first, limit)
	if start >= limit || !csdCount.MatchString(lines[start].text) {
		return 0, 0, 0, fmt.Errorf("%s: missing variant count at line %d", path, start+1)
	}
	if count, err = strconv.Atoi(lines[start].text); err != nil {
		return 0, 0, 0, fmt.Errorf("%s: %w", path, err)
	}
	end = start + 1
	for variant := range count {
		end = skipBlankLines(lines, end, limit)
		if end >= limit || !csdVariantText.MatchString(lines[end].text) || csdLanguageName(lines[end]) != "" {
			return 0, 0, 0, fmt.Errorf("%s: invalid variant %d of %d at line %d", path, variant+1, count, end+1)
		}
		end++
	}
	return start, end, count, nil
}

// injectTraditionalChinese copies every Traditional Chinese group of a .csd file into its target language group.
func injectTraditionalChinese(asset []byte, path, target string) ([]byte, csdStats, error) {
	var stats csdStats
	if len(asset)%2 != 0 || !bytes.HasPrefix(asset, []byte{0xff, 0xfe}) {
		return nil, stats, fmt.Errorf("%s: expected a UTF-16LE byte-order mark", path)
	}
	lines := splitCsdLines(asset[2:])

	var starts []int
	for i, line := range lines {
		if line.text == "description" {
			starts = append(starts, i)
		}
	}

	var edits []csdEdit

	type language struct {
		name string
		line int
	}
	for block, start := range starts {
		limit := len(lines)
		if block+1 < len(starts) {
			limit = starts[block+1]
		}
		var langs []language
		for i := start + 1; i < limit; i++ {
			if name := csdLanguageName(lines[i]); name != "" {
				langs = append(langs, language{name, i})
			}
		}
		// find returns the position of the only group with that name, or -1.
		find := func(name string) (int, error) {
			found := -1
			for i, lang := range langs {
				if lang.name != name {
					continue
				}
				if found >= 0 {
					return -1, fmt.Errorf("%s: repeated %s group at line %d", path, name, start+1)
				}
				found = i
			}
			return found, nil
		}
		groupEnd := func(i int) int {
			if i+1 < len(langs) {
				return langs[i+1].line
			}
			return limit
		}

		source, err := find(sourceLanguage)
		if err != nil {
			return nil, stats, err
		}
		if source < 0 {
			stats.fallback++
			continue
		}
		keys := skipBlankLines(lines, start+1, langs[0].line)
		if keys >= langs[0].line || !csdStatKeys.MatchString(lines[keys].text) {
			return nil, stats, fmt.Errorf("%s: invalid stat list at line %d", path, keys+1)
		}
		sourceLine := langs[source].line
		sourceStart, sourceEnd, count, err := readVariants(lines, sourceLine+1, groupEnd(source), path)
		if err != nil {
			return nil, stats, err
		}
		if count == 0 {
			stats.fallback++
			continue
		}
		stats.withTraditional++
		translated := lines[sourceStart:sourceEnd]

		slot, err := find(target)
		if err != nil {
			return nil, stats, err
		}
		if slot < 0 {
			marker := bytes.Replace(lines[sourceLine].raw, utf16LE(sourceLanguage), utf16LE(target), 1)
			group := append([]csdLine{{raw: marker}}, translated...)
			edits = append(edits, csdEdit{sourceEnd, sourceEnd, group})
			stats.inserted++
			continue
		}
		destStart, destEnd, _, err := readVariants(lines, langs[slot].line+1, groupEnd(slot), path)
		if err != nil {
			return nil, stats, err
		}
		same := slices.EqualFunc(lines[destStart:destEnd], translated, func(a, b csdLine) bool {
			return bytes.Equal(a.raw, b.raw)
		})
		if !same {
			edits = append(edits, csdEdit{destStart, destEnd, translated})
		}
	}

	stats.changed = len(edits)
	if len(edits) == 0 {
		return asset, stats, nil
	}
	return applyCsdEdits(asset, lines, edits), stats, nil
}

// applyCsdEdits copies raw text from each edit but keeps the destination's line endings.
func applyCsdEdits(asset []byte, lines []csdLine, edits []csdEdit) []byte {
	out := append(make([]byte, 0, len(asset)+len(asset)/8), asset[:2]...)
	writeOriginal := func(from, to int) {
		for _, line := range lines[from:to] {
			out = append(out, line.raw...)
			out = append(out, line.eol...)
		}
	}
	position := 0
	for _, e := range edits {
		writeOriginal(position, e.start)
		// An edit always follows its "lang" line, so e.start-1 exists.
		ending := lines[e.start-1].eol
		if e.start < len(lines) && lines[e.start].eol != nil {
			ending = lines[e.start].eol
		}
		if e.start == len(lines) {
			if ending == nil {
				ending = lines[0].eol
			}
			out = append(out, ending...)
		}
		for i, line := range e.lines {
			out = append(out, line.raw...)
			if i == len(e.lines)-1 && e.end == len(lines) {
				break
			}
			if old := e.start + i; old < e.end && lines[old].eol != nil {
				out = append(out, lines[old].eol...)
			} else {
				out = append(out, ending...)
			}
		}
		position = e.end
	}
	writeOriginal(position, len(lines))
	return out
}

func utf16LE(s string) []byte {
	var out []byte
	for _, unit := range utf16.Encode([]rune(s)) {
		out = le.AppendUint16(out, unit)
	}
	return out
}
