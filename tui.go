package main

import (
	"fmt"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/chenwei791129/poe2-zht/internal/patcher"
)

var (
	titleStyle  = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Yellow)
	cursorStyle = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Cyan)
	goodStyle   = lipgloss.NewStyle().Foreground(lipgloss.Green)
	badStyle    = lipgloss.NewStyle().Foreground(lipgloss.Red)
	dimStyle    = lipgloss.NewStyle().Faint(true)
)

const checkingStatus = "正在檢查遊戲狀態"

type operation func(gameDir string, opts patcher.Options) error

type menuItem struct {
	label  string
	run    operation // nil for refresh and quit
	launch bool
	quit   bool
}

var menu = []menuItem{
	{label: "套用繁中並啟動遊戲", run: patcher.Apply, launch: true},
	{label: "只套用繁中", run: patcher.Apply},
	{label: "還原原本語言並啟動遊戲", run: patcher.Restore, launch: true},
	{label: "只還原原本語言", run: patcher.Restore},
	{label: "重新檢查狀態"},
	{label: "離開", quit: true},
}

type (
	statusMsg struct {
		status *patcher.Status
		err    error
	}
	logMsg  string
	doneMsg struct{ err error }
	tickMsg struct{}
)

type model struct {
	gameDir   string
	status    *patcher.Status
	statusErr error
	cursor    int
	busy      string // what is running, or "" when idle
	frame     int
	log       []string
	result    string
	events    chan tea.Msg // messages from the running operation
	width     int
	height    int
}

func runTUI(gameDir string) error {
	// Ctrl+C arrives as a key press, so it cannot interrupt a running operation.
	_, err := tea.NewProgram(newModel(gameDir), tea.WithoutSignalHandler()).Run()
	return err
}

func newModel(gameDir string) model {
	return model{gameDir: gameDir, busy: checkingStatus, events: make(chan tea.Msg)}
}

func (m model) Init() tea.Cmd { return tea.Batch(m.checkStatus, tick()) }

func (m model) checkStatus() tea.Msg {
	status, err := patcher.CheckStatus(m.gameDir, false)
	return statusMsg{status, err}
}

func (m model) nextEvent() tea.Msg { return <-m.events }

func (m model) start(item menuItem) tea.Cmd {
	return func() tea.Msg {
		err := item.run(m.gameDir, patcher.Options{Log: func(line string) { m.events <- logMsg(line) }})
		if err == nil && item.launch {
			err = patcher.LaunchGame()
		}
		m.events <- doneMsg{err}
		return nil
	}
}

func tick() tea.Cmd {
	return tea.Tick(100*time.Millisecond, func(time.Time) tea.Msg { return tickMsg{} })
}

func (m model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
	case tickMsg:
		if m.busy != "" {
			m.frame++
			return m, tick()
		}
	case statusMsg:
		m.status, m.statusErr, m.busy = msg.status, msg.err, ""
	case logMsg:
		m.log = append(m.log, string(msg))
		return m, m.nextEvent
	case doneMsg:
		m.result = goodStyle.Render("✓ 完成")
		if msg.err != nil {
			m.result = badStyle.Render("✗ " + msg.err.Error())
		}
		m.busy = checkingStatus
		return m, m.checkStatus // the running tick continues
	case tea.KeyPressMsg:
		if m.busy == "" {
			return m.handleKey(msg.String())
		}
	}
	return m, nil
}

func (m model) handleKey(key string) (tea.Model, tea.Cmd) {
	switch key {
	case "ctrl+c", "q", "esc":
		return m.quit()
	case "up", "k":
		m.cursor = (m.cursor + len(menu) - 1) % len(menu)
	case "down", "j":
		m.cursor = (m.cursor + 1) % len(menu)
	case "enter":
		item := menu[m.cursor]
		if item.quit {
			return m.quit()
		}
		m.log, m.result = nil, ""
		if item.run == nil {
			m.busy = checkingStatus
			return m, m.Init()
		}
		m.busy = "執行中，請勿關閉視窗"
		return m, tea.Batch(m.start(item), m.nextEvent, tick())
	}
	return m, nil
}

// quit marks the model busy so a key pressed before the program ends cannot start an operation.
func (m model) quit() (tea.Model, tea.Cmd) {
	m.busy = "正在離開"
	return m, tea.Quit
}

func (m model) View() tea.View {
	wrap := lipgloss.NewStyle().Width(m.width)
	top, bottom := wrap.Render(m.topView()), wrap.Render(m.bottomView())
	var log []string
	if len(m.log) > 0 {
		log = strings.Split(wrap.Render(dimStyle.Render("· "+strings.Join(m.log, "\n· "))), "\n")
	}
	// Drop the oldest log lines first; the renderer would cut off the status and menu instead.
	if room := max(0, m.height-lipgloss.Height(top)-lipgloss.Height(bottom)); len(log) > room {
		log = log[len(log)-room:]
	}
	parts := append([]string{top}, log...)
	return tea.NewView(strings.Join(append(parts, bottom), "\n"))
}

func (m model) topView() string {
	var b strings.Builder
	b.WriteString(titleStyle.Render("PoE 2 繁中補丁助手") + " " + dimStyle.Render(version) + "\n\n")
	b.WriteString(m.statusView() + "\n")
	for i, item := range menu {
		switch {
		case m.busy != "":
			b.WriteString(dimStyle.Render("  "+item.label) + "\n")
		case i == m.cursor:
			b.WriteString(cursorStyle.Render("> "+item.label) + "\n")
		default:
			b.WriteString("  " + item.label + "\n")
		}
	}
	return b.String()
}

func (m model) bottomView() string {
	footer := dimStyle.Render("↑/↓ 選擇  Enter 執行  q 離開")
	if m.busy != "" {
		frames := []rune("⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏")
		footer = fmt.Sprintf("%c %s...", frames[m.frame%len(frames)], m.busy)
	}
	if m.result != "" {
		return m.result + "\n" + footer
	}
	return footer
}

func (m model) statusView() string {
	if m.statusErr != nil {
		return badStyle.Render("無法讀取遊戲狀態："+m.statusErr.Error()) + "\n"
	}
	if m.status == nil {
		return dimStyle.Render("遊戲目錄  "+m.gameDir) + "\n"
	}
	s := m.status
	label := stateLabel(s)
	var state string
	switch {
	case s.Active():
		state = goodStyle.Render("● " + label)
	case s.State == patcher.Unpatched:
		state = "○ " + label
	default:
		state = badStyle.Render("● " + label)
	}
	ready := goodStyle.Render("✓ 可以操作")
	if s.GameBusy != nil {
		ready = badStyle.Render("✗ " + s.GameBusy.Error())
	}
	return fmt.Sprintf("補丁狀態  %s\n遊戲版本  %s\n遊戲語言  %s\n目前環境  %s\n遊戲目錄  %s\n",
		state, s.AppVersion, languageLabel(s.ConfigLanguage), ready, dimStyle.Render(s.GameDir))
}
