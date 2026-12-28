package patcher

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

const (
	configWithoutLanguage = "\ufeff[DISPLAY]\r\nfullscreen=true\r\n"
	configWithEnglish     = "\ufeff[LANGUAGE]\r\nlanguage=en\r\n"
)

var testOptions = Options{skipRuntimeChecks: true}

func withHooks(hooks testHooks) Options { return Options{skipRuntimeChecks: true, hooks: hooks} }

// newGame builds a synthetic Steam install whose assets all live in one bundle.
func newGame(t *testing.T, config, japaneseCSD string) gamePaths {
	t.Helper()
	root := filepath.Join(t.TempDir(), "steamapps", "common", "Path of Exile 2")
	for _, dir := range []string{"Bundles2", "Preferences"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	csd := csdFile("\r\n", "description", "\t1 increased_life", "\t1", "\t\t# \"+{0} to maximum Life\"",
		"\tlang \"Japanese\"", "\t1", "\t\t# \""+japaneseCSD+"\"",
		"\tlang \"Traditional Chinese\"", "\t1", "\t\t# \"最大生命 +{0}\"", "")

	var index bundleIndex
	var base, pathBlock []byte
	for _, asset := range []struct {
		path string
		data []byte
	}{
		{"data/balance/japanese/clientstrings.datcl64", makeTable("MenuPlay", "ItemTooltip")},
		{"data/balance/traditional chinese/clientstrings.datcl64", append(makeTable("MenuPlay", "ItemTooltip"), "ZH"...)},
		{"data/balance/japanese/mods.datcl64", makeTable("ModA")},
		{"data/balance/traditional chinese/mods.datcl64", makeTable("ModB")},
		{uiSettingsTarget, []byte("JA-UI")},
		{uiSettingsSource, []byte("ZH-UI")},
		{"art/textures/japanese/banner.dds", []byte("JA-DDS")},
		{"art/textures/japanese/banner.dds.header", []byte("JA-HDR")},
		{"art/textures/traditional chinese/banner.dds", []byte("ZH-DDS")},
		{"art/textures/traditional chinese/banner.dds.header", []byte("ZH-HDR")},
		{"art/textures/japanese/lonely.dds", []byte("JA-ONLY")},
		{"data/statdescriptions/stat_descriptions.csd", csd},
	} {
		index.files = le.AppendUint64(index.files, murmurPath(asset.path))
		index.files = le.AppendUint32(index.files, 0)
		index.files = le.AppendUint32(index.files, uint32(len(base)))
		index.files = le.AppendUint32(index.files, uint32(len(asset.data)))
		base = append(base, asset.data...)
		pathBlock = append(le.AppendUint32(pathBlock, 1), asset.path+"\x00"...)
	}
	index.bundles = []bundleRecord{{"Base", len(base)}}
	index.directories = make([]byte, recordSize)
	le.PutUint32(index.directories[12:], uint32(len(pathBlock)))
	index.pathsBundleRaw = mustEncode(t, pathBlock, 1024)

	writeFile(t, filepath.Join(root, "Bundles2", "Base.bundle.bin"), mustEncode(t, base, 1024))
	writeFile(t, filepath.Join(root, "Bundles2", indexFileName), mustEncode(t, index.serialize(), 1024))
	writeFile(t, filepath.Join(root, "Preferences", "poe2_production_Config.ini"), []byte(config))
	p, err := resolvePaths(root)
	if err != nil {
		t.Fatal(err)
	}
	setSteamFlags(t, p, "4")
	return p
}

func setSteamFlags(t *testing.T, p gamePaths, flags string) {
	t.Helper()
	writeFile(t, filepath.Join(p.gameDir, "..", "..", "appmanifest_2694490.acf"),
		[]byte("\"AppState\"\n{\n\t\"StateFlags\"\t\t\""+flags+"\"\n\t\"buildid\"\t\t\"27347227\"\n}\n"))
}

func mustApply(t *testing.T, p gamePaths) {
	t.Helper()
	if err := Apply(p.gameDir, testOptions); err != nil {
		t.Fatal(err)
	}
}

func mustRestore(t *testing.T, p gamePaths) {
	t.Helper()
	if err := Restore(p.gameDir, testOptions); err != nil {
		t.Fatal(err)
	}
}

func wantState(t *testing.T, p gamePaths, want State) {
	t.Helper()
	status, err := inspect(p, false)
	if err != nil {
		t.Fatal(err)
	}
	if status.State != want {
		t.Fatalf("state %s, want %s", status.State, want)
	}
}

func wantFile(t *testing.T, path string, want []byte) {
	t.Helper()
	if !bytes.Equal(readFile(t, path), want) {
		t.Fatalf("%s has unexpected content", filepath.Base(path))
	}
}

func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

// reencode returns the same index content as different bytes, like a Steam update would.
func reencode(t *testing.T, index []byte) []byte {
	t.Helper()
	return mustEncode(t, mustDecode(t, index), 512)
}

// assetAt reads an asset through the index on disk, the way the game does.
func assetAt(t *testing.T, p gamePaths, path string) []byte {
	t.Helper()
	index, err := parseIndexFile(readFile(t, p.index))
	if err != nil {
		t.Fatal(err)
	}
	locations, err := index.locate([]string{path})
	if err != nil {
		t.Fatal(err)
	}
	data, err := newAssetReader(p.bundles, index)(locations[path])
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestApplyAndRestore(t *testing.T) {
	p := newGame(t, configWithoutLanguage, "最大ライフ +{0}")
	basePath := filepath.Join(p.bundles, "Base.bundle.bin")
	index, base := readFile(t, p.index), readFile(t, basePath)

	status, err := inspect(p, true)
	if err != nil {
		t.Fatal(err)
	}
	plan := status.Plan
	if status.State != Unpatched || plan.Tables != 1 || plan.Images != 2 || plan.UISettings != 1 ||
		plan.DescriptionChanges != 1 || plan.Unmatched != 1 || len(plan.Skipped) != 1 {
		t.Fatalf("unexpected status %+v plan %+v", status, plan)
	}
	wantFile(t, p.index, index)

	mustApply(t, p)
	wantState(t, p, Patched)
	wantFile(t, basePath, base)
	for path, want := range map[string]string{
		"data/balance/japanese/clientstrings.datcl64": string(makeTable("MenuPlay", "ItemTooltip")) + "ZH",
		"data/balance/japanese/mods.datcl64":          string(makeTable("ModA")), // incompatible, so left alone
		uiSettingsTarget:                              "ZH-UI",
		"art/textures/japanese/banner.dds":            "ZH-DDS",
		"art/textures/japanese/banner.dds.header":     "ZH-HDR",
		"art/textures/japanese/lonely.dds":            "JA-ONLY",
	} {
		if got := string(assetAt(t, p, path)); got != want {
			t.Errorf("%s is %q, want %q", path, got, want)
		}
	}
	csd := assetAt(t, p, "data/statdescriptions/stat_descriptions.csd")
	if !bytes.Contains(csd, utf16LE("\tlang \"Japanese\"\r\n\t1\r\n\t\t# \"最大生命 +{0}\"")) {
		t.Error("the Japanese stat description was not replaced")
	}
	if !strings.Contains(string(readFile(t, p.config)), "language=ja-JP") {
		t.Error("the game language was not switched")
	}

	patched := readFile(t, p.index)
	mustApply(t, p)
	wantFile(t, p.index, patched)

	mustRestore(t, p)
	wantFile(t, p.index, index)
	wantFile(t, p.config, []byte(configWithoutLanguage))
	for _, path := range []string{p.overlayDir, p.backupDir, p.lock} {
		if exists(path) {
			t.Errorf("%s was left behind", path)
		}
	}
}

func TestReapplyAfterSteamUpdateKeepsOriginalLanguage(t *testing.T) {
	for _, config := range []string{configWithoutLanguage, configWithEnglish} {
		p := newGame(t, config, "最大ライフ +{0}")
		updated := reencode(t, readFile(t, p.index))
		mustApply(t, p)
		writeFile(t, p.index, updated)
		wantState(t, p, SteamUpdated)
		mustApply(t, p)
		wantState(t, p, Patched)
		mustRestore(t, p)
		wantFile(t, p.index, updated)
		wantFile(t, p.config, []byte(config))
	}
}

func TestInterruptedApply(t *testing.T) {
	fail := func() error { return errors.New("simulated failure") }
	for label, hooks := range map[string]testHooks{
		"after index swap":      {afterIndexCommit: fail},
		"before state finalize": {beforeStateFinalize: fail},
	} {
		t.Run(label, func(t *testing.T) {
			p := newGame(t, configWithEnglish, "最大ライフ +{0}")
			index := readFile(t, p.index)

			wantError(t, Apply(p.gameDir, withHooks(hooks)), "simulated failure")
			mustRestore(t, p)
			wantFile(t, p.index, index)
			wantFile(t, p.config, []byte(configWithEnglish))

			// Applying again must finish an interrupted run instead.
			wantError(t, Apply(p.gameDir, withHooks(hooks)), "simulated failure")
			mustApply(t, p)
			state, err := readState(p.state)
			if err != nil || state.CommitState != "committed" {
				t.Fatalf("state %+v, %v", state, err)
			}
			if language, _ := readConfigLanguage(p.config); language != TargetLanguage {
				t.Fatalf("language %q", language)
			}
		})
	}
}

func TestIndexChangedDuringRun(t *testing.T) {
	p := newGame(t, configWithEnglish, "最大ライフ +{0}")
	original := readFile(t, p.index)
	updated := reencode(t, original)
	update := func() error { writeFile(t, p.index, updated); return nil }

	wantError(t, Apply(p.gameDir, withHooks(testHooks{beforeIndexCommit: update})), "變動")
	wantFile(t, p.index, updated)

	writeFile(t, p.index, original)
	mustApply(t, p)
	wantError(t, Restore(p.gameDir, withHooks(testHooks{beforeRestoreCommit: update})), "變動")
	wantFile(t, p.index, updated)
}

func TestFailedReapplyKeepsPreviousState(t *testing.T) {
	p := newGame(t, configWithEnglish, "最大ライフ +{0}")
	updated := reencode(t, readFile(t, p.index))
	mustApply(t, p)
	before := readFile(t, p.state)
	writeFile(t, p.index, updated)
	fail := func() error { return errors.New("simulated failure") }
	wantError(t, Apply(p.gameDir, withHooks(testHooks{beforeIndexCommit: fail})), "simulated failure")
	wantFile(t, p.state, before)
	wantFile(t, p.index, updated)
}

func TestRefusesWhileSteamUpdates(t *testing.T) {
	p := newGame(t, configWithEnglish, "最大ライフ +{0}")
	setSteamFlags(t, p, "1026")
	wantError(t, Apply(p.gameDir, testOptions), "StateFlags=1026")
	setSteamFlags(t, p, "4")
	mustApply(t, p)
	setSteamFlags(t, p, "1026")
	wantError(t, Restore(p.gameDir, testOptions), "StateFlags=1026")
}

func TestRestoreWithForeignIndex(t *testing.T) {
	for _, tc := range []struct {
		label   string
		index   func(original, patched []byte) []byte
		state   State
		wantErr string
	}{
		{"newer Steam index", func(original, _ []byte) []byte { return reencode(t, original) }, SteamUpdated, ""},
		{"re-encoded patched index", func(_, patched []byte) []byte { return reencode(t, patched) }, UnknownPatched, "仍引用補丁疊加封包"},
		{"corrupt index", func(_, _ []byte) []byte { return []byte("CORRUPT") }, CorruptIndex, "無法解析"},
	} {
		t.Run(tc.label, func(t *testing.T) {
			p := newGame(t, configWithEnglish, "最大ライフ +{0}")
			original := readFile(t, p.index)
			mustApply(t, p)
			writeFile(t, p.staged, []byte("left by an interrupted run"))
			foreign := tc.index(original, readFile(t, p.index))
			writeFile(t, p.index, foreign)
			wantState(t, p, tc.state)

			err := Restore(p.gameDir, testOptions)
			wantFile(t, p.index, foreign)
			if exists(p.staged) {
				t.Error("the interrupted run's staged index was left behind")
			}
			if tc.wantErr == "" {
				if err != nil || exists(p.overlayDir) {
					t.Fatalf("err %v, overlay exists %v", err, exists(p.overlayDir))
				}
				wantFile(t, p.config, []byte(configWithEnglish))
				return
			}
			wantError(t, err, tc.wantErr)
			if !exists(p.overlay) || !exists(p.state) {
				t.Fatal("overlay and backup must be kept")
			}
		})
	}
}

func TestMissingOverlay(t *testing.T) {
	p := newGame(t, configWithEnglish, "最大ライフ +{0}")
	index := readFile(t, p.index)
	mustApply(t, p)
	if err := os.Remove(p.overlay); err != nil {
		t.Fatal(err)
	}
	wantState(t, p, MissingOverlay)
	if status, err := inspect(p, true); err != nil || status.State != MissingOverlay {
		t.Fatalf("a dry run must still report the state: %+v, %v", status, err)
	}
	wantError(t, Apply(p.gameDir, testOptions), "缺少對應疊加封包")
	mustRestore(t, p)
	wantFile(t, p.index, index)
}

func TestCorruptBackupIsNotRestored(t *testing.T) {
	p := newGame(t, configWithEnglish, "最大ライフ +{0}")
	mustApply(t, p)
	patched := readFile(t, p.index)
	writeFile(t, p.backupIndex, []byte("damaged"))
	wantError(t, Restore(p.gameDir, testOptions), "校驗不符")
	wantFile(t, p.index, patched)
}

func TestConcurrentRunsAreBlocked(t *testing.T) {
	p := newGame(t, configWithEnglish, "最大ライフ +{0}")
	err := Apply(p.gameDir, withHooks(testHooks{beforeIndexCommit: func() error {
		wantError(t, Apply(p.gameDir, testOptions), "另一個補丁程序正在操作")
		wantError(t, Restore(p.gameDir, testOptions), "另一個補丁程序正在操作")
		return nil
	}}))
	if err != nil {
		t.Fatal(err)
	}
	mustRestore(t, p)
	wantFile(t, p.config, []byte(configWithEnglish))
}

func TestStaleLockIsKept(t *testing.T) {
	p := newGame(t, configWithEnglish, "最大ライフ +{0}")
	stale := []byte(`{"pid":999999999}`)
	writeFile(t, p.lock, stale)
	wantError(t, Apply(p.gameDir, testOptions), "手動刪除該鎖檔")
	wantFile(t, p.lock, stale)
}

func TestApplyWithoutDescriptionChanges(t *testing.T) {
	p := newGame(t, configWithoutLanguage, "最大生命 +{0}")
	index := readFile(t, p.index)
	mustApply(t, p)
	if exists(p.overlayDir) {
		t.Fatal("no overlay should be written")
	}
	wantState(t, p, Patched)
	mustApply(t, p)
	mustRestore(t, p)
	wantFile(t, p.index, index)
	wantFile(t, p.config, []byte(configWithoutLanguage))
}

func TestApplyBeforeFirstGameLaunch(t *testing.T) {
	p := newGame(t, "", "最大ライフ +{0}")
	if err := os.RemoveAll(filepath.Dir(p.config)); err != nil {
		t.Fatal(err)
	}
	mustApply(t, p)
	if language, err := readConfigLanguage(p.config); err != nil || language != TargetLanguage {
		t.Fatalf("language %q, %v", language, err)
	}
	mustRestore(t, p)
	if language, err := readConfigLanguage(p.config); err != nil || language != "" {
		t.Fatalf("language %q, %v", language, err)
	}
}

// Backups written by earlier versions must stay readable.
func TestStateFieldNames(t *testing.T) {
	p := newGame(t, configWithEnglish, "最大ライフ +{0}")
	mustApply(t, p)
	var names []string
	for _, match := range regexp.MustCompile(`(?m)^  "(\w+)":`).FindAllSubmatch(readFile(t, p.state), -1) {
		names = append(names, string(match[1]))
	}
	want := "format commitState createdAt appVersion steamBuildId targetLocaleSlot targetLanguageCode " +
		"originalIndexSha256 originalIndexSize patchedIndexSha256 patchedIndexSize " +
		"overlayBundleName overlaySha256 overlayFileSize stats configLanguageBefore"
	if got := strings.Join(names, " "); got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
}
