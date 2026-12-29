// Package patcher makes the Japanese slot of Path of Exile 2 show the game's built-in
// Traditional Chinese resources, and undoes it again.
package patcher

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"strings"
	"syscall"
	"time"
)

// These names, and the backup paths in OpenGame, locate patches that are already installed, so changing them would
// leave those without a way to restore.
const (
	targetLocale   = "Japanese"
	TargetLanguage = "ja-JP" // the game language that shows the patched slot
	overlayDirName = "_poe2_zh_hant"
	overlayBundle  = overlayDirName + "/patch"
	indexFileName  = "_.index.bin"
	bundleSuffix   = ".bundle.bin"

	statePending   = "pending"
	stateCommitted = "committed"
)

// State is the patch state of a game directory.
type State string

const (
	Unpatched      State = "unpatched"
	Patched        State = "patched"
	MissingOverlay State = "patched-missing-overlay"
	Reverted       State = "reverted" // the original index is back, but our language setting may remain
	Updated        State = "updated"
	UnknownPatched State = "unknown-patched"
	CorruptIndex   State = "corrupt-index"
)

// Status describes a game directory. Plan is only set by a dry run.
type Status struct {
	State          State
	AppVersion     string
	Manifest       *SteamManifest
	IndexSHA256    string
	IndexSize      int
	ConfigLanguage string // "" if unset
	Running        bool   // the game or its launcher is open
	SteamBusy      error  // set while Steam updates the game
	Plan           *Plan
}

// Active reports whether the game will show Traditional Chinese.
func (s *Status) Active() bool { return s.State == Patched && s.ConfigLanguage == TargetLanguage }

// Options configures Apply and Restore.
type Options struct {
	Log func(string)

	skipRuntimeChecks bool
	hooks             testHooks
}

type testHooks struct {
	beforeIndexCommit, afterIndexCommit, beforeStateFinalize, beforeRestoreCommit func() error
}

func (o Options) logf(format string, args ...any) {
	if o.Log != nil {
		o.Log(fmt.Sprintf(format, args...))
	}
}

func runHook(hook func() error) error {
	if hook == nil {
		return nil
	}
	return hook()
}

type backupStats struct {
	Tables             int      `json:"tables"`
	Images             int      `json:"images"`
	UISettings         int      `json:"uiSettings"`
	Descriptions       int      `json:"descriptions"`
	DescriptionChanges int      `json:"descriptionChanges"`
	LocalizedSegments  int      `json:"localizedSegments"`
	InsertedSegments   int      `json:"insertedSegments"`
	FallbackSegments   int      `json:"fallbackSegments"`
	Unmatched          int      `json:"unmatched"`
	Skipped            []string `json:"skipped"`
}

func (p *Plan) backupStats() backupStats {
	return backupStats{
		Tables:             p.Tables,
		Images:             p.Images,
		UISettings:         p.UISettings,
		Descriptions:       p.Descriptions,
		DescriptionChanges: p.DescriptionChanges,
		LocalizedSegments:  p.LocalizedSegments,
		InsertedSegments:   p.InsertedSegments,
		FallbackSegments:   p.FallbackSegments,
		Unmatched:          p.Unmatched,
		Skipped:            p.Skipped,
	}
}

// backupState is state.json. Restoring an installed patch depends on its field names.
type backupState struct {
	Format               int              `json:"format"`
	CommitState          string           `json:"commitState"`
	CreatedAt            string           `json:"createdAt"`
	AppVersion           string           `json:"appVersion"`
	SteamBuildID         *string          `json:"steamBuildId"`
	TargetLocaleSlot     string           `json:"targetLocaleSlot"`
	TargetLanguageCode   string           `json:"targetLanguageCode"`
	OriginalIndexSHA256  string           `json:"originalIndexSha256"`
	OriginalIndexSize    int              `json:"originalIndexSize"`
	PatchedIndexSHA256   string           `json:"patchedIndexSha256"`
	PatchedIndexSize     int              `json:"patchedIndexSize"`
	OverlayBundleName    *string          `json:"overlayBundleName"`
	OverlaySHA256        *string          `json:"overlaySha256"`
	OverlayFileSize      int              `json:"overlayFileSize"`
	Pack                 *packBackup      `json:"pack,omitempty"`
	Stats                backupStats      `json:"stats"`
	ConfigLanguageBefore languageSnapshot `json:"configLanguageBefore"`
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func readState(path string) (*backupState, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var state backupState
	if err := json.Unmarshal(raw, &state); err != nil {
		return nil, fmt.Errorf("無法讀取備份狀態檔 %s：%w", path, err)
	}
	if state.Format != 1 {
		return nil, fmt.Errorf("無法識別的備份狀態檔格式：%s", path)
	}
	return &state, nil
}

func (s *backupState) save(path string) error {
	raw, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(path, append(raw, '\n'))
}

// overlayValid reports whether the overlay the patched index refers to is intact.
func (s *backupState) overlayValid(from store) bool {
	if s.OverlayBundleName == nil {
		return true
	}
	overlay, err := from.readBundle(*s.OverlayBundleName)
	return err == nil && s.OverlaySHA256 != nil && sha256Hex(overlay) == *s.OverlaySHA256
}

// withLock opens the game's resources and keeps other instances of this program away from them.
func (g *Game) withLock(fn func(store) error) error {
	file, err := os.OpenFile(g.lock, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, fs.ErrExist) {
		return lockedError(g.lock)
	}
	if err != nil {
		return err
	}
	defer os.Remove(g.lock)
	if g.staged != "" {
		defer os.Remove(g.staged) // left by a failed commit, or by an earlier interrupted run
	}
	_, err = fmt.Fprintf(file, "{\"pid\":%d,\"createdAt\":%q}\n", os.Getpid(), timestamp())
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	resources, err := g.openStore()
	if err != nil {
		return err
	}
	defer resources.close()
	return fn(resources)
}

func lockedError(path string) error {
	var holder struct{ PID int }
	if raw, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(raw, &holder) // an unreadable lock is reported without its PID
	}
	if holder.PID <= 0 {
		return fmt.Errorf("另一個補丁程序正在操作此遊戲目錄，請等待其完成後再試。若確定沒有，請手動刪除 %s。", path)
	}
	if errors.Is(syscall.Kill(holder.PID, 0), syscall.ESRCH) {
		return fmt.Errorf("偵測到異常中斷遺留的鎖檔 %s（PID %d 已結束）。請確認沒有其他補丁程序在執行後，手動刪除該鎖檔再重試。", path, holder.PID)
	}
	return fmt.Errorf("另一個補丁程序正在操作此遊戲目錄（PID %d），請等待其完成後再試。", holder.PID)
}

func timestamp() string { return time.Now().UTC().Format("2006-01-02T15:04:05.000Z") }

func (g *Game) checkIdle(opts Options) error {
	if !opts.skipRuntimeChecks {
		if err := g.checkClosed(); err != nil {
			return err
		}
	}
	return g.checkSteamIdle()
}

// Status inspects the game without changing it. A dry run also computes the full patch plan.
func (g *Game) Status(dryRun bool) (*Status, error) {
	version, err := g.appVersion()
	if err != nil {
		return nil, err
	}
	status, err := g.inspect(dryRun)
	if err != nil {
		return nil, err
	}
	status.AppVersion = version
	status.Running = g.checkClosed() != nil
	status.SteamBusy = g.checkSteamIdle()
	return status, nil
}

func (g *Game) inspect(dryRun bool) (*Status, error) {
	resources, err := g.openStore()
	if err != nil {
		return nil, err
	}
	defer resources.close()
	raw, err := resources.readIndex()
	if err != nil {
		return nil, err
	}
	status := &Status{State: Unpatched, IndexSHA256: sha256Hex(raw), IndexSize: len(raw)}
	if status.Manifest, err = g.steamManifest(); err != nil {
		return nil, err
	}
	if status.ConfigLanguage, err = readConfigLanguage(g.config); err != nil {
		return nil, err
	}
	state, err := readState(g.state)
	if err != nil {
		return nil, err
	}
	if state != nil {
		switch {
		case status.IndexSHA256 == state.PatchedIndexSHA256:
			status.State = Patched
			if !state.overlayValid(resources) {
				status.State = MissingOverlay
			}
		case status.IndexSHA256 != state.OriginalIndexSHA256:
			status.State = Updated
		case state.CommitState == stateCommitted:
			status.State = Reverted
		}
	}

	// A missing overlay also makes a dry run impossible, because the index points into it.
	if status.State == MissingOverlay || status.State == Patched && !dryRun {
		return status, nil
	}
	index, err := parseIndexFile(raw)
	if err != nil {
		if dryRun {
			return nil, err
		}
		status.State = CorruptIndex
		return status, nil
	}
	if status.State != Patched && index.hasBundle(overlayBundle) {
		status.State = UnknownPatched
	}
	if dryRun {
		status.Plan, err = planPatch(resources.readBundle, index)
	}
	return status, err
}

// Apply patches the game. It does nothing if the patch is already in place.
func (g *Game) Apply(opts Options) error {
	if err := g.lockAndApply(opts); err != nil {
		return err
	}
	if g.Standalone {
		opts.logf("請用本工具的「以繁中開啟官網版」或 poe2-zht play 開啟遊戲（有指定 --game-dir 時要一併加上）；照平常的方式開啟，啟動器會換回原版資源。")
	}
	return nil
}

func (g *Game) lockAndApply(opts Options) error {
	return g.withLock(func(resources store) error { return g.apply(resources, opts) })
}

func (g *Game) apply(resources store, opts Options) error {
	if err := g.checkIdle(opts); err != nil {
		return err
	}
	version := "test"
	if !opts.skipRuntimeChecks {
		var err error
		if version, err = g.appVersion(); err != nil {
			return err
		}
	}
	manifest, err := g.steamManifest()
	if err != nil {
		return err
	}
	original, err := resources.readIndex()
	if err != nil {
		return err
	}
	originalSHA := sha256Hex(original)
	previous, err := readState(g.state)
	if err != nil {
		return err
	}
	if previous != nil {
		if originalSHA == previous.PatchedIndexSHA256 {
			return g.finishExisting(resources, previous, version, opts)
		}
	}

	opts.logf("正在解析資源索引（版本 %s）...", version)
	index, err := parseIndexFile(original)
	if err != nil {
		return err
	}
	if index.hasBundle(overlayBundle) {
		return errors.New("目前的索引已含補丁疊加紀錄，但找不到相符的備份狀態。" + g.repairHint())
	}
	if previous != nil {
		if err := g.cleanup(resources, previous, opts); err != nil {
			return err
		}
	}
	plan, err := planPatch(resources.readBundle, index)
	if err != nil {
		return err
	}
	opts.logf("已配對 %d 張繁中文字表、%d 個圖片資源、%d 份繁中 UI 字體設定，以及 %d/%d 個 .csd 說明檔（%d 段官方繁中）。",
		plan.Tables, plan.Images, plan.UISettings, plan.DescriptionChanges, plan.Descriptions, plan.LocalizedSegments)
	if len(plan.Skipped) > 0 {
		opts.logf("已略過結構不相容的文字表 (%d)：%s", len(plan.Skipped), strings.Join(plan.Skipped, ", "))
	}

	snapshot, newConfig, err := planLanguageChange(g.config, TargetLanguage)
	if err != nil {
		return err
	}
	if previous != nil && snapshot.PreviousValue != nil && *snapshot.PreviousValue == TargetLanguage {
		// Re-applying after a game update: keep the language from before the first patch, unless the
		// player has chosen another one since.
		snapshot = previous.ConfigLanguageBefore
	}

	// 1. Build the overlay holding every rewritten .csd file, and the index that refers to it.
	state := &backupState{
		Format:               1,
		CommitState:          statePending,
		CreatedAt:            timestamp(),
		AppVersion:           version,
		TargetLocaleSlot:     targetLocale,
		TargetLanguageCode:   TargetLanguage,
		OriginalIndexSHA256:  originalSHA,
		OriginalIndexSize:    len(original),
		Stats:                plan.backupStats(),
		ConfigLanguageBefore: snapshot,
	}
	if manifest != nil && manifest.BuildID != "" {
		state.SteamBuildID = &manifest.BuildID
	}
	var overlay []byte
	if len(plan.overlay) > 0 {
		if overlay, err = encodeRawBundle(plan.overlayPayload(index), index.format); err != nil {
			return err
		}
		name, sum := overlayBundle, sha256Hex(overlay)
		state.OverlayBundleName, state.OverlaySHA256, state.OverlayFileSize = &name, &sum, len(overlay)
	}
	patched, err := encodeRawBundle(index.serialize(), index.format)
	if err != nil {
		return err
	}
	state.PatchedIndexSHA256, state.PatchedIndexSize = sha256Hex(patched), len(patched)

	// 2. Write both without affecting the game, verify them as read back from disk, then make them live.
	// The recovery state is saved on the way, so an interrupted run can be restored.
	if err := g.install(resources, patched, overlay, state, plan, opts); err != nil {
		if live, readErr := resources.readIndex(); readErr != nil || sha256Hex(live) == state.PatchedIndexSHA256 {
			return errors.Join(err, readErr) // possibly live already: keep what restoring needs
		}
		cleanupErr := g.cleanup(resources, state, opts)
		if cleanupErr != nil {
			return errors.Join(err, cleanupErr) // the saved state lets the next run clean up
		}
		if previous != nil {
			err = errors.Join(err, previous.save(g.state))
		}
		return err
	}
	live, err := resources.readIndex()
	if err != nil {
		return err
	}
	if sha256Hex(live) != state.PatchedIndexSHA256 {
		return errors.New("寫入索引後校驗不符")
	}

	// 3. Switch the game language and finalize the state.
	if err := runHook(opts.hooks.afterIndexCommit); err != nil {
		return err
	}
	if err := writeFileAtomic(g.config, newConfig); err != nil {
		return err
	}
	if err := runHook(opts.hooks.beforeStateFinalize); err != nil {
		return err
	}
	state.CommitState = stateCommitted
	if err := state.save(g.state); err != nil {
		return err
	}
	opts.logf("繁中補丁套用完成！")
	return nil
}

// cleanup must not run while the launcher may be changing the same files.
func (g *Game) cleanup(resources store, state *backupState, opts Options) error {
	if err := g.checkIdle(opts); err != nil {
		return err
	}
	return resources.cleanup(state)
}

func (g *Game) install(resources store, index, overlay []byte, state *backupState, plan *Plan, opts Options) error {
	if err := g.checkIdle(opts); err != nil { // planning took a while
		return err
	}
	staged, err := resources.stage(index, overlay, state, func() error { return state.save(g.state) })
	if err != nil {
		return err
	}
	opts.logf("正在讀回驗證新版索引與疊加封包...")
	if err := verifyStaged(staged, index, plan); err != nil {
		return err
	}
	return resources.commit(state, func() error {
		if err := runHook(opts.hooks.beforeIndexCommit); err != nil {
			return err
		}
		return g.checkIdle(opts)
	})
}

// finishExisting handles an index that already is our patched one, including a run interrupted after the commit.
func (g *Game) finishExisting(resources store, state *backupState, version string, opts Options) error {
	if !state.overlayValid(resources) {
		return errors.New("偵測到已套用補丁的索引但缺少對應疊加封包，請先還原再重新套用。")
	}
	language, err := readConfigLanguage(g.config)
	if err != nil {
		return err
	}
	if language != TargetLanguage {
		snapshot, content, err := planLanguageChange(g.config, TargetLanguage)
		if err != nil {
			return err
		}
		state.ConfigLanguageBefore = snapshot
		if err := state.save(g.state); err != nil {
			return err
		}
		if err := writeFileAtomic(g.config, content); err != nil {
			return err
		}
	}
	if state.CommitState != stateCommitted {
		state.CommitState = stateCommitted
		if err := state.save(g.state); err != nil {
			return err
		}
		opts.logf("已補完先前中斷的套用狀態（版本 %s）。", version)
		return nil
	}
	opts.logf("已套用繁中補丁（版本 %s），無需重複修改。", version)
	return nil
}

func verifyStaged(staged store, want []byte, plan *Plan) error {
	raw, err := staged.readIndex()
	if err != nil {
		return err
	}
	failed := errors.New("新版索引讀回驗證未通過，已中止套用（原版索引未更動）。")
	if !bytes.Equal(raw, want) {
		return failed
	}
	index, err := parseIndexFile(raw)
	if err != nil {
		return err
	}
	got, err := planPatch(staged.readBundle, index)
	if err != nil {
		return err
	}
	if got.Redirects != 0 || got.DescriptionChanges != 0 || got.Tables != plan.Tables || got.Images != plan.Images ||
		got.UISettings != plan.UISettings || got.Descriptions != plan.Descriptions ||
		got.LocalizedSegments != plan.LocalizedSegments || !slices.Equal(got.Skipped, plan.Skipped) {
		return failed
	}
	return nil
}

// Restore puts back the original index and language setting, and removes everything Apply created.
func (g *Game) Restore(opts Options) error {
	return g.withLock(func(resources store) error { return g.restore(resources, opts) })
}

func (g *Game) restore(resources store, opts Options) error {
	if err := g.checkIdle(opts); err != nil {
		return err
	}
	state, err := readState(g.state)
	if err != nil {
		return err
	}
	current, err := resources.readIndex()
	if err != nil {
		return err
	}
	currentSHA := sha256Hex(current)

	switch {
	case state != nil && currentSHA == state.PatchedIndexSHA256:
		// If this is interrupted, the next run has to finish cleaning up.
		state.CommitState = statePending
		if err := state.save(g.state); err != nil {
			return err
		}
		err := resources.revert(state, func() error {
			if err := runHook(opts.hooks.beforeRestoreCommit); err != nil {
				return err
			}
			return g.checkIdle(opts)
		})
		if err != nil {
			return err
		}
		restored, err := resources.readIndex()
		if err != nil {
			return err
		}
		if sha256Hex(restored) != state.OriginalIndexSHA256 {
			return errors.New("還原索引後校驗不符")
		}
		opts.logf("已還原原版資源索引。")
	case state != nil && currentSHA == state.OriginalIndexSHA256:
		opts.logf("資源索引已是原版內容，略過覆蓋。")
	default:
		index, err := parseIndexFile(current)
		if err != nil {
			return fmt.Errorf("目前的資源索引無法解析，為避免破壞遊戲檔案，已停止還原。%s（%w）", g.repairHint(), err)
		}
		if index.hasBundle(overlayBundle) {
			return errors.New("目前的資源索引仍引用補丁疊加封包，但與備份紀錄不符，無法安全自動清理。" + g.repairHint())
		}
		if state == nil {
			opts.logf("沒有套用過補丁，無需還原。")
			// A run interrupted before saving its state may have left files that nothing refers to.
			return errors.Join(g.cleanup(resources, &backupState{}, opts), os.RemoveAll(g.backupDir))
		}
		opts.logf("遊戲已更新或修復過資源索引，保留新版，只清理補丁殘留與語言設定。")
	}

	if err := g.cleanup(resources, state, opts); err != nil {
		return err
	}
	restored, err := restoreLanguage(g.config, state.ConfigLanguageBefore)
	if err != nil {
		return err
	}
	if restored {
		opts.logf("已還原語言設定。")
	}
	if err := os.RemoveAll(g.backupDir); err != nil {
		return err
	}
	opts.logf("還原完成。")
	return nil
}
