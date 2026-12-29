package patcher

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func openResources(t *testing.T, g *Game) store {
	t.Helper()
	resources, err := g.openStore()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resources.close() })
	return resources
}

// newStandaloneGame packs the resources of the synthetic Steam game into a Content.ggpk.
func newStandaloneGame(t *testing.T, config string) *Game {
	t.Helper()
	steam := newGame(t, config, "最大ライフ +{0}")
	dir := t.TempDir()
	writePack(t, filepath.Join(dir, "Content.ggpk"),
		readFile(t, steam.resources), readFile(t, filepath.Join(steam.bundles, "Base.bundle.bin")))
	if err := os.Rename(filepath.Dir(steam.config), filepath.Join(dir, "Preferences")); err != nil {
		t.Fatal(err)
	}
	g, err := OpenGame(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !g.Standalone {
		t.Fatal("not recognised as the standalone version")
	}
	return g
}

func writePack(t *testing.T, path string, index, base []byte) {
	t.Helper()
	pack := le.AppendUint32(nil, packHeaderSize)
	pack = append(pack, "GGPK"...)
	pack = le.AppendUint32(pack, packVersion)
	pack = append(pack, make([]byte, 16)...)
	digests := map[int64]digest{}
	add := func(record []byte, sum digest) int64 {
		offset := int64(len(pack))
		digests[offset] = sum
		pack = append(pack, record...)
		return offset
	}
	bundles := withEntry(nil, indexFileName, add(fileRecord(indexFileName, index)))
	bundles = withEntry(bundles, "Base.bundle.bin", add(fileRecord("Base.bundle.bin", base)))
	root := withEntry(nil, "Bundles2", add(dirRecord("Bundles2", bundles, digests)))
	root = withEntry(root, "signature.bin", add(fileRecord("signature.bin", []byte("SIGNATURE"))))
	rootOffset := add(dirRecord("", root, digests))
	le.PutUint64(pack[packRootField:], uint64(rootOffset))
	writeFile(t, path, pack)
}

// addFreeRecord appends a free record to the pack, like the ones the launcher leaves behind.
func addFreeRecord(t *testing.T, g *Game, length int) {
	t.Helper()
	pack := readFile(t, g.resources)
	free := make([]byte, length)
	le.PutUint32(free, uint32(length))
	copy(free[4:], "FREE")
	copy(free[8:], pack[packFreeField:packFreeField+8])
	le.PutUint64(pack[packFreeField:], uint64(len(pack)))
	writeFile(t, g.resources, append(pack, free...))
}

func packGrowth(t *testing.T, g *Game) int64 {
	t.Helper()
	state, err := readState(g.state)
	if err != nil || state.Pack == nil {
		t.Fatalf("state %+v, %v", state, err)
	}
	return state.Pack.PatchedSize - state.Pack.OriginalSize
}

func TestPackNameHash(t *testing.T) {
	// Taken from a real Content.ggpk.
	for name, want := range map[string]uint32{"Bundles2": 0xa28a8828, "ggdh": 0x87747ae9, "_.index.bin": 0xcf569b5f} {
		if got := packNameHash(name); got != want {
			t.Errorf("%s: got %#x, want %#x", name, got, want)
		}
	}
}

func TestPackApplyAndRestore(t *testing.T) {
	for _, tc := range []struct {
		label string
		free  int
		grows bool
	}{
		{"at the end of the file", 0, true},
		{"free record too small", 64, true},
		{"inside a free record", 100_000, false},
	} {
		t.Run(tc.label, func(t *testing.T) {
			g := newStandaloneGame(t, configWithEnglish)
			if tc.free > 0 {
				addFreeRecord(t, g, tc.free)
			}
			original := readFile(t, g.resources)

			mustApply(t, g)
			wantState(t, g, Patched)
			if got := string(assetAt(t, g, uiSettingsTarget)); got != "ZH-UI" {
				t.Errorf("UI settings are %q", got)
			}
			csd := assetAt(t, g, "data/statdescriptions/stat_descriptions.csd")
			if !bytes.Contains(csd, utf16LE("\tlang \"Japanese\"\r\n\t1\r\n\t\t# \"最大生命 +{0}\"")) {
				t.Error("the Japanese stat description was not replaced")
			}
			if language, _ := readConfigLanguage(g.config); language != TargetLanguage {
				t.Errorf("language %q", language)
			}
			if grew := packGrowth(t, g) > 0; grew != tc.grows {
				t.Errorf("file grew: %v, want %v", grew, tc.grows)
			}

			patched := readFile(t, g.resources)
			mustApply(t, g)
			wantFile(t, g.resources, patched)

			mustRestore(t, g)
			wantFile(t, g.config, []byte(configWithEnglish))
			restored := readFile(t, g.resources)
			if tc.free > 0 {
				// The unused bytes of a free record may keep our data; everything else must be as before.
				at := len(original) - tc.free + packFreeHeader
				original, restored = original[:at], restored[:min(at, len(restored))]
			}
			if !bytes.Equal(restored, original) {
				t.Error("the pack was not restored")
			}
			if exists(g.backupDir) || exists(g.lock) {
				t.Error("backup or lock left behind")
			}
		})
	}
}

// The launcher puts the original files back when the game is opened the usual way.
func TestPackRevertedByLauncher(t *testing.T) {
	g := newStandaloneGame(t, configWithEnglish)
	original := readFile(t, g.resources)
	mustApply(t, g)
	writeFile(t, g.resources, original)
	addFreeRecord(t, g, 100_000)
	wantState(t, g, Reverted)

	mustApply(t, g)
	wantState(t, g, Patched)
	if grew := packGrowth(t, g); grew != 0 {
		t.Errorf("applying again grew the file by %d bytes", grew)
	}
	mustRestore(t, g)
	wantFile(t, g.config, []byte(configWithEnglish))
	wantState(t, g, Unpatched)
}

func TestPackUpdatedByLauncher(t *testing.T) {
	g := newStandaloneGame(t, configWithEnglish)
	resources := openResources(t, g)
	index, err := resources.readIndex()
	if err != nil {
		t.Fatal(err)
	}
	base, err := resources.readBundle("Base")
	if err != nil {
		t.Fatal(err)
	}
	mustApply(t, g)
	writePack(t, g.resources, reencode(t, index), base)
	updated := readFile(t, g.resources)
	wantState(t, g, Updated)
	mustRestore(t, g)
	wantFile(t, g.resources, updated)
	wantFile(t, g.config, []byte(configWithEnglish))
}

func TestPackInterruptedApply(t *testing.T) {
	fail := func() error { return errors.New("simulated failure") }
	for _, free := range []int{0, 100_000} {
		g := newStandaloneGame(t, configWithEnglish)
		if free > 0 {
			addFreeRecord(t, g, free)
		}
		original := readFile(t, g.resources)

		wantError(t, g.Apply(withHooks(testHooks{beforeIndexCommit: fail})), "simulated failure")
		wantState(t, g, Unpatched)
		if got := readFile(t, g.resources); len(got) != len(original) || !bytes.Equal(got[:packHeaderSize], original[:packHeaderSize]) {
			t.Error("the pack was changed by a failed run")
		}

		wantError(t, g.Apply(withHooks(testHooks{afterIndexCommit: fail})), "simulated failure")
		mustApply(t, g)
		wantState(t, g, Patched)
		mustRestore(t, g)
		if got := readFile(t, g.resources); len(got) != len(original) {
			t.Error("the pack was not restored")
		}
	}
}

// A killed run cannot clean up, so the next one has to.
func TestPackLeftoversOfKilledRun(t *testing.T) {
	for label, next := range map[string]func(*testing.T, *Game){"apply": mustApply, "restore": mustRestore} {
		t.Run(label, func(t *testing.T) {
			g := newStandaloneGame(t, configWithEnglish)
			original := readFile(t, g.resources)
			var killed, state []byte
			wantError(t, g.Apply(withHooks(testHooks{beforeIndexCommit: func() error {
				killed, state = readFile(t, g.resources), readFile(t, g.state)
				return errors.New("killed")
			}})), "killed")
			writeFile(t, g.resources, killed[:len(killed)-100]) // not even fully written
			writeFile(t, g.state, state)

			next(t, g)
			if label == "apply" {
				if got, want := packGrowth(t, g), int64(len(killed)-len(original)); got != want {
					t.Errorf("patch takes %d bytes, want %d", got, want)
				}
				mustRestore(t, g)
			}
			wantFile(t, g.resources, original)
			wantFile(t, g.config, []byte(configWithEnglish))
		})
	}
}

// The launcher may have added files after our leftovers, which must then stay.
func TestPackLeftoversKeptAfterLauncherChange(t *testing.T) {
	g := newStandaloneGame(t, configWithEnglish)
	mustApply(t, g)
	state, err := readState(g.state)
	if err != nil {
		t.Fatal(err)
	}
	state.CommitState = statePending
	state.Pack.OriginalRoot = state.Pack.PatchedRoot // same place, different content
	patched := readFile(t, g.resources)
	if err := openResources(t, g).cleanup(state); err != nil {
		t.Fatal(err)
	}
	wantFile(t, g.resources, patched)
}

func TestPackChangedDuringRun(t *testing.T) {
	g := newStandaloneGame(t, configWithEnglish)
	mustApply(t, g)
	grow := func() error {
		writeFile(t, g.resources, append(readFile(t, g.resources), 0))
		return nil
	}
	wantError(t, g.Restore(withHooks(testHooks{beforeRestoreCommit: grow})), "已被其他程式變動")
	if !exists(g.state) {
		t.Error("the backup must be kept")
	}
}

func TestPackIncompleteDownload(t *testing.T) {
	g := newStandaloneGame(t, configWithEnglish)
	pack := readFile(t, g.resources)
	at := bytes.Index(pack, []byte("SIGNATURE"))
	resources := openResources(t, g).(*packStore)
	record, err := resources.find("Bundles2/Base.bundle.bin")
	if err != nil || at < 0 {
		t.Fatal(at, err)
	}
	pack[record.data+100] ^= 0xff
	writeFile(t, g.resources, pack)
	wantError(t, g.Apply(testOptions), "校驗不符")
	wantFile(t, g.resources, pack)
}

func TestRestoreWithoutPatch(t *testing.T) {
	g := newStandaloneGame(t, configWithEnglish)
	var log []string
	opts := Options{skipRuntimeChecks: true, Log: func(line string) { log = append(log, line) }}
	if err := g.Restore(opts); err != nil || !strings.Contains(strings.Join(log, ""), "無需還原") {
		t.Fatalf("%v, log %q", err, log)
	}
	wantFile(t, g.config, []byte(configWithEnglish))
}

func TestOpenGameWithoutResources(t *testing.T) {
	_, err := OpenGame(t.TempDir())
	wantError(t, err, "沒有遊戲資源")
}

// A crash between switching the root back and giving the space back must not lose the space.
func TestPackInterruptedRestore(t *testing.T) {
	for _, free := range []int{0, 100_000} {
		g := newStandaloneGame(t, configWithEnglish)
		if free > 0 {
			addFreeRecord(t, g, free)
		}
		original := readFile(t, g.resources)
		mustApply(t, g)
		var state []byte
		wantError(t, g.Restore(withHooks(testHooks{beforeRestoreCommit: func() error {
			state = readFile(t, g.state)
			return errors.New("killed")
		}})), "killed")
		pack := readFile(t, g.resources)
		copy(pack[packRootField:packFreeField], original[packRootField:packFreeField])
		writeFile(t, g.resources, pack)
		writeFile(t, g.state, state)

		mustRestore(t, g)
		got := readFile(t, g.resources)
		end := len(original) - free + min(free, packFreeHeader)
		if len(got) != len(original) || !bytes.Equal(got[:end], original[:end]) {
			t.Errorf("free record of %d: space was not given back", free)
		}
		wantFile(t, g.config, []byte(configWithEnglish))
	}
}

// If writing the root reports an error, it may still have reached the file.
func TestPackKeepsSpaceWhenRootMayBeLive(t *testing.T) {
	g := newStandaloneGame(t, configWithEnglish)
	mustApply(t, g)
	state, err := readState(g.state)
	if err != nil {
		t.Fatal(err)
	}
	patched := readFile(t, g.resources)
	state.CommitState = statePending
	resources := openResources(t, g).(*packStore)
	resources.root = state.Pack.OriginalRoot
	resources.file.Close()
	if err := resources.setRoot(state.Pack.PatchedRoot); err == nil {
		t.Fatal("writing to a closed file must fail")
	}
	if err := resources.cleanup(state); err != nil {
		t.Fatal(err)
	}
	wantFile(t, g.resources, patched)
}

// Closing the window does not stop a run, so the player may open the launcher while it is still busy.
func TestNothingIsCleanedUpWhileInUse(t *testing.T) {
	g := newGame(t, configWithEnglish, "最大ライフ +{0}")
	var staged bool
	err := g.Apply(withHooks(testHooks{beforeIndexCommit: func() error {
		staged = exists(g.overlay)
		setSteamFlags(t, g, "1026")
		return nil
	}}))
	wantError(t, err, "StateFlags=1026")
	if !staged || !exists(g.overlay) || !exists(g.state) {
		t.Error("nothing may be cleaned up while the files are in use")
	}
	setSteamFlags(t, g, "4")
	mustRestore(t, g)
	if exists(g.overlayDir) || exists(g.backupDir) {
		t.Error("the next run must clean up")
	}
}

// The launcher may update the game in place, keeping the offset of the root directory.
func TestPackUpdatedWhilePlanning(t *testing.T) {
	g := newStandaloneGame(t, configWithEnglish)
	resources := openResources(t, g).(*packStore)
	root, err := resources.find("")
	if err != nil {
		t.Fatal(err)
	}
	pack := readFile(t, g.resources)
	pack[resources.root+16] ^= 0xff // the root's digest
	writeFile(t, g.resources, pack)
	_, err = resources.stage([]byte("index"), nil, &backupState{}, func() error { return nil })
	wantError(t, err, "已被其他程式變動")
	if now, _ := resources.find(""); now.digest == root.digest {
		t.Fatal("the test did not change the digest")
	}
	wantFile(t, g.resources, pack)
}
