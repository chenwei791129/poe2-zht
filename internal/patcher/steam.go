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

const (
	steamAppID = "2694490"
	gameApp    = "PathOfExileClient.app"
)

var (
	psLine      = regexp.MustCompile(`^\s*(\d+)\s+(.+)$`)
	gameProcess = regexp.MustCompile(`(?:^|/)Path of Exile 2$`)
)

// SteamManifest holds the fields read from Steam's appmanifest file.
type SteamManifest struct {
	BuildID, TargetBuildID, StateFlags string
}

// DefaultGameDir returns Steam's default install location for Path of Exile 2.
func DefaultGameDir() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, "Library/Application Support/Steam/steamapps/common/Path of Exile 2")
}

// LaunchGame asks Steam to start the game.
func LaunchGame() error {
	return exec.Command("/usr/bin/open", "steam://rungameid/"+steamAppID).Run()
}

func readAppVersion(gameDir string) (string, error) {
	plist := filepath.Join(gameDir, gameApp, "Contents/Info.plist")
	out, err := exec.Command("/usr/libexec/PlistBuddy", "-c", "Print :CFBundleVersion", plist).Output()
	if err != nil {
		return "", fmt.Errorf("無法讀取 PoE 2 版本號（%s）：%w", plist, err)
	}
	return strings.TrimSpace(string(out)), nil
}

// readSteamManifest returns nil if the game directory has no Steam manifest.
func readSteamManifest(gameDir string) (*SteamManifest, error) {
	raw, err := os.ReadFile(filepath.Join(gameDir, "..", "..", "appmanifest_"+steamAppID+".acf"))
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

func checkSteamIdle(gameDir string) error {
	manifest, err := readSteamManifest(gameDir)
	if err != nil {
		return err
	}
	if manifest != nil && manifest.StateFlags != "" && manifest.StateFlags != "4" {
		return fmt.Errorf("Steam 正在更新或驗證 Path of Exile 2（StateFlags=%s），請等待 Steam 完成後再執行。", manifest.StateFlags)
	}
	return nil
}

func checkGameClosed(gameDir string) error {
	out, err := exec.Command("/bin/ps", "-axo", "pid=,comm=").Output()
	if err != nil {
		return fmt.Errorf("無法檢查遊戲是否執行中：%w", err)
	}
	prefix := filepath.Join(gameDir, gameApp, "Contents/MacOS") + "/"
	for line := range strings.Lines(string(out)) {
		match := psLine.FindStringSubmatch(strings.TrimRight(line, "\n"))
		if match != nil && (strings.HasPrefix(match[2], prefix) || gameProcess.MatchString(match[2])) {
			return fmt.Errorf("Path of Exile 2 仍在執行中（PID %s），請先完全關閉遊戲再繼續。", match[1])
		}
	}
	return nil
}
