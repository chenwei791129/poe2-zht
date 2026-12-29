// Command poe2-zht switches Path of Exile 2 for macOS to Traditional Chinese.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"

	"github.com/charmbracelet/x/term"
	"github.com/chenwei791129/poe2-zht/internal/patcher"
)

// version is set by the release build.
var version = "dev"

const usage = `PoE 2 macOS 繁中補丁助手 %s

用法：
  poe2-zht [選項]            開啟互動介面
  poe2-zht <指令> [選項]

指令：
  apply      套用繁中補丁
  play       以繁中開啟官網版（需要時先套用補丁）
  restore    還原原版資源與語言設定
  status     顯示目前狀態
  check      顯示目前狀態，並預檢可配對的資源

選項：
  --game-dir <path>   只處理指定的遊戲目錄
                      預設處理所有找到的版本：
                      %s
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
	gameDir := flags.String("game-dir", "", "")
	err := flags.Parse(args)
	if errors.Is(err, flag.ErrHelp) {
		fmt.Printf(usage, version, strings.Join(patcher.DefaultGameDirs(), "\n                      "))
		return nil
	}
	if err != nil {
		return err
	}
	flags.Visit(func(f *flag.Flag) {
		if f.Name == "game-dir" && *gameDir == "" {
			err = errors.New("--game-dir 需要指定目錄") // an unset variable must not select every game
		}
	})
	if err != nil {
		return err
	}
	if flags.NArg() > 0 {
		return fmt.Errorf("無法識別的參數：%s", flags.Arg(0))
	}

	if command == "apply" || command == "restore" || command == "play" {
		// Ctrl+C, a closed window or a closed output pipe would leave a stale lock and a half-finished patch.
		signal.Ignore(os.Interrupt, syscall.SIGQUIT, syscall.SIGHUP, syscall.SIGPIPE)
	}
	log := func(line string) { fmt.Println(line) }
	var op operation
	switch command {
	case "":
		if !term.IsTerminal(os.Stdin.Fd()) || !term.IsTerminal(os.Stdout.Fd()) {
			return errors.New("互動介面需要終端機；請改用 apply、play、restore、status 或 check 指令")
		}
		return runTUI(*gameDir)
	case "status", "check":
		op = func(game *patcher.Game, _ patcher.Options) error { return printStatus(game, command == "check") }
	case "apply":
		op = (*patcher.Game).Apply
	case "restore":
		op = (*patcher.Game).Restore
	case "play":
		op = (*patcher.Game).Play
	default:
		return fmt.Errorf("無法識別的指令：%s", command)
	}
	games, err := selectGames(*gameDir)
	if err != nil {
		return err
	}
	if command == "play" && *gameDir == "" {
		games = standaloneOnly(games)
		if len(games) == 0 {
			return errors.New("找不到官網版。Steam 版請直接從 Steam 啟動。")
		}
	}
	return runOnAll(games, op, log)
}

type operation func(*patcher.Game, patcher.Options) error

// selectGames returns the game in dir, or every installed one if dir is empty.
func selectGames(dir string) ([]*patcher.Game, error) {
	if dir == "" {
		return patcher.FindGames()
	}
	game, err := patcher.OpenGame(dir)
	if err != nil {
		return nil, err
	}
	return []*patcher.Game{game}, nil
}

func standaloneOnly(games []*patcher.Game) []*patcher.Game {
	return slices.DeleteFunc(slices.Clone(games), func(g *patcher.Game) bool { return !g.Standalone })
}

// runOnAll runs op on one game after another. A failure does not keep the others from running.
func runOnAll(games []*patcher.Game, op operation, log func(string)) error {
	var errs []error
	for _, game := range games {
		log("【" + game.Name() + "】")
		if err := op(game, patcher.Options{Log: log}); err != nil {
			errs = append(errs, fmt.Errorf("%s：%w", game.Name(), err))
		}
	}
	return errors.Join(errs...)
}

func printStatus(game *patcher.Game, dryRun bool) error {
	s, err := game.Status(dryRun)
	if err != nil {
		return err
	}
	fmt.Printf("遊戲目錄：%s\n", game.Dir)
	fmt.Printf("客戶端版本：%s\n", s.AppVersion)
	if m := s.Manifest; m != nil {
		fmt.Printf("Steam Manifest：buildid=%s, TargetBuildID=%s, StateFlags=%s\n", m.BuildID, m.TargetBuildID, m.StateFlags)
	}
	fmt.Printf("補丁狀態：%s（%s）\n", s.State, stateLabel(s))
	fmt.Printf("索引 SHA-256：%s (%d bytes)\n", s.IndexSHA256, s.IndexSize)
	fmt.Printf("Config 語言：%s\n", languageLabel(s.ConfigLanguage))
	p := s.Plan
	if p == nil {
		if dryRun {
			return errors.New("目前狀態無法預檢")
		}
		return nil
	}
	fmt.Printf("預檢結果：文字表=%d、圖片=%d、UI設定=%d、待重導=%d、.csd 異動=%d/%d（繁中段=%d、補插入=%d、缺譯回退=%d）\n",
		p.Tables, p.Images, p.UISettings, p.Redirects, p.DescriptionChanges, p.Descriptions,
		p.LocalizedSegments, p.InsertedSegments, p.FallbackSegments)
	if len(p.Skipped) > 0 {
		fmt.Printf("略過不相容文字表：%s\n", strings.Join(p.Skipped, ", "))
	}
	return nil
}

var stateLabels = map[patcher.State]string{
	patcher.Unpatched:      "未套用",
	patcher.Patched:        "已套用繁中",
	patcher.MissingOverlay: "疊加封包遺失或損毀，請先還原再套用",
	patcher.Reverted:       "補丁已被移除，請重新套用",
	patcher.Updated:        "遊戲已更新，請重新套用",
	patcher.UnknownPatched: "補丁與備份不符，請修復遊戲檔案",
	patcher.CorruptIndex:   "索引無法解析，請修復遊戲檔案",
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
