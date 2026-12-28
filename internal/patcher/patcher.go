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
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
)

// The file and directory names below locate patches that are already installed, so changing them would
// leave those without a way to restore.
const (
	targetLocale   = "Japanese"
	TargetLanguage = "ja-JP" // the game language that shows the patched slot
	overlayDirName = "_poe2_zh_hant"
	overlayBundle  = overlayDirName + "/patch"
	backupDirName  = ".poe2-steam-zh-backup"
	lockFileName   = ".poe2-steam-zh.lock"
	indexFileName  = "_.index.bin"
)

// State is the patch state of a game directory.
type State string

const (
	Unpatched      State = "unpatched"
	Patched        State = "patched"
	MissingOverlay State = "patched-missing-overlay"
	SteamUpdated   State = "steam-updated"
	UnknownPatched State = "unknown-patched"
	CorruptIndex   State = "corrupt-index"
)

// Status describes a game directory. Plan is only set by a dry run.
type Status struct {
	GameDir        string
	State          State
	AppVersion     string
	Manifest       *SteamManifest
	IndexSHA256    string
	IndexSize      int
	ConfigLanguage string // "" if unset
	GameBusy       error  // why patching is not possible right now, or nil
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
	Stats                backupStats      `json:"stats"`
	ConfigLanguageBefore languageSnapshot `json:"configLanguageBefore"`
}

type gamePaths struct {
	gameDir, bundles, index, staged, overlayDir, overlay, backupDir, backupIndex, state, lock, config string
}

func resolvePaths(gameDir string) (gamePaths, error) {
	dir, err := filepath.Abs(gameDir)
	if err == nil {
		dir, err = filepath.EvalSymlinks(dir)
	}
	if err != nil {
		return gamePaths{}, fmt.Errorf("找不到遊戲目錄：%w", err)
	}
	bundles, backup := filepath.Join(dir, "Bundles2"), filepath.Join(dir, backupDirName)
	p := gamePaths{
		gameDir:     dir,
		bundles:     bundles,
		index:       filepath.Join(bundles, indexFileName),
		staged:      filepath.Join(bundles, ".poe2-zh-index.tmp"),
		overlayDir:  filepath.Join(bundles, overlayDirName),
		overlay:     filepath.Join(bundles, overlayBundle+".bundle.bin"),
		backupDir:   backup,
		backupIndex: filepath.Join(backup, indexFileName+".orig"),
		state:       filepath.Join(backup, "state.json"),
		lock:        filepath.Join(dir, lockFileName),
		config:      filepath.Join(dir, "Preferences", "poe2_production_Config.ini"),
	}
	if _, err := os.Stat(p.index); err != nil {
		return p, fmt.Errorf("找不到 Steam Bundles2 索引檔：%w", err)
	}
	return p, nil
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func sha256File(path string) (string, error) {
	b, err := os.ReadFile(path)
	return sha256Hex(b), err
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

func (s *backupState) overlayValid(p gamePaths) bool {
	if s.OverlayBundleName == nil {
		return true
	}
	sum, err := sha256File(p.overlay)
	return err == nil && s.OverlaySHA256 != nil && sum == *s.OverlaySHA256
}

// fileRevision identifies one exact version of a file on disk.
type fileRevision struct {
	dev          int32
	ino          uint64
	size         int64
	mtime, ctime syscall.Timespec
}

func readRevision(path string) (fileRevision, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return fileRevision{}, err
	}
	if !info.Mode().IsRegular() {
		return fileRevision{}, fmt.Errorf("目標不是一般檔案：%s", path)
	}
	st := info.Sys().(*syscall.Stat_t)
	return fileRevision{st.Dev, st.Ino, st.Size, st.Mtimespec, st.Ctimespec}, nil
}

func withLockedGame(gameDir string, fn func(gamePaths) error) error {
	p, err := resolvePaths(gameDir)
	if err != nil {
		return err
	}
	file, err := os.OpenFile(p.lock, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, fs.ErrExist) {
		return lockedError(p.lock)
	}
	if err != nil {
		return err
	}
	defer os.Remove(p.lock)
	defer os.Remove(p.staged) // left by a failed commit, or by an earlier interrupted run
	_, err = fmt.Fprintf(file, "{\"pid\":%d,\"createdAt\":%q}\n", os.Getpid(), timestamp())
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return fn(p)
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

func (o Options) checkIdle(p gamePaths) error {
	if !o.skipRuntimeChecks {
		if err := checkGameClosed(p.gameDir); err != nil {
			return err
		}
	}
	return checkSteamIdle(p.gameDir)
}

// commitIndex atomically replaces the live index with the staged one, unless the game or Steam touched it meanwhile.
func (o Options) commitIndex(p gamePaths, expected fileRevision, hook func() error) error {
	if err := runHook(hook); err != nil {
		return err
	}
	if err := o.checkIdle(p); err != nil {
		return err
	}
	current, err := readRevision(p.index)
	if err != nil {
		return err
	}
	if current != expected {
		return fmt.Errorf("處理期間檔案發生變動（可能 Steam 正在更新）：%s", p.index)
	}
	return os.Rename(p.staged, p.index)
}

func verifySHA256(path, want, message string) error {
	got, err := sha256File(path)
	if err != nil {
		return err
	}
	if got != want {
		return errors.New(message)
	}
	return nil
}

// CheckStatus inspects a game directory without changing it. A dry run also computes the full patch plan.
func CheckStatus(gameDir string, dryRun bool) (*Status, error) {
	p, err := resolvePaths(gameDir)
	if err != nil {
		return nil, err
	}
	version, err := readAppVersion(p.gameDir)
	if err != nil {
		return nil, err
	}
	status, err := inspect(p, dryRun)
	if err != nil {
		return nil, err
	}
	status.AppVersion = version
	status.GameBusy = Options{}.checkIdle(p)
	return status, nil
}

func inspect(p gamePaths, dryRun bool) (*Status, error) {
	raw, err := os.ReadFile(p.index)
	if err != nil {
		return nil, err
	}
	status := &Status{GameDir: p.gameDir, State: Unpatched, IndexSHA256: sha256Hex(raw), IndexSize: len(raw)}
	if status.Manifest, err = readSteamManifest(p.gameDir); err != nil {
		return nil, err
	}
	if status.ConfigLanguage, err = readConfigLanguage(p.config); err != nil {
		return nil, err
	}
	state, err := readState(p.state)
	if err != nil {
		return nil, err
	}
	if state != nil {
		switch {
		case status.IndexSHA256 == state.PatchedIndexSHA256:
			status.State = Patched
			if !state.overlayValid(p) {
				status.State = MissingOverlay
			}
		case status.IndexSHA256 != state.OriginalIndexSHA256:
			status.State = SteamUpdated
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
		status.Plan, err = planPatch(p.bundles, index)
	}
	return status, err
}

// Apply patches the game. It does nothing if the patch is already in place.
func Apply(gameDir string, opts Options) error {
	return withLockedGame(gameDir, opts.apply)
}

func (o Options) apply(p gamePaths) error {
	if err := o.checkIdle(p); err != nil {
		return err
	}
	version := "test"
	if !o.skipRuntimeChecks {
		var err error
		if version, err = readAppVersion(p.gameDir); err != nil {
			return err
		}
	}
	manifest, err := readSteamManifest(p.gameDir)
	if err != nil {
		return err
	}
	revision, err := readRevision(p.index)
	if err != nil {
		return err
	}
	original, err := os.ReadFile(p.index)
	if err != nil {
		return err
	}
	originalSHA := sha256Hex(original)
	previous, err := readState(p.state)
	if err != nil {
		return err
	}
	if previous != nil && originalSHA == previous.PatchedIndexSHA256 {
		return o.finishExisting(p, previous, version)
	}

	o.logf("正在解析 Steam Bundles2 索引（版本 %s）...", version)
	index, err := parseIndexFile(original)
	if err != nil {
		return err
	}
	if index.hasBundle(overlayBundle) {
		return errors.New("目前的 _.index.bin 已含補丁疊加紀錄，但找不到相符的備份狀態。請先在 Steam 驗證遊戲檔案完整性後再執行。")
	}
	plan, err := planPatch(p.bundles, index)
	if err != nil {
		return err
	}
	o.logf("已配對 %d 張繁中文字表、%d 個圖片資源、%d 份繁中 UI 字體設定，以及 %d/%d 個 .csd 說明檔（%d 段官方繁中）。",
		plan.Tables, plan.Images, plan.UISettings, plan.DescriptionChanges, plan.Descriptions, plan.LocalizedSegments)
	if len(plan.Skipped) > 0 {
		o.logf("已略過結構不相容的文字表 (%d)：%s", len(plan.Skipped), strings.Join(plan.Skipped, ", "))
	}

	snapshot, newConfig, err := planLanguageChange(p.config, TargetLanguage)
	if err != nil {
		return err
	}
	if previous != nil {
		// Re-applying after a Steam update: keep the language from before the first patch.
		snapshot = previous.ConfigLanguageBefore
	}

	// 1. Save a verified backup of the original index before touching anything.
	if err := writeFileAtomic(p.backupIndex, original); err != nil {
		return err
	}
	if err := verifySHA256(p.backupIndex, originalSHA, "原版 _.index.bin 備份校驗失敗"); err != nil {
		return err
	}

	// 2. Write the overlay bundle holding every rewritten .csd file.
	state := &backupState{
		Format:               1,
		CommitState:          "pending",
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
	if len(plan.overlay) > 0 {
		encoded, err := encodeRawBundle(plan.overlayPayload(index), index.format)
		if err != nil {
			return err
		}
		if err := writeFileAtomic(p.overlay, encoded); err != nil {
			return err
		}
		name, sum := overlayBundle, sha256Hex(encoded)
		state.OverlayBundleName, state.OverlaySHA256, state.OverlayFileSize = &name, &sum, len(encoded)
	}

	// 3. Stage the new index and verify it, with the overlay, as read back from disk.
	encoded, err := encodeRawBundle(index.serialize(), index.format)
	if err != nil {
		return err
	}
	if err := writeFileAtomic(p.staged, encoded); err != nil {
		return err
	}
	o.logf("正在讀回驗證新版 _.index.bin 與疊加封包...")
	if err := verifyStaged(p, encoded, plan); err != nil {
		return err
	}
	state.PatchedIndexSHA256, state.PatchedIndexSize = sha256Hex(encoded), len(encoded)

	// 4. Persist the recovery state before swapping the index, so an interrupted run can be restored.
	if err := state.save(p.state); err != nil {
		return err
	}
	if err := o.commitIndex(p, revision, o.hooks.beforeIndexCommit); err != nil {
		if previous != nil {
			err = errors.Join(err, previous.save(p.state))
		}
		return err
	}
	if err := verifySHA256(p.index, state.PatchedIndexSHA256, "寫入 _.index.bin 後校驗不符"); err != nil {
		return err
	}
	if len(plan.overlay) == 0 {
		if err := os.RemoveAll(p.overlayDir); err != nil {
			return err
		}
	}

	// 5. Switch the game language and finalize the state.
	if err := runHook(o.hooks.afterIndexCommit); err != nil {
		return err
	}
	if err := writeFileAtomic(p.config, newConfig); err != nil {
		return err
	}
	if err := runHook(o.hooks.beforeStateFinalize); err != nil {
		return err
	}
	state.CommitState = "committed"
	if err := state.save(p.state); err != nil {
		return err
	}
	o.logf("繁中補丁套用完成！原版索引已備份至 %s", p.backupIndex)
	o.logf("語言設定已切換為 %s，從 Steam 啟動即可顯示繁體中文。", TargetLanguage)
	return nil
}

// finishExisting handles an index that already is our patched one, including a run interrupted after the swap.
func (o Options) finishExisting(p gamePaths, state *backupState, version string) error {
	if !state.overlayValid(p) {
		return errors.New("偵測到已套用補丁的索引但缺少對應疊加封包，請先執行 restore 還原後再重新套用。")
	}
	language, err := readConfigLanguage(p.config)
	if err != nil {
		return err
	}
	if language != TargetLanguage {
		_, content, err := planLanguageChange(p.config, TargetLanguage)
		if err != nil {
			return err
		}
		if err := writeFileAtomic(p.config, content); err != nil {
			return err
		}
	}
	if state.CommitState != "committed" {
		state.CommitState = "committed"
		if err := state.save(p.state); err != nil {
			return err
		}
		o.logf("已補完先前中斷的套用狀態（PoE 2 %s）。", version)
		return nil
	}
	o.logf("目前 Steam 版 PoE 2 (%s) 已套用繁中補丁，無需重複修改。", version)
	return nil
}

func verifyStaged(p gamePaths, want []byte, plan *Plan) error {
	raw, err := os.ReadFile(p.staged)
	if err != nil {
		return err
	}
	failed := errors.New("新版 _.index.bin 讀回驗證未通過，已中止套用（原版索引未更動）。")
	if !bytes.Equal(raw, want) {
		return failed
	}
	index, err := parseIndexFile(raw)
	if err != nil {
		return err
	}
	got, err := planPatch(p.bundles, index)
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
func Restore(gameDir string, opts Options) error {
	return withLockedGame(gameDir, opts.restore)
}

func (o Options) restore(p gamePaths) error {
	if err := o.checkIdle(p); err != nil {
		return err
	}
	state, err := readState(p.state)
	if err != nil {
		return err
	}
	if state == nil {
		return fmt.Errorf("找不到補丁備份紀錄（%s）。若需要重置，請使用 Steam「驗證遊戲檔案完整性」。", p.state)
	}
	revision, err := readRevision(p.index)
	if err != nil {
		return err
	}
	current, err := os.ReadFile(p.index)
	if err != nil {
		return err
	}

	switch sha256Hex(current) {
	case state.PatchedIndexSHA256:
		if err := o.restoreIndex(p, state, revision); err != nil {
			return err
		}
		o.logf("已逐位元組還原原版 Bundles2/_.index.bin。")
	case state.OriginalIndexSHA256:
		o.logf("Bundles2/_.index.bin 已是原版內容，略過覆蓋。")
	default:
		index, err := parseIndexFile(current)
		if err != nil {
			return fmt.Errorf("目前的 _.index.bin 無法解析且與備份紀錄不符，為避免破壞遊戲檔案，已保留疊加封包與備份。請使用 Steam「驗證遊戲檔案完整性」。（%w）", err)
		}
		if index.hasBundle(overlayBundle) {
			return errors.New("目前的 _.index.bin 雜湊與備份紀錄不符，但仍引用補丁疊加封包，無法安全自動清理。已保留現有檔案與備份，請使用 Steam「驗證遊戲檔案完整性」。")
		}
		o.logf("偵測到 Steam 已更新或重驗過 Bundles2/_.index.bin，保留新版索引不予回退，僅清理殘留疊加封包與語言設定。")
	}

	if err := os.RemoveAll(p.overlayDir); err != nil {
		return err
	}
	restored, err := restoreLanguage(p.config, state.ConfigLanguageBefore)
	if err != nil {
		return err
	}
	if restored {
		o.logf("已還原 Preferences/poe2_production_Config.ini 語言設定。")
	}
	if err := os.RemoveAll(p.backupDir); err != nil {
		return err
	}
	o.logf("已清理疊加封包與備份目錄，遊戲目錄已還原。")
	return nil
}

func (o Options) restoreIndex(p gamePaths, state *backupState, revision fileRevision) error {
	backup, err := os.ReadFile(p.backupIndex)
	if err != nil {
		return fmt.Errorf("找不到原版索引備份檔：%w", err)
	}
	if sha256Hex(backup) != state.OriginalIndexSHA256 {
		return errors.New("原版索引備份檔校驗不符，已停止還原以避免覆蓋損毀資料。")
	}
	if err := writeFileAtomic(p.staged, backup); err != nil {
		return err
	}
	if err := verifySHA256(p.staged, state.OriginalIndexSHA256, "還原暫存檔校驗不符"); err != nil {
		return err
	}
	if err := o.commitIndex(p, revision, o.hooks.beforeRestoreCommit); err != nil {
		return err
	}
	return verifySHA256(p.index, state.OriginalIndexSHA256, "還原 _.index.bin 後校驗不符")
}
