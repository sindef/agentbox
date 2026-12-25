package tui

import (
	"context"
	"strconv"
	"strings"

	"agentbox/internal/manager"
	"agentbox/internal/store"

	tea "github.com/charmbracelet/bubbletea"
)

type launchForm struct {
	focus      int
	prompt     string
	model      string
	runner     string
	runnerImg  string
	runnerCmd  string
	loopMode   string
	maxIters   string
	profCursor int
	profSel    map[string]bool
	adhocEnv   string
	adhocCtx   string
}

func newLaunchForm(profiles []store.Profile) *launchForm {
	return &launchForm{
		model:    "opencode-anthropic/claude-sonnet-4-5",
		runner:   "opencode",
		loopMode: "fresh",
		profSel:  make(map[string]bool),
	}
}

const launchFieldCount = 10

func (a *App) updateLaunch(m tea.KeyMsg) (tea.Model, tea.Cmd) {
	f := a.launch
	switch m.String() {
	case "esc":
		a.mode = viewGoals
		return a, nil
	case "tab", "down":
		f.focus = (f.focus + 1) % launchFieldCount
		return a, nil
	case "shift+tab", "up":
		f.focus = (f.focus - 1 + launchFieldCount) % launchFieldCount
		return a, nil
	case "ctrl+s":
		var profIDs []string
		for _, p := range a.profiles {
			if f.profSel[p.ID] {
				profIDs = append(profIDs, p.ID)
			}
		}
		maxIters := 0
		if strings.TrimSpace(f.maxIters) != "" {
			n, err := strconv.Atoi(strings.TrimSpace(f.maxIters))
			if err != nil || n < 0 {
				a.errMsg = "invalid max iters"
				return a, nil
			}
			maxIters = n
		}
		spec := manager.LaunchSpec{
			Prompt:       f.prompt,
			Model:        f.model,
			Runner:       f.runner,
			RunnerImage:  f.runnerImg,
			RunnerCmd:    f.runnerCmd,
			LoopMode:     f.loopMode,
			MaxIters:     maxIters,
			ProfileIDs:   profIDs,
			AdhocEnv:     f.adhocEnv,
			AdhocContext: f.adhocCtx,
		}
		a.mode = viewGoals
		a.flashMsg = "launching..."
		a.errMsg = ""
		return a, func() tea.Msg {
			g, err := a.mgr.Launch(context.Background(), spec)
			if err != nil {
				return opDoneMsg{err: err}
			}
			return opDoneMsg{msg: "launched " + g.ID}
		}
	}

	switch f.focus {
	case 0:
		f.prompt = editText(f.prompt, m, true)
	case 1:
		f.model = editText(f.model, m, false)
	case 2:
		if m.String() == " " || m.String() == "left" || m.String() == "right" || m.String() == "enter" {
			if f.runner == "opencode" {
				f.runner = "generic"
			} else {
				f.runner = "opencode"
			}
		}
	case 3:
		f.runnerImg = editText(f.runnerImg, m, false)
	case 4:
		f.runnerCmd = editText(f.runnerCmd, m, false)
	case 5:
		if m.String() == " " || m.String() == "left" || m.String() == "right" || m.String() == "enter" {
			if f.loopMode == "fresh" {
				f.loopMode = "continuous"
			} else {
				f.loopMode = "fresh"
			}
		}
	case 6:
		f.maxIters = editText(f.maxIters, m, false)
	case 7:
		if len(a.profiles) > 0 {
			switch m.String() {
			case "left", "h":
				if f.profCursor > 0 {
					f.profCursor--
				}
			case "right", "l":
				if f.profCursor < len(a.profiles)-1 {
					f.profCursor++
				}
			case " ", "enter":
				id := a.profiles[f.profCursor].ID
				f.profSel[id] = !f.profSel[id]
			}
		}
	case 8:
		f.adhocEnv = editText(f.adhocEnv, m, true)
	case 9:
		f.adhocCtx = editText(f.adhocCtx, m, true)
	}
	return a, nil
}

func (a *App) viewLaunch() string {
	f := a.launch
	lbl := func(idx int, name string) string {
		if f.focus == idx {
			return stFocus.Render("> " + name)
		}
		return stDim.Render("  " + name)
	}
	cur := func(idx int) string {
		if f.focus == idx {
			return "█"
		}
		return ""
	}
	var b strings.Builder
	b.WriteString(lbl(0, "Goal Prompt") + "\n  " + strings.ReplaceAll(f.prompt, "\n", "\n  ") + cur(0) + "\n\n")
	b.WriteString(lbl(1, "Model") + ": " + f.model + cur(1) + "\n")
	b.WriteString(lbl(2, "Runner") + ": [" + f.runner + "]\n")
	if f.runner == "generic" {
		b.WriteString(lbl(3, "Image") + ": " + f.runnerImg + cur(3) + "\n")
		b.WriteString(lbl(4, "Cmd Template") + ": " + f.runnerCmd + cur(4) + "\n")
	} else {
		b.WriteString(lbl(3, "Image") + ": " + stDim.Render("(default agent image)") + "\n")
		b.WriteString(lbl(4, "Cmd Template") + ": " + stDim.Render("(opencode)") + "\n")
	}
	b.WriteString(lbl(5, "Loop Mode") + ": [" + f.loopMode + "]\n")
	b.WriteString(lbl(6, "Max Iters") + ": " + f.maxIters + cur(6) + stDim.Render(" (blank = unlimited)") + "\n")
	b.WriteString(lbl(7, "Profiles") + ": ")
	if len(a.profiles) == 0 {
		b.WriteString(stDim.Render("none"))
	} else {
		var parts []string
		for i, p := range a.profiles {
			mark := " "
			if f.profSel[p.ID] {
				mark = "x"
			}
			item := "[" + mark + "] " + p.Name
			if f.focus == 7 && i == f.profCursor {
				item = stSelected.Render(item)
			}
			parts = append(parts, item)
		}
		b.WriteString(strings.Join(parts, "  "))
	}
	b.WriteString("\n\n")
	b.WriteString(lbl(8, "Ad-hoc Env (KEY=VAL)") + "\n  " + strings.ReplaceAll(f.adhocEnv, "\n", "\n  ") + cur(8) + "\n\n")
	b.WriteString(lbl(9, "Ad-hoc Context") + "\n  " + strings.ReplaceAll(f.adhocCtx, "\n", "\n  ") + cur(9) + "\n")
	return b.String()
}

func editText(s string, m tea.KeyMsg, multiline bool) string {
	switch m.Type {
	case tea.KeyBackspace:
		if len(s) > 0 {
			r := []rune(s)
			return string(r[:len(r)-1])
		}
		return s
	case tea.KeyEnter:
		if multiline {
			return s + "\n"
		}
		return s
	case tea.KeySpace:
		return s + " "
	case tea.KeyRunes:
		chunk := strings.ReplaceAll(string(m.Runes), "\r\n", "\n")
		chunk = strings.ReplaceAll(chunk, "\r", "\n")
		if !multiline {
			chunk = strings.ReplaceAll(chunk, "\n", "")
		}
		return s + chunk
	default:
		return s
	}
}
