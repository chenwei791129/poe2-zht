package patcher

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

var (
	iniSection  = regexp.MustCompile(`^\[([^\]]+)\]$`)
	iniLanguage = regexp.MustCompile(`(?i)^\s*language\s*=\s*([^\s;#]*)`)
)

// languageSnapshot records the language setting before the first patch. Its JSON form is part
// of state.json.
type languageSnapshot struct {
	Existed                bool    `json:"existed"`
	HadLanguageKey         bool    `json:"hadLanguageKey"`
	Section                *string `json:"section"`
	PreviousValue          *string `json:"previousValue"`
	CreatedLanguageSection bool    `json:"createdLanguageSection"`
}

// iniFile keeps the BOM and line-ending style of the original file.
type iniFile struct {
	bom   string
	eol   string
	lines []string
}

type languageEntry struct {
	sectionLine int // first [LANGUAGE] header, or -1
	line        int // language= line, or -1
	section     *string
	value       string
}

func parseIni(raw string) iniFile {
	body, hasBOM := strings.CutPrefix(raw, "\ufeff")
	ini := iniFile{eol: "\n"}
	if hasBOM {
		ini.bom = "\ufeff"
	}
	if strings.Contains(body, "\r\n") {
		ini.eol = "\r\n"
	}
	if body != "" {
		body = strings.TrimSuffix(strings.ReplaceAll(body, "\r\n", "\n"), "\n")
		ini.lines = strings.Split(body, "\n")
	}
	return ini
}

func (ini iniFile) String() string {
	return ini.bom + strings.Join(ini.lines, ini.eol) + ini.eol
}

func (ini iniFile) findLanguage() languageEntry {
	found := languageEntry{sectionLine: -1, line: -1}
	var section *string
	for i, line := range ini.lines {
		if match := iniSection.FindStringSubmatch(strings.TrimSpace(line)); match != nil {
			section = &match[1]
			if found.sectionLine < 0 && strings.EqualFold(match[1], "LANGUAGE") {
				found.sectionLine = i
			}
			continue
		}
		match := iniLanguage.FindStringSubmatch(line)
		// Prefer [LANGUAGE] if several keys exist; otherwise keep the first one.
		if match != nil && (found.line < 0 || section != nil && strings.EqualFold(*section, "LANGUAGE")) {
			found.line, found.section, found.value = i, section, match[1]
		}
	}
	return found
}

func (ini *iniFile) setLanguage(found languageEntry, value, fallbackSection string) (createdSection bool) {
	line := "language=" + value
	switch {
	case found.line >= 0:
		ini.lines[found.line] = line
	case found.sectionLine >= 0:
		ini.lines = slices.Insert(ini.lines, found.sectionLine+1, line)
	default:
		ini.lines = append(ini.lines, "["+fallbackSection+"]", line)
		return true
	}
	return false
}

// readConfigLanguage returns the configured language, or "" if none is set.
func readConfigLanguage(path string) (string, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return parseIni(string(raw)).findLanguage().value, nil
}

func planLanguageChange(path, language string) (languageSnapshot, []byte, error) {
	raw, err := os.ReadFile(path)
	existed := err == nil
	if errors.Is(err, fs.ErrNotExist) {
		raw = []byte("\ufeff")
	} else if err != nil {
		return languageSnapshot{}, nil, err
	}
	ini := parseIni(string(raw))
	found := ini.findLanguage()
	snapshot := languageSnapshot{Existed: existed, HadLanguageKey: found.line >= 0, Section: found.section}
	if found.value != "" {
		snapshot.PreviousValue = &found.value
	}
	snapshot.CreatedLanguageSection = ini.setLanguage(found, language, "LANGUAGE")
	return snapshot, []byte(ini.String()), nil
}

func restoreLanguage(path string, snapshot languageSnapshot) (bool, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	ini := parseIni(string(raw))
	found := ini.findLanguage()
	if found.value != TargetLanguage {
		return false, nil // the player has chosen another language since
	}

	if snapshot.HadLanguageKey && snapshot.PreviousValue != nil {
		section := "LANGUAGE"
		if snapshot.Section != nil {
			section = *snapshot.Section
		}
		ini.setLanguage(found, *snapshot.PreviousValue, section)
		return true, writeFileAtomic(path, []byte(ini.String()))
	}

	// There was no language to begin with: remove our line, and our section if it is now empty.
	ini.lines = slices.Delete(ini.lines, found.line, found.line+1)
	if snapshot.CreatedLanguageSection && found.sectionLine >= 0 {
		next := found.sectionLine + 1
		for next < len(ini.lines) && strings.TrimSpace(ini.lines[next]) == "" {
			next++
		}
		if next >= len(ini.lines) || iniSection.MatchString(strings.TrimSpace(ini.lines[next])) {
			ini.lines = slices.Delete(ini.lines, found.sectionLine, found.sectionLine+1)
		}
	}
	return true, writeFileAtomic(path, []byte(ini.String()))
}

// writeFileAtomic writes to a synced temp file next to path, then renames it into place. The temp name
// is fixed, as callers hold the game lock, so the next run replaces what an interrupted one left behind.
// It creates the parent directory: Preferences does not exist before the game first runs.
func writeFileAtomic(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	temp := path + ".tmp"
	file, err := os.OpenFile(temp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	_, err = file.Write(data)
	if err == nil {
		err = file.Sync()
	}
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(temp, path)
	}
	if err != nil {
		os.Remove(temp)
	}
	return err
}
