package main

import (
	"fmt"
	"slices"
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

type menuItem struct {
	label      string
	run        operation // nil for refresh and quit
	standalone bool      // only for the standalone version
	quit       bool
}

var allItems = []menuItem{
	{label: "套用繁中", run: (*patcher.Game).Apply},
	{label: "以繁中開啟官網版", run: (*patcher.Game).Play, standalone: true},
	{label: "還原原本語言", run: (*patcher.Game).Restore},
	{label: "重新檢查狀態"},
	{label: "離開", quit: true},
}

type gameStatus struct {
	game   *patcher.Game
	status *patcher.Status
	err    error
}

type (
	statusMsg struct {
		games []gameStatus
		err   error // no game was found
	}
	logMsg  string
	doneMsg struct{ err error }
	tickMsg struct{}
)

type model struct {
	gameDir   string
	games     []gameStatus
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
	games, err := selectGames(m.gameDir)
	if err != nil {
		return statusMsg{err: err}
	}
	var msg statusMsg
	for _, game := range games {
		status, err := game.Status(false)
		msg.games = append(msg.games, gameStatus{game, status, err})
	}
	return msg
}

func (m model) installed() []*patcher.Game {
	var games []*patcher.Game
	for _, g := range m.games {
		games = append(games, g.game)
	}
	return games
}

// menu leaves out what does not apply to the installed versions.
func (m model) menu() []menuItem {
	hasStandalone := slices.ContainsFunc(m.games, func(g gameStatus) bool { return g.game.Standalone })
	return slices.DeleteFunc(slices.Clone(allItems), func(item menuItem) bool {
		if item.standalone {
			return !hasStandalone
		}
		return item.run != nil && len(m.games) == 0
	})
}

func (m model) nextEvent() tea.Msg { return <-m.events }

func (m model) start(item menuItem) tea.Cmd {
	games := m.installed()
	if item.standalone {
		games = standaloneOnly(games)
	}
	return func() tea.Msg {
		log := func(line string) { m.events <- logMsg(line) }
		m.events <- doneMsg{runOnAll(games, item.run, log)}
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
		firstCheck := m.games == nil && m.statusErr == nil
		selected := m.menu()[m.cursor].label
		m.games, m.statusErr, m.busy = msg.games, msg.err, ""
		// Items may come and go; stay on the selected one so that enter does not start something else.
		m.cursor = max(0, slices.IndexFunc(m.menu(), func(item menuItem) bool { return item.label == selected && !firstCheck }))
	case logMsg:
		m.log = append(m.log, string(msg))
		return m, m.nextEvent
	case doneMsg:
		m.result = goodStyle.Render("✓ 完成")
		if msg.err != nil {
			m.result = badStyle.Render("✗ " + strings.ReplaceAll(msg.err.Error(), "\n", "\n✗ "))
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
	menu := m.menu()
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
	for i, item := range m.menu() {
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
		return badStyle.Render(m.statusErr.Error()) + "\n"
	}
	var b strings.Builder
	for _, g := range m.games {
		name := lipgloss.NewStyle().Width(8).Render(g.game.Name()) // as wide as "Steam 版"
		if g.err != nil {
			fmt.Fprintf(&b, "%s  %s\n", name, badStyle.Render("✗ "+g.err.Error()))
			continue
		}
		s := g.status
		label := stateLabel(s)
		switch {
		case s.Active():
			label = goodStyle.Render("● " + label)
		case s.State == patcher.Unpatched:
			label = "○ " + label
		default:
			label = badStyle.Render("● " + label)
		}
		fmt.Fprintf(&b, "%s  %s\n", name, label)
		indent := strings.Repeat(" ", lipgloss.Width(name))
		details := "版本 " + s.AppVersion + " · 語言 " + languageLabel(s.ConfigLanguage)
		if s.Running {
			details += " · 執行中" // not a warning: the player may just have opened it from here
		}
		fmt.Fprintf(&b, "%s  %s\n", indent, dimStyle.Render(details))
		if s.SteamBusy != nil {
			fmt.Fprintf(&b, "%s  %s\n", indent, badStyle.Render("✗ "+s.SteamBusy.Error()))
		}
	}
	return b.String()
}
