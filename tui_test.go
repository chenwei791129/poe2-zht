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

func TestKeysAreIgnoredWhileBusy(t *testing.T) {
	ctrlC := tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl}
	m := newModel("/game")
	if _, cmd := press(m, ctrlC); cmd != nil {
		t.Fatal("ctrl+c must not quit while an operation is running")
	}
	m = update(m, statusMsg{status: &patcher.Status{State: patcher.Unpatched}})
	m, cmd := press(m, ctrlC)
	if !isQuit(cmd) {
		t.Fatal("ctrl+c must quit when idle")
	}
	if _, cmd := press(m, tea.KeyPressMsg{Code: tea.KeyEnter}); cmd != nil {
		t.Fatal("enter must not start an operation while quitting")
	}
}

func TestOperationEventsArriveInOrder(t *testing.T) {
	m := newModel("/game")
	run := func(_ string, opts patcher.Options) error {
		opts.Log("第一步")
		opts.Log("第二步")
		return errors.New("測試錯誤")
	}
	go m.start(menuItem{run: run})()
	var cmd tea.Cmd = m.nextEvent
	for range 3 {
		var next tea.Model
		next, cmd = m.Update(cmd())
		m = next.(model)
	}
	if strings.Join(m.log, " ") != "第一步 第二步" || !strings.Contains(m.result, "測試錯誤") {
		t.Fatalf("log %q, result %q", m.log, m.result)
	}
}

func TestLongLogKeepsMenuVisible(t *testing.T) {
	m := update(newModel("/game"), statusMsg{status: &patcher.Status{State: patcher.Patched, ConfigLanguage: patcher.TargetLanguage}})
	m = update(m, tea.WindowSizeMsg{Width: 60, Height: 24})
	for i := range 40 {
		m = update(m, logMsg(fmt.Sprintf("紀錄 %d %s", i, strings.Repeat("長", 40))))
	}
	view := m.View().Content
	if lines := strings.Count(view, "\n") + 1; lines > 24 {
		t.Fatalf("view has %d lines", lines)
	}
	for _, want := range []string{"已套用繁中", menu[0].label, "紀錄 39", "Enter 執行"} {
		if !strings.Contains(view, want) {
			t.Errorf("%q is not visible", want)
		}
	}
}

func TestMenuNavigationAndResult(t *testing.T) {
	m := update(newModel("/game"), statusMsg{status: &patcher.Status{State: patcher.SteamUpdated}})
	m = update(m, tea.WindowSizeMsg{Width: 80, Height: 24})
	if !strings.Contains(m.View().Content, "遊戲已更新，請重新套用") {
		t.Fatal("the patch state is not shown")
	}
	m, _ = press(m, tea.KeyPressMsg{Code: tea.KeyUp})
	if _, cmd := press(m, tea.KeyPressMsg{Code: tea.KeyEnter}); !menu[m.cursor].quit || !isQuit(cmd) {
		t.Fatal("up from the first item must wrap to the quit item")
	}
	m, _ = press(m, tea.KeyPressMsg{Code: tea.KeyDown})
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
