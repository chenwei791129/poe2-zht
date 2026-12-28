// Command poe2-zht switches the Steam macOS version of Path of Exile 2 to Traditional Chinese.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/charmbracelet/x/term"
	"github.com/chenwei791129/poe2-zht/internal/patcher"
)

// version is set by the release build.
var version = "dev"

const usage = `PoE 2 Steam macOS 繁中補丁助手 %s

用法：
  poe2-zht [選項]            開啟互動介面
  poe2-zht <指令> [選項]

指令：
  apply      套用繁中補丁
  restore    還原原版索引與語言設定
  status     顯示目前狀態
  check      顯示目前狀態，並預檢可配對的資源

選項：
  --game-dir <path>   指定遊戲目錄
                      預設：%s
  --launch            apply 或 restore 完成後透過 Steam 啟動遊戲
  -h, --help          顯示說明
`

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "執行中止："+err.Error())
		os.Exit(1)
	}
}

func run(args []string) error {
	command := ""
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		command, args = args[0], args[1:]
	}
	flags := flag.NewFlagSet("poe2-zht", flag.ContinueOnError)
	flags.SetOutput(io.Discard) // errors are reported by main
	gameDir := flags.String("game-dir", patcher.DefaultGameDir(), "")
	launch := flags.Bool("launch", false, "")
	err := flags.Parse(args)
	if errors.Is(err, flag.ErrHelp) {
		fmt.Printf(usage, version, patcher.DefaultGameDir())
		return nil
	}
	if err != nil {
		return err
	}
	if flags.NArg() > 0 {
		return fmt.Errorf("無法識別的參數：%s", flags.Arg(0))
	}
	if *launch && command != "apply" && command != "restore" {
		return errors.New("--launch 只能搭配 apply 或 restore")
	}

	if command == "apply" || command == "restore" {
		// Ctrl+C, a closed window or a closed output pipe would leave a stale lock and a half-finished patch.
		signal.Ignore(os.Interrupt, syscall.SIGQUIT, syscall.SIGHUP, syscall.SIGPIPE)
	}
	opts := patcher.Options{Log: func(line string) { fmt.Println(line) }}
	switch command {
	case "":
		if !term.IsTerminal(os.Stdin.Fd()) || !term.IsTerminal(os.Stdout.Fd()) {
			return errors.New("互動介面需要終端機；請改用 apply、restore、status 或 check 指令")
		}
		return runTUI(*gameDir)
	case "status", "check":
		status, err := patcher.CheckStatus(*gameDir, command == "check")
		if err != nil {
			return err
		}
		printStatus(status)
		if command == "check" && status.Plan == nil {
			return errors.New("目前狀態無法預檢")
		}
		return nil
	case "apply":
		err = patcher.Apply(*gameDir, opts)
	case "restore":
		err = patcher.Restore(*gameDir, opts)
	default:
		return fmt.Errorf("無法識別的指令：%s", command)
	}
	if err == nil && *launch {
		err = patcher.LaunchGame()
	}
	return err
}

func printStatus(s *patcher.Status) {
	fmt.Printf("遊戲目錄：%s\n", s.GameDir)
	fmt.Printf("客戶端版本：%s\n", s.AppVersion)
	if m := s.Manifest; m != nil {
		fmt.Printf("Steam Manifest：buildid=%s, TargetBuildID=%s, StateFlags=%s\n", m.BuildID, m.TargetBuildID, m.StateFlags)
	}
	fmt.Printf("補丁狀態：%s（%s）\n", s.State, stateLabel(s))
	fmt.Printf("索引 SHA-256：%s (%d bytes)\n", s.IndexSHA256, s.IndexSize)
	fmt.Printf("Config 語言：%s\n", languageLabel(s.ConfigLanguage))
	if p := s.Plan; p != nil {
		fmt.Printf("預檢結果：文字表=%d、圖片=%d、UI設定=%d、待重導=%d、.csd 異動=%d/%d（繁中段=%d、補插入=%d、缺譯回退=%d）\n",
			p.Tables, p.Images, p.UISettings, p.Redirects, p.DescriptionChanges, p.Descriptions,
			p.LocalizedSegments, p.InsertedSegments, p.FallbackSegments)
		if len(p.Skipped) > 0 {
			fmt.Printf("略過不相容文字表：%s\n", strings.Join(p.Skipped, ", "))
		}
	}
}

var stateLabels = map[patcher.State]string{
	patcher.Unpatched:      "未套用",
	patcher.Patched:        "已套用繁中",
	patcher.MissingOverlay: "疊加封包遺失或損毀，請先還原再套用",
	patcher.SteamUpdated:   "遊戲已更新，請重新套用",
	patcher.UnknownPatched: "補丁與備份不符，請用 Steam 驗證檔案完整性",
	patcher.CorruptIndex:   "索引無法解析，請用 Steam 驗證檔案完整性",
}

func stateLabel(s *patcher.Status) string {
	if s.State == patcher.Patched && !s.Active() {
		return "已套用，但遊戲語言不是 " + patcher.TargetLanguage + "，請重新套用"
	}
	return stateLabels[s.State]
}

func languageLabel(language string) string {
	if language == "" {
		return "（未設定，預設英文）"
	}
	return language
}
