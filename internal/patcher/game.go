package patcher

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
)

// Game is one installed copy of Path of Exile 2.
type Game struct {
	Dir        string
	Standalone bool // installed with the official installer instead of Steam

	app, resources                 string // resources is what the patch changes: the index file or Content.ggpk
	backupDir, state, lock, config string

	// Steam only: resources are loose files.
	bundles, staged, overlayDir, overlay, backupIndex string
}

var psLine = regexp.MustCompile(`^\s*(\d+)\s+(.+)$`)

// SteamManifest holds the fields read from Steam's appmanifest file.
type SteamManifest struct {
	BuildID, TargetBuildID, StateFlags string
}

// DefaultGameDirs returns the default install locations of the Steam and the standalone version.
func DefaultGameDirs() []string {
	home, _ := os.UserHomeDir()
	support := filepath.Join(home, "Library/Application Support")
	return []string{
		filepath.Join(support, "Steam/steamapps/common/Path of Exile 2"),
		filepath.Join(support, "Path of Exile 2"),
	}
}

// FindGames returns the games installed in the default locations.
func FindGames() ([]*Game, error) {
	dirs := DefaultGameDirs()
	var games []*Game
	for _, dir := range dirs {
		if game, err := OpenGame(dir); err == nil {
			games = append(games, game)
		}
	}
	if len(games) == 0 {
		return nil, fmt.Errorf("找不到已安裝的 Path of Exile 2，請以 --game-dir 指定遊戲目錄。已檢查：\n%s", strings.Join(dirs, "\n"))
	}
	return games, nil
}

// OpenGame recognises the game installed in dir by its resource files.
func OpenGame(dir string) (*Game, error) {
	dir, err := filepath.Abs(dir)
	if err == nil {
		dir, err = filepath.EvalSymlinks(dir)
	}
	if err != nil {
		return nil, fmt.Errorf("找不到遊戲目錄：%w", err)
	}
	g := &Game{Dir: dir, config: filepath.Join(dir, "Preferences", "poe2_production_Config.ini")}

	bundles := filepath.Join(dir, "Bundles2")
	index, pack := filepath.Join(bundles, indexFileName), filepath.Join(dir, "Content.ggpk")
	if _, err := os.Stat(index); err == nil {
		g.app = "PathOfExileClient.app"
		g.resources = index
		g.backupDir = filepath.Join(dir, ".poe2-steam-zh-backup")
		g.lock = filepath.Join(dir, ".poe2-steam-zh.lock")
		g.bundles = bundles
		g.staged = filepath.Join(bundles, ".poe2-zh-index.tmp")
		g.overlayDir = filepath.Join(bundles, overlayDirName)
		g.overlay = filepath.Join(bundles, overlayBundle+bundleSuffix)
		g.backupIndex = filepath.Join(g.backupDir, indexFileName+".orig")
	} else if _, err := os.Stat(pack); err == nil {
		g.Standalone = true
		g.app = "Path of Exile 2.app"
		g.resources = pack
		g.backupDir = filepath.Join(dir, ".poe2-zht-backup")
		g.lock = filepath.Join(dir, ".poe2-zht.lock")
	} else {
		return nil, fmt.Errorf("目錄裡沒有遊戲資源（Bundles2/%s 或 Content.ggpk）：%s", indexFileName, dir)
	}
	g.state = filepath.Join(g.backupDir, "state.json")
	return g, nil
}

// Name is the version's display name.
func (g *Game) Name() string {
	if g.Standalone {
		return "官網版"
	}
	return "Steam 版"
}

// repairHint tells how to get the original resource files back.
func (g *Game) repairHint() string {
	if g.Standalone {
		return "請照平常的方式開啟官網版，讓啟動器修復檔案。"
	}
	return "請使用 Steam「驗證遊戲檔案完整性」。"
}

func (g *Game) appVersion() (string, error) {
	plist := filepath.Join(g.Dir, g.app, "Contents/Info.plist")
	out, err := exec.Command("/usr/libexec/PlistBuddy", "-c", "Print :CFBundleVersion", plist).Output()
	if err != nil {
		return "", fmt.Errorf("無法讀取 PoE 2 版本號（%s）：%w", plist, err)
	}
	return strings.TrimSpace(string(out)), nil
}

// steamManifest returns nil if the game has no Steam manifest.
func (g *Game) steamManifest() (*SteamManifest, error) {
	if g.Standalone {
		return nil, nil
	}
	raw, err := os.ReadFile(filepath.Join(g.Dir, "..", "..", "appmanifest_2694490.acf"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	read := func(key string) string {
		if match := regexp.MustCompile(`"` + key + `"\s+"([^"]*)"`).FindSubmatch(raw); match != nil {
			return string(match[1])
		}
		return ""
	}
	return &SteamManifest{
		BuildID:       read("buildid"),
		TargetBuildID: read("TargetBuildID"),
		StateFlags:    read("StateFlags"),
	}, nil
}

// checkClosed fails while the game, or the launcher that is part of the standalone app, is running.
func (g *Game) checkClosed() error {
	out, err := exec.Command("/bin/ps", "-axo", "pid=,comm=").Output()
	if err != nil {
		return fmt.Errorf("無法檢查遊戲是否執行中：%w", err)
	}
	executableDir := "/" + g.app + "/Contents/MacOS/"
	for line := range strings.Lines(string(out)) {
		match := psLine.FindStringSubmatch(strings.TrimRight(line, "\n"))
		if match != nil && strings.Contains(match[2], executableDir) {
			return fmt.Errorf("遊戲或啟動器執行中（PID %s），完全關閉後才能套用或還原。", match[1])
		}
	}
	return nil
}

func (g *Game) checkSteamIdle() error {
	manifest, err := g.steamManifest()
	if err != nil {
		return err
	}
	if manifest != nil && manifest.StateFlags != "" && manifest.StateFlags != "4" {
		return fmt.Errorf("Steam 正在更新或驗證 Path of Exile 2（StateFlags=%s），請等待 Steam 完成後再執行。", manifest.StateFlags)
	}
	return nil
}

// Play applies the patch if needed and opens the standalone version. Its launcher replaces patched
// files when it checks for updates, so that check has to be skipped.
func (g *Game) Play(opts Options) error {
	if !g.Standalone {
		return errors.New("Steam 版請直接從 Steam 啟動。")
	}
	if err := g.lockAndApply(opts); err != nil {
		return err
	}
	if err := exec.Command("/usr/bin/open", "-a", filepath.Join(g.Dir, g.app), "--args", "--nopatch").Run(); err != nil {
		return fmt.Errorf("無法開啟官網版：%w", err)
	}
	opts.logf("已開啟官網版。啟動器會停在 Connecting...，直接按 Launch 即可。")
	opts.logf("若遊戲要求更新，請照平常的方式開啟官網版完成更新，再回來套用一次。")
	return nil
}
