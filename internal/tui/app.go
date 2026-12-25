package tui

import (
	"context"
	"fmt"
	"io"
	"strings"
	"time"

	"agentbox/internal/manager"
	"agentbox/internal/store"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

type viewMode int

const (
	viewGoals viewMode = iota
	viewDetail
	viewLaunch
	viewProfiles
	viewProfileForm
	viewProviders
	viewProviderForm
)

type App struct {
	store  *store.Store
	mgr    *manager.Manager
	mux    *sessionMux
	teaIn  io.Writer
	width  int
	height int

	mode     viewMode
	showHelp bool
	errMsg   string
	flashMsg string

	goals       []store.Goal
	goalIdx     int
	selectedID  string
	detailTab   int
	events      []store.GoalEvent
	streamOff   int
	autoFollow  bool
	stateText   string
	nudgeActive bool
	nudgeBuf    string

	launch *launchForm

	profiles    []store.Profile
	profIdx     int
	profForm    *profileForm

	providers   map[string]store.Provider
	provNames   []string
	provIdx     int
	provKeyBuf  string

	confirmDelete     string
	confirmDeleteKind string

	subCh     chan manager.Event
	subCancel func()
}

type tickMsg time.Time
type goalEventMsg manager.Event
type refreshMsg struct {
	goals     []store.Goal
	profiles  []store.Profile
	providers []store.Provider
	err       error
}
type detailLoadedMsg struct {
	goalID string
	events []store.GoalEvent
	state  string
}
type opDoneMsg struct {
	msg string
	err error
}
type shellDoneMsg struct{ err error }

func NewApp(s *store.Store, mgr *manager.Manager, mux *sessionMux, teaIn io.Writer, w, h int) *App {
	ch, cancel := mgr.Subscribe()
	return &App{
		store:      s,
		mgr:        mgr,
		mux:        mux,
		teaIn:      teaIn,
		width:      max(w, 60),
		height:     max(h, 16),
		autoFollow: true,
		provNames:  []string{"opencode", "openai", "anthropic", "google"},
		providers:  make(map[string]store.Provider),
		subCh:      ch,
		subCancel:  cancel,
	}
}

func (a *App) Close() {
	if a.subCancel != nil {
		a.subCancel()
		a.subCancel = nil
	}
}

func (a *App) Init() tea.Cmd {
	return tea.Batch(a.loadDataCmd(), a.waitEventCmd(), tickCmd())
}

func tickCmd() tea.Cmd {
	return tea.Tick(time.Second, func(t time.Time) tea.Msg { return tickMsg(t) })
}

func (a *App) waitEventCmd() tea.Cmd {
	ch := a.subCh
	return func() tea.Msg {
		ev, ok := <-ch
		if !ok {
			return nil
		}
		return goalEventMsg(ev)
	}
}

func (a *App) loadDataCmd() tea.Cmd {
	return func() tea.Msg {
		gs, err := a.store.ListGoals()
		if err != nil {
			return refreshMsg{err: err}
		}
		ps, err := a.store.ListProfiles()
		if err != nil {
			return refreshMsg{err: err}
		}
		pvs, err := a.store.ListProviders()
		if err != nil {
			return refreshMsg{err: err}
		}
		return refreshMsg{goals: gs, profiles: ps, providers: pvs}
	}
}

func (a *App) loadDetailCmd(goalID string) tea.Cmd {
	return func() tea.Msg {
		evs, _ := a.store.ListEvents(goalID, 400)
		state, _ := a.mgr.ReadState(context.Background(), goalID)
		return detailLoadedMsg{goalID: goalID, events: evs, state: state}
	}
}

func (a *App) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch m := msg.(type) {
	case tea.WindowSizeMsg:
		a.width = max(m.Width, 60)
		a.height = max(m.Height, 16)
		return a, nil
	case tickMsg:
		cmds := []tea.Cmd{tickCmd()}
		if a.mode == viewGoals || a.mode == viewDetail {
			cmds = append(cmds, a.loadDataCmd())
		}
		if a.mode == viewDetail && a.detailTab == 1 && a.selectedID != "" {
			cmds = append(cmds, a.loadDetailCmd(a.selectedID))
		}
		return a, tea.Batch(cmds...)
	case goalEventMsg:
		ev := manager.Event(m)
		if a.mode == viewDetail && ev.GoalID == a.selectedID && ev.Kind != "status" {
			a.events = append(a.events, store.GoalEvent{TS: ev.TS, Kind: ev.Kind, Text: ev.Text})
			if len(a.events) > 500 {
				a.events = a.events[len(a.events)-500:]
			}
			if a.autoFollow {
				a.scrollToBottom()
			}
		}
		return a, tea.Batch(a.waitEventCmd(), a.loadDataCmd())
	case refreshMsg:
		if m.err != nil {
			a.errMsg = m.err.Error()
			return a, nil
		}
		a.goals = m.goals
		if a.goalIdx >= len(a.goals) && len(a.goals) > 0 {
			a.goalIdx = len(a.goals) - 1
		}
		a.profiles = m.profiles
		if a.profIdx >= len(a.profiles) && len(a.profiles) > 0 {
			a.profIdx = len(a.profiles) - 1
		}
		a.providers = make(map[string]store.Provider, len(m.providers))
		for _, p := range m.providers {
			a.providers[p.Name] = p
		}
		return a, nil
	case detailLoadedMsg:
		if m.goalID == a.selectedID {
			a.events = m.events
			a.stateText = m.state
			if a.autoFollow {
				a.scrollToBottom()
			}
		}
		return a, nil
	case opDoneMsg:
		if m.err != nil {
			a.errMsg = m.err.Error()
			a.flashMsg = ""
		} else {
			a.errMsg = ""
			a.flashMsg = m.msg
		}
		cmds := []tea.Cmd{a.loadDataCmd()}
		if a.mode == viewDetail && a.selectedID != "" {
			cmds = append(cmds, a.loadDetailCmd(a.selectedID))
		}
		return a, tea.Batch(cmds...)
	case shellDoneMsg:
		if m.err != nil {
			a.errMsg = m.err.Error()
		}
		return a, tea.Batch(tea.ClearScreen, a.loadDetailCmd(a.selectedID))
	case tea.KeyMsg:
		if m.String() == "ctrl+c" {
			a.Close()
			return a, tea.Quit
		}
		if a.showHelp {
			if m.String() == "?" || m.String() == "esc" || m.String() == "q" {
				a.showHelp = false
			}
			return a, nil
		}
		if a.confirmDelete != "" {
			return a.handleConfirmDelete(m)
		}
		if a.mode == viewLaunch {
			return a.updateLaunch(m)
		}
		if a.mode == viewProfileForm {
			return a.updateProfileForm(m)
		}
		if a.mode == viewProviderForm {
			return a.updateProviderForm(m)
		}
		if a.mode == viewDetail {
			return a.updateDetail(m)
		}
		switch m.String() {
		case "q":
			a.Close()
			return a, tea.Quit
		case "?":
			a.showHelp = true
			return a, nil
		case "1":
			a.mode = viewGoals
			a.errMsg = ""
			return a, a.loadDataCmd()
		case "2":
			a.mode = viewProfiles
			a.errMsg = ""
			return a, a.loadDataCmd()
		case "3":
			a.mode = viewProviders
			a.errMsg = ""
			return a, a.loadDataCmd()
		}
		switch a.mode {
		case viewGoals:
			return a.updateGoals(m)
		case viewProfiles:
			return a.updateProfiles(m)
		case viewProviders:
			return a.updateProviders(m)
		}
	}
	return a, nil
}

func (a *App) handleConfirmDelete(m tea.KeyMsg) (tea.Model, tea.Cmd) {
	id := a.confirmDelete
	kind := a.confirmDeleteKind
	switch m.String() {
	case "y", "Y":
		a.confirmDelete = ""
		a.confirmDeleteKind = ""
		switch kind {
		case "goal":
			return a, func() tea.Msg {
				if err := a.mgr.Delete(context.Background(), id); err != nil {
					return opDoneMsg{err: err}
				}
				if a.mode == viewDetail && a.selectedID == id {
					a.mode = viewGoals
					a.selectedID = ""
				}
				return opDoneMsg{msg: "deleted " + id}
			}
		case "profile":
			return a, func() tea.Msg {
				if err := a.store.DeleteProfile(id); err != nil {
					return opDoneMsg{err: err}
				}
				return opDoneMsg{msg: "deleted profile"}
			}
		case "provider":
			return a, func() tea.Msg {
				if err := a.store.DeleteProviderKey(id); err != nil {
					return opDoneMsg{err: err}
				}
				return opDoneMsg{msg: "cleared " + id}
			}
		}
	default:
		a.confirmDelete = ""
		a.confirmDeleteKind = ""
	}
	return a, nil
}

func (a *App) View() string {
	tabs := []struct {
		label  string
		active bool
	}{
		{"1 Goals", a.mode == viewGoals || a.mode == viewDetail || a.mode == viewLaunch},
		{"2 Profiles", a.mode == viewProfiles || a.mode == viewProfileForm},
		{"3 Providers", a.mode == viewProviders || a.mode == viewProviderForm},
	}
	var tabParts []string
	for _, t := range tabs {
		if t.active {
			tabParts = append(tabParts, stTabActive.Render(t.label))
		} else {
			tabParts = append(tabParts, stTabInactive.Render(t.label))
		}
	}
	header := stHeaderBar.Width(a.width).Render(strings.Join(tabParts, " "))

	var body string
	switch a.mode {
	case viewGoals:
		body = a.viewGoals()
	case viewDetail:
		body = a.viewDetail()
	case viewLaunch:
		body = a.viewLaunch()
	case viewProfiles:
		body = a.viewProfiles()
	case viewProfileForm:
		body = a.viewProfileForm()
	case viewProviders:
		body = a.viewProviders()
	case viewProviderForm:
		body = a.viewProviderForm()
	}

	if a.showHelp {
		body = lipgloss.Place(a.width, max(a.height-3, 5), lipgloss.Center, lipgloss.Center, a.viewHelp())
	}

	status := ""
	if a.confirmDelete != "" {
		status = stWarn.Render(fmt.Sprintf("Delete %s %s? [y/n]", a.confirmDeleteKind, a.confirmDelete))
	} else if a.errMsg != "" {
		status = stErr.Render("err: " + a.errMsg)
	} else if a.flashMsg != "" {
		status = stGood.Render(a.flashMsg)
	} else {
		status = stFooter.Render(a.footerHints())
	}

	bodyHeight := max(a.height-3, 1)
	lines := strings.Split(body, "\n")
	if len(lines) > bodyHeight {
		lines = lines[:bodyHeight]
	}
	for len(lines) < bodyHeight {
		lines = append(lines, "")
	}
	return strings.Join([]string{header, strings.Join(lines, "\n"), status}, "\n")
}

func (a *App) footerHints() string {
	switch a.mode {
	case viewGoals:
		return "n new  enter open  p pause/resume  s stop  d delete  r refresh  ? help  q quit"
	case viewDetail:
		return "1/2/3 tab  j/k scroll  G tail  m nudge  p pause/resume  x shell  s stop  d del  esc back  ? help"
	case viewLaunch:
		return "tab next  shift+tab prev  space toggle  ctrl+s launch  esc cancel"
	case viewProfiles:
		return "n new  e/enter edit  d delete  ? help  q quit"
	case viewProfileForm:
		return "tab next  shift+tab prev  ctrl+s save  esc cancel"
	case viewProviders:
		return "enter/e set key  d clear  ? help  q quit"
	case viewProviderForm:
		return "enter save  esc cancel"
	}
	return "? help  q quit"
}

func (a *App) viewHelp() string {
	text := strings.Join([]string{
		stFocus.Render("Keybindings"),
		"",
		"1 / 2 / 3   Switch Goals / Profiles / Providers",
		"n           New goal / profile",
		"enter       Open goal / edit profile / set provider key",
		"p           Pause / resume goal",
		"m           Nudge goal with new message (wakes sleep/done)",
		"x           Interactive container shell (exit returns to TUI)",
		"s           Stop goal container (keeps workspace)",
		"d           Delete (with y/n confirm)",
		"ctrl+s      Submit form",
		"esc         Back / cancel",
		"q           Quit SSH session",
	}, "\n")
	return stBox.Render(text)
}

func (a *App) selectedGoal() *store.Goal {
	for i := range a.goals {
		if a.goals[i].ID == a.selectedID {
			return &a.goals[i]
		}
	}
	return nil
}

func trunc(s string, n int) string {
	s = strings.ReplaceAll(strings.ReplaceAll(s, "\n", " "), "\r", "")
	if n <= 3 || len(s) <= n {
		return s
	}
	return s[:n-3] + "..."
}

func fmtDur(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	h := int(d.Hours())
	m := int(d.Minutes()) % 60
	s := int(d.Seconds()) % 60
	if h > 0 {
		return fmt.Sprintf("%dh%02dm", h, m)
	}
	if m > 0 {
		return fmt.Sprintf("%dm%02ds", m, s)
	}
	return fmt.Sprintf("%ds", s)
}

func fmtTok(n int64) string {
	if n >= 1_000_000 {
		return fmt.Sprintf("%.1fM", float64(n)/1_000_000)
	}
	if n >= 1_000 {
		return fmt.Sprintf("%.1fk", float64(n)/1_000)
	}
	return fmt.Sprintf("%d", n)
}
