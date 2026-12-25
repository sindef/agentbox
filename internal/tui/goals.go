package tui

import (
	"context"
	"fmt"
	"strings"
	"time"

	"agentbox/internal/store"

	tea "github.com/charmbracelet/bubbletea"
)

func (a *App) updateGoals(m tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch m.String() {
	case "j", "down":
		if a.goalIdx < len(a.goals)-1 {
			a.goalIdx++
		}
	case "k", "up":
		if a.goalIdx > 0 {
			a.goalIdx--
		}
	case "r":
		return a, a.loadDataCmd()
	case "n":
		a.launch = newLaunchForm(a.profiles)
		a.mode = viewLaunch
		a.errMsg = ""
		a.flashMsg = ""
	case "enter":
		if len(a.goals) > 0 {
			a.selectedID = a.goals[a.goalIdx].ID
			a.mode = viewDetail
			a.detailTab = 0
			a.autoFollow = true
			a.events = nil
			a.stateText = ""
			a.nudgeActive = false
			return a, a.loadDetailCmd(a.selectedID)
		}
	case "p":
		if len(a.goals) > 0 {
			g := a.goals[a.goalIdx]
			return a, a.togglePauseCmd(g)
		}
	case "s":
		if len(a.goals) > 0 {
			id := a.goals[a.goalIdx].ID
			return a, func() tea.Msg {
				if err := a.mgr.Stop(context.Background(), id); err != nil {
					return opDoneMsg{err: err}
				}
				return opDoneMsg{msg: "stopped " + id}
			}
		}
	case "d":
		if len(a.goals) > 0 {
			a.confirmDelete = a.goals[a.goalIdx].ID
			a.confirmDeleteKind = "goal"
		}
	}
	return a, nil
}

func (a *App) togglePauseCmd(g store.Goal) tea.Cmd {
	return func() tea.Msg {
		if g.Status == "paused" {
			if err := a.mgr.Resume(g.ID); err != nil {
				return opDoneMsg{err: err}
			}
			return opDoneMsg{msg: "resumed " + g.ID}
		}
		if err := a.mgr.Pause(g.ID); err != nil {
			return opDoneMsg{err: err}
		}
		return opDoneMsg{msg: "paused " + g.ID}
	}
}

func (a *App) viewGoals() string {
	if len(a.goals) == 0 {
		return "\n" + stDim.Render("  No goals. Press n to launch.")
	}
	var b strings.Builder
	hdr := fmt.Sprintf("  %-10s %-14s %-18s %-5s %-13s %-8s %s", "ID", "STATUS", "MODEL", "ITER", "REQ/TOK", "AGE", "GOAL")
	b.WriteString(stDim.Render(hdr) + "\n")
	for i, g := range a.goals {
		st := g.Status
		if g.Status == "sleeping" && !g.WakeAt.IsZero() {
			rem := time.Until(g.WakeAt)
			if rem > 0 {
				st = "sleep " + fmtDur(rem)
			}
		}
		tok := fmt.Sprintf("%d/%s/%s", g.ReqCount, fmtTok(g.InputTokens), fmtTok(g.OutputTokens))
		age := fmtDur(time.Since(g.CreatedAt))
		goalWidth := max(a.width-78, 12)
		line := fmt.Sprintf("  %-10s %-14s %-18s %-5d %-13s %-8s %s",
			g.ID, trunc(st, 14), trunc(g.Model, 18), g.Iteration, trunc(tok, 13), age, trunc(g.Title, goalWidth))
		if i == a.goalIdx {
			b.WriteString(stSelected.Width(a.width).Render(line))
		} else {
			statusColored := statusStyle(g.Status).Render(fmt.Sprintf("%-14s", trunc(st, 14)))
			prefix := fmt.Sprintf("  %-10s ", g.ID)
			rest := fmt.Sprintf(" %-18s %-5d %-13s %-8s %s",
				trunc(g.Model, 18), g.Iteration, trunc(tok, 13), age, trunc(g.Title, goalWidth))
			b.WriteString(prefix + statusColored + rest)
		}
		b.WriteByte('\n')
	}
	return b.String()
}

func (a *App) updateDetail(m tea.KeyMsg) (tea.Model, tea.Cmd) {
	if a.nudgeActive {
		switch m.String() {
		case "esc":
			a.nudgeActive = false
			a.nudgeBuf = ""
		case "enter":
			msg := strings.TrimSpace(a.nudgeBuf)
			id := a.selectedID
			a.nudgeActive = false
			a.nudgeBuf = ""
			if msg != "" {
				return a, func() tea.Msg {
					if err := a.mgr.Nudge(id, msg); err != nil {
						return opDoneMsg{err: err}
					}
					return opDoneMsg{msg: "nudged " + id}
				}
			}
		case "backspace":
			if len(a.nudgeBuf) > 0 {
				r := []rune(a.nudgeBuf)
				a.nudgeBuf = string(r[:len(r)-1])
			}
		default:
			if m.Type == tea.KeyRunes || m.Type == tea.KeySpace {
				a.nudgeBuf += string(m.Runes)
			}
		}
		return a, nil
	}

	switch m.String() {
	case "esc", "q":
		a.mode = viewGoals
		a.selectedID = ""
	case "?":
		a.showHelp = true
	case "1":
		a.detailTab = 0
	case "2":
		a.detailTab = 1
		return a, a.loadDetailCmd(a.selectedID)
	case "3":
		a.detailTab = 2
	case "j", "down":
		a.autoFollow = false
		a.streamOff++
	case "k", "up":
		a.autoFollow = false
		if a.streamOff > 0 {
			a.streamOff--
		}
	case "G":
		a.autoFollow = true
		a.scrollToBottom()
	case "m":
		a.nudgeActive = true
		a.nudgeBuf = ""
	case "p":
		if g := a.selectedGoal(); g != nil {
			return a, a.togglePauseCmd(*g)
		}
	case "s":
		id := a.selectedID
		return a, func() tea.Msg {
			if err := a.mgr.Stop(context.Background(), id); err != nil {
				return opDoneMsg{err: err}
			}
			return opDoneMsg{msg: "stopped " + id}
		}
	case "d":
		a.confirmDelete = a.selectedID
		a.confirmDeleteKind = "goal"
	case "x":
		cmd := &shellExec{
			mux:    a.mux,
			teaIn:  a.teaIn,
			goalID: a.selectedID,
		}
		return a, tea.Exec(cmd, func(err error) tea.Msg {
			return shellDoneMsg{err: err}
		})
	}
	return a, nil
}

func (a *App) scrollToBottom() {
	avail := max(a.height-7, 1)
	if len(a.events) > avail {
		a.streamOff = len(a.events) - avail
	} else {
		a.streamOff = 0
	}
}

func (a *App) viewDetail() string {
	g := a.selectedGoal()
	if g == nil {
		return stDim.Render("  Goal not found")
	}
	st := g.Status
	if g.Status == "sleeping" && !g.WakeAt.IsZero() {
		st += " (" + fmtDur(time.Until(g.WakeAt)) + ")"
	}
	head := fmt.Sprintf(" %s  %s  %s  iter:%d  req:%d in:%s out:%s  %s",
		stFocus.Render(g.ID),
		statusStyle(g.Status).Render(st),
		g.Model,
		g.Iteration,
		g.ReqCount,
		fmtTok(g.InputTokens),
		fmtTok(g.OutputTokens),
		g.LoopMode,
	)
	subtabs := []string{"[1] Stream", "[2] State", "[3] Context"}
	var stParts []string
	for i, s := range subtabs {
		if i == a.detailTab {
			stParts = append(stParts, stFocus.Render(s))
		} else {
			stParts = append(stParts, stDim.Render(s))
		}
	}

	var b strings.Builder
	b.WriteString(head + "\n")
	b.WriteString(" " + strings.Join(stParts, "  ") + "\n")
	if a.nudgeActive {
		b.WriteString(" " + stNudge.Render("nudge> ") + a.nudgeBuf + "█\n")
	}
	avail := max(a.height-7, 1)
	switch a.detailTab {
	case 0:
		if len(a.events) == 0 {
			b.WriteString(stDim.Render("  (no events yet)"))
			break
		}
		start := a.streamOff
		if start > len(a.events) {
			start = max(len(a.events)-avail, 0)
		}
		end := min(start+avail, len(a.events))
		for _, ev := range a.events[start:end] {
			ts := ev.TS.UTC().Format("15:04:05")
			line := trunc(ev.Text, max(a.width-18, 20))
			var tag string
			switch ev.Kind {
			case "tool":
				tag = stTool.Render("tool  ")
			case "error":
				tag = stErr.Render("err   ")
			case "system":
				tag = stDim.Render("sys   ")
			case "nudge":
				tag = stNudge.Render("nudge ")
			default:
				tag = "      "
			}
			b.WriteString(fmt.Sprintf(" %s %s %s\n", stDim.Render(ts), tag, line))
		}
	case 1:
		if strings.TrimSpace(a.stateText) == "" {
			b.WriteString(stDim.Render("  (/workspace/.goal-state.md empty)"))
			break
		}
		lines := strings.Split(a.stateText, "\n")
		start := min(a.streamOff, max(len(lines)-1, 0))
		end := min(start+avail, len(lines))
		for _, line := range lines[start:end] {
			b.WriteString(" " + line + "\n")
		}
	case 2:
		b.WriteString(" " + stFocus.Render("Prompt") + "\n")
		for _, line := range strings.Split(g.Prompt, "\n") {
			b.WriteString("   " + line + "\n")
		}
		b.WriteString("\n " + stFocus.Render("Profiles") + ": ")
		if len(g.ProfileIDs) == 0 {
			b.WriteString(stDim.Render("none") + "\n")
		} else {
			var names []string
			for _, pid := range g.ProfileIDs {
				names = append(names, a.profileName(pid))
			}
			b.WriteString(strings.Join(names, ", ") + "\n")
		}
		if g.AdhocEnv != "" {
			b.WriteString("\n " + stFocus.Render("Ad-hoc Env") + ": " + fmt.Sprintf("%d line(s) (masked)\n", len(strings.Split(strings.TrimSpace(g.AdhocEnv), "\n"))))
		}
		if g.AdhocContext != "" {
			b.WriteString("\n " + stFocus.Render("Ad-hoc Context") + "\n")
			for _, line := range strings.Split(g.AdhocContext, "\n") {
				b.WriteString("   " + line + "\n")
			}
		}
	}
	return b.String()
}

func (a *App) profileName(id string) string {
	for _, p := range a.profiles {
		if p.ID == id {
			return p.Name
		}
	}
	return id
}
