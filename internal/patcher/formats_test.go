package patcher

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func testFormat(chunkSize int) bundleFormat {
	return bundleFormat{chunkSize: chunkSize, compressor: 12, unk10: 1, codec: 12}
}

func mustEncode(t *testing.T, payload []byte, chunkSize int) []byte {
	t.Helper()
	encoded, err := encodeRawBundle(payload, testFormat(chunkSize))
	if err != nil {
		t.Fatal(err)
	}
	return encoded
}

func mustDecode(t *testing.T, b []byte) []byte {
	t.Helper()
	data, _, err := decodeBundle(b)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func wantError(t *testing.T, err error, text string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), text) {
		t.Fatalf("got error %v, want one containing %q", err, text)
	}
}

func TestBundleRoundTrip(t *testing.T) {
	payload := make([]byte, 600000)
	for i := range payload {
		payload[i] = byte(i*31 + 17)
	}
	encoded := mustEncode(t, payload, 262144)
	header, err := parseBundleHeader(encoded)
	if err != nil {
		t.Fatal(err)
	}
	if header.chunkCount != 3 || header.uncompressedSize != len(payload) {
		t.Fatalf("unexpected header %+v", header)
	}
	decoded, format, err := decodeBundle(encoded)
	if err != nil {
		t.Fatal(err)
	}
	if format != testFormat(262144) || !bytes.Equal(decoded, payload) {
		t.Fatalf("round trip changed the payload or format %+v", format)
	}
}

func TestBundleRejectsBadLength(t *testing.T) {
	_, err := parseBundleHeader(make([]byte, 10))
	wantError(t, err, "too short")
	valid := mustEncode(t, []byte("hello world"), 64)
	_, err = parseBundleHeader(valid[:len(valid)-1])
	wantError(t, err, "length mismatch")
}

func TestPathBlockPrefixes(t *testing.T) {
	entry := func(prefix uint32, text string) []byte {
		return append(le.AppendUint32(nil, prefix), text+"\x00"...)
	}
	toggle := le.AppendUint32(nil, 0)
	block := bytes.Join([][]byte{toggle, entry(1, "data/"), entry(1, "sub/"), toggle, entry(2, "a.csd"), entry(9, "b.csd")}, nil)
	paths, err := parsePathBlock(block)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(paths, " "); got != "data/sub/a.csd b.csd" {
		t.Fatalf("got %q", got)
	}
}

func makeTable(keys ...string) []byte {
	table := le.AppendUint32(nil, uint32(len(keys)))
	data := bytes.Clone(datSeparator)
	for _, key := range keys {
		table = le.AppendUint64(table, uint64(len(data)))
		for _, r := range key + "\x00" {
			data = le.AppendUint32(data, uint32(r))
		}
	}
	return append(table, data...)
}

// makeQuestStates builds one 52-byte row with a single 16-byte flag in its first list.
func makeQuestStates(key, flag byte, flagCount uint64) []byte {
	row := make([]byte, 52)
	row[0] = key
	le.PutUint64(row[20:], flagCount)
	le.PutUint64(row[28:], 8)
	table := append(le.AppendUint32(nil, 1), row...)
	table = append(table, datSeparator...)
	return append(table, bytes.Repeat([]byte{flag}, 16)...)
}

func TestIsCompatibleTable(t *testing.T) {
	quest := makeQuestStates(1, 2, 1)
	for _, tc := range []struct {
		label, table        string
		original, localized []byte
		want                bool
		wantErr             string
	}{
		{"same keys", "clientstrings.datcl64", makeTable("KeyA", "KeyB"), makeTable("KeyA", "KeyB"), true, ""},
		{"different key", "clientstrings.datcl64", makeTable("KeyA", "KeyB"), makeTable("KeyA", "Other"), false, ""},
		{"different row count", "other.datcl64", makeTable("KeyA"), makeTable("KeyA", "KeyB"), false, ""},
		{"unlisted table ignores keys", "other.datcl64", makeTable("KeyA"), makeTable("KeyB"), true, ""},
		{"no usable keys", "mods.datcl64", makeTable("鍵"), makeTable("鍵"), false, ""},
		{"quest states match", "queststates.datcl64", quest, quest, true, ""},
		{"quest key differs", "queststates.datcl64", quest, makeQuestStates(9, 2, 1), false, ""},
		{"quest flags differ", "queststates.datcl64", quest, makeQuestStates(1, 3, 1), false, "flags differ"},
		{"quest flags out of range", "queststates.datcl64", quest, makeQuestStates(1, 2, 1<<60), false, "outside its data table"},
		{"truncated", "other.datcl64", []byte{1}, []byte{1}, false, "too short"},
	} {
		t.Run(tc.label, func(t *testing.T) {
			got, err := isCompatibleTable(tc.table, tc.original, tc.localized)
			if tc.wantErr != "" {
				wantError(t, err, tc.wantErr)
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("got %v, %v; want %v", got, err, tc.want)
			}
		})
	}
}

func csdFile(eol string, lines ...string) []byte {
	return utf16LE("\ufeff" + strings.Join(lines, eol))
}

func TestInjectTraditionalChinese(t *testing.T) {
	const zh = "\tlang \"Traditional Chinese\""
	const ja = "\tlang \"Japanese\""
	head := []string{"description", "\t1 some_stat", "\t1", "\t\t# \"English\""}
	file := func(eol string, rest ...string) []byte {
		return csdFile(eol, slices.Concat(head, rest)...)
	}
	for _, tc := range []struct {
		label     string
		in, want  []byte
		wantStats csdStats
	}{
		{
			"replaces and keeps CRLF",
			file("\r\n", ja, "\t1", "\t\t# \"日本語\"", zh, "\t1", "\t\t# \"繁中\"", ""),
			file("\r\n", ja, "\t1", "\t\t# \"繁中\"", zh, "\t1", "\t\t# \"繁中\"", ""),
			csdStats{withTraditional: 1, changed: 1},
		},
		{
			"replaces with more variants",
			file("\n", zh, "\t2", "\t\t1 \"一\"", "\t\t# \"二\"", ja, "\t1", "\t\t# \"日本語\""),
			file("\n", zh, "\t2", "\t\t1 \"一\"", "\t\t# \"二\"", ja, "\t2", "\t\t1 \"一\"", "\t\t# \"二\""),
			csdStats{withTraditional: 1, changed: 1},
		},
		{
			"inserts a missing group",
			file("\n", zh, "\t1", "\t\t# \"繁中\"", ""),
			file("\n", zh, "\t1", "\t\t# \"繁中\"", ja, "\t1", "\t\t# \"繁中\"", ""),
			csdStats{withTraditional: 1, changed: 1, inserted: 1},
		},
		{
			"inserts at the end of a file without a final newline",
			file("\r\n", zh, "\t1", "\t\t# \"繁中\""),
			file("\r\n", zh, "\t1", "\t\t# \"繁中\"", ja, "\t1", "\t\t# \"繁中\""),
			csdStats{withTraditional: 1, changed: 1, inserted: 1},
		},
		{
			"leaves text without a translation alone",
			file("\n", ja, "\t1", "\t\t# \"日本語\"", ""),
			file("\n", ja, "\t1", "\t\t# \"日本語\"", ""),
			csdStats{fallback: 1},
		},
	} {
		t.Run(tc.label, func(t *testing.T) {
			got, stats, err := injectTraditionalChinese(tc.in, "test.csd", targetLocale)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got, tc.want) || stats != tc.wantStats {
				t.Fatalf("stats %+v\ngot  %q\nwant %q", stats, got, tc.want)
			}
			again, stats, err := injectTraditionalChinese(got, "test.csd", targetLocale)
			if err != nil || stats.changed != 0 || !bytes.Equal(again, got) {
				t.Fatalf("second run is not a no-op: %+v, %v", stats, err)
			}
		})
	}
}

func TestInjectPreservesInvalidUTF16(t *testing.T) {
	in := append(csdFile("\n", "description", "\t1 s", "\t1", "\t\t# \"E\"", "\tlang \"Traditional Chinese\"", "\t1", "\t\t# \"繁\"", ""), 0x00, 0xd8)
	out, stats, err := injectTraditionalChinese(in, "test.csd", targetLocale)
	if err != nil || stats.inserted != 1 || !bytes.HasSuffix(out, []byte{'\n', 0, 0x00, 0xd8}) {
		t.Fatalf("lone surrogate was altered: %+v, %v", stats, err)
	}
}

func TestInjectRejectsMalformedFiles(t *testing.T) {
	_, _, err := injectTraditionalChinese([]byte("description\n"), "bad.csd", targetLocale)
	wantError(t, err, "UTF-16LE")
	missing := csdFile("\n", "description", "\t1 s", "\tlang \"Traditional Chinese\"", "\t2", "\t\t# \"一\"")
	_, _, err = injectTraditionalChinese(missing, "bad.csd", targetLocale)
	wantError(t, err, "invalid variant 2 of 2")
}

func TestLanguageRoundTrip(t *testing.T) {
	for _, tc := range []struct{ label, original, patched string }{
		{"new section", "\ufeff[DISPLAY]\r\nfullscreen=true\r\n", "\ufeff[DISPLAY]\r\nfullscreen=true\r\n[LANGUAGE]\r\nlanguage=ja-JP\r\n"},
		{"existing value", "[LANGUAGE]\nlanguage=en\nchat_language=en\n", "[LANGUAGE]\nlanguage=ja-JP\nchat_language=en\n"},
		{"blank file", "\ufeff\n", "\ufeff\n[LANGUAGE]\nlanguage=ja-JP\n"},
		{"section without key", "[LANGUAGE]\nchat_language=en\n[X]\n", "[LANGUAGE]\nlanguage=ja-JP\nchat_language=en\n[X]\n"},
	} {
		t.Run(tc.label, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.ini")
			writeFile(t, path, []byte(tc.original))
			snapshot, patched, err := planLanguageChange(path, TargetLanguage)
			if err != nil || string(patched) != tc.patched {
				t.Fatalf("got %q, %v", patched, err)
			}
			writeFile(t, path, patched)
			if language, err := readConfigLanguage(path); err != nil || language != TargetLanguage {
				t.Fatalf("language %q, %v", language, err)
			}
			if restored, err := restoreLanguage(path, snapshot); err != nil || !restored {
				t.Fatalf("restored %v, %v", restored, err)
			}
			if got := readFile(t, path); string(got) != tc.original {
				t.Fatalf("restored %q", got)
			}
		})
	}
}

func writeFile(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func readFile(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}
