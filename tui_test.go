package main

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/chenwei791129/poe2-zht/internal/patcher"
)

func press(m model, key tea.KeyPressMsg) (model, tea.Cmd) {
	next, cmd := m.Update(key)
	return next.(model), cmd
}

func update(m model, msg tea.Msg) model {
	next, _ := m.Update(msg)
	return next.(model)
}

func isQuit(cmd tea.Cmd) bool {
	if cmd == nil {
		return false
	}
	_, ok := cmd().(tea.QuitMsg)
	return ok
}

func ready(includeStandalone bool, status patcher.Status) statusMsg {
	msg := statusMsg{games: []gameStatus{{game: &patcher.Game{}, status: &status}}}
	if includeStandalone {
		msg.games = append(msg.games, gameStatus{game: &patcher.Game{Standalone: true}, status: &status})
	}
	return msg
}

func TestKeysAreIgnoredWhileBusy(t *testing.T) {
	ctrlC := tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl}
	m := newModel("/game")
	if _, cmd := press(m, ctrlC); cmd != nil {
		t.Fatal("ctrl+c must not quit while an operation is running")
	}
	m = update(m, ready(false, patcher.Status{State: patcher.Unpatched}))
	m, cmd := press(m, ctrlC)
	if !isQuit(cmd) {
		t.Fatal("ctrl+c must quit when idle")
	}
	if _, cmd := press(m, tea.KeyPressMsg{Code: tea.KeyEnter}); cmd != nil {
		t.Fatal("enter must not start an operation while quitting")
	}
}

func TestOperationRunsOnEveryGame(t *testing.T) {
	m := update(newModel("/game"), ready(true, patcher.Status{State: patcher.Unpatched}))
	run := func(game *patcher.Game, opts patcher.Options) error {
		if !game.Standalone {
			return errors.New("測試錯誤")
		}
		opts.Log("成功")
		return nil
	}
	go m.start(menuItem{run: run})()
	var cmd tea.Cmd = m.nextEvent
	for range 4 {
		var next tea.Model
		next, cmd = m.Update(cmd())
		m = next.(model)
	}
	if got := strings.Join(m.log, " "); got != "【Steam 版】 【官網版】 成功" {
		t.Fatalf("log %q", got)
	}
	if !strings.Contains(m.result, "Steam 版：測試錯誤") || strings.Contains(m.result, "官網版") {
		t.Fatalf("result %q", m.result)
	}
}

func TestStandaloneItemSkipsSteam(t *testing.T) {
	m := update(newModel("/game"), ready(true, patcher.Status{State: patcher.Unpatched}))
	run := func(game *patcher.Game, _ patcher.Options) error { return nil }
	go m.start(menuItem{run: run, standalone: true})()
	for range 2 {
		m = update(m, m.nextEvent())
	}
	if got := strings.Join(m.log, " "); got != "【官網版】" {
		t.Fatalf("log %q", got)
	}
}

func TestLongLogKeepsMenuVisible(t *testing.T) {
	m := update(newModel("/game"), ready(true, patcher.Status{State: patcher.Patched, ConfigLanguage: patcher.TargetLanguage}))
	m = update(m, tea.WindowSizeMsg{Width: 60, Height: 24})
	for i := range 40 {
		m = update(m, logMsg(fmt.Sprintf("紀錄 %d %s", i, strings.Repeat("長", 40))))
	}
	view := m.View().Content
	if lines := strings.Count(view, "\n") + 1; lines > 24 {
		t.Fatalf("view has %d lines", lines)
	}
	for _, want := range []string{"Steam 版", "官網版", "● 已套用繁中", "> 套用繁中", "紀錄 39", "Enter 執行"} {
		if !strings.Contains(view, want) {
			t.Errorf("%q is not visible", want)
		}
	}
}

func TestMenuMatchesInstalledGames(t *testing.T) {
	labels := func(m model) string {
		var out []string
		for _, item := range m.menu() {
			out = append(out, item.label)
		}
		return strings.Join(out, " ")
	}
	m := newModel("/game")
	unpatched := patcher.Status{State: patcher.Unpatched}
	for _, tc := range []struct {
		msg  statusMsg
		want string
	}{
		{ready(false, unpatched), "套用繁中 還原原本語言 重新檢查狀態 離開"},
		{ready(true, unpatched), "套用繁中 以繁中開啟官網版 還原原本語言 重新檢查狀態 離開"},
		{statusMsg{err: errors.New("找不到")}, "重新檢查狀態 離開"},
	} {
		m = update(m, tc.msg)
		if got := labels(m); got != tc.want {
			t.Errorf("menu %q, want %q", got, tc.want)
		}
	}
}

func TestMenuNavigationAndResult(t *testing.T) {
	m := update(newModel("/game"), ready(false, patcher.Status{State: patcher.Updated}))
	m = update(m, tea.WindowSizeMsg{Width: 80, Height: 24})
	if !strings.Contains(m.View().Content, "遊戲已更新，請重新套用") {
		t.Fatal("the patch state is not shown")
	}
	m, _ = press(m, tea.KeyPressMsg{Code: tea.KeyUp})
	if _, cmd := press(m, tea.KeyPressMsg{Code: tea.KeyEnter}); !m.menu()[m.cursor].quit || !isQuit(cmd) {
		t.Fatal("up from the first item must wrap to the quit item")
	}
	// The selected item must stay the same when others appear or disappear.
	m, _ = press(m, tea.KeyPressMsg{Code: tea.KeyUp})
	for _, msg := range []statusMsg{ready(true, patcher.Status{}), {err: errors.New("找不到")}, ready(false, patcher.Status{})} {
		m = update(m, msg)
		if got := m.menu()[m.cursor].label; got != "重新檢查狀態" {
			t.Fatalf("cursor moved to %q", got)
		}
	}
	m.cursor = 0
	m, cmd := press(m, tea.KeyPressMsg{Code: tea.KeyEnter})
	if m.busy == "" || cmd == nil {
		t.Fatal("enter must start the selected operation")
	}
	m = update(m, logMsg("進度"))
	m = update(m, doneMsg{errors.New("測試錯誤")})
	if view := m.View().Content; !strings.Contains(view, "進度") || !strings.Contains(view, "測試錯誤") {
		t.Fatalf("log or error missing from view:\n%s", view)
	}
}

func TestPatchedWithOtherLanguageIsNotShownAsWorking(t *testing.T) {
	s := &patcher.Status{State: patcher.Patched, ConfigLanguage: "en"}
	if label := stateLabel(s); !strings.Contains(label, "請重新套用") {
		t.Fatalf("label %q", label)
	}
}

func TestRunningGameIsNotAWarning(t *testing.T) {
	m := newModel("/game")
	m = update(m, tea.WindowSizeMsg{Width: 80, Height: 24})
	m = update(m, ready(true, patcher.Status{State: patcher.Patched, ConfigLanguage: patcher.TargetLanguage, Running: true}))
	if view := m.View().Content; !strings.Contains(view, "執行中") || strings.Contains(view, "✗") || strings.Contains(view, "關閉") {
		t.Fatalf("a running game must be shown without a warning:\n%s", view)
	}
}
