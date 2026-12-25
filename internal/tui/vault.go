package tui

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"strings"

	"agentbox/internal/store"

	tea "github.com/charmbracelet/bubbletea"
)

type profileForm struct {
	id      string
	name    string
	env     string
	context string
	focus   int
}

func (a *App) updateProfiles(m tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch m.String() {
	case "j", "down":
		if a.profIdx < len(a.profiles)-1 {
			a.profIdx++
		}
	case "k", "up":
		if a.profIdx > 0 {
			a.profIdx--
		}
	case "n":
		b := make([]byte, 4)
		_, _ = rand.Read(b)
		a.profForm = &profileForm{id: "p-" + hex.EncodeToString(b)}
		a.mode = viewProfileForm
	case "e", "enter":
		if len(a.profiles) > 0 {
			p := a.profiles[a.profIdx]
			a.profForm = &profileForm{
				id:      p.ID,
				name:    p.Name,
				env:     p.Env,
				context: p.Context,
			}
			a.mode = viewProfileForm
		}
	case "d":
		if len(a.profiles) > 0 {
			a.confirmDelete = a.profiles[a.profIdx].ID
			a.confirmDeleteKind = "profile"
		}
	}
	return a, nil
}

func (a *App) viewProfiles() string {
	if len(a.profiles) == 0 {
		return "\n" + stDim.Render("  No profiles. Press n to create.")
	}
	var b strings.Builder
	b.WriteString(stDim.Render(fmt.Sprintf("  %-12s %-24s %-12s %-12s", "ID", "NAME", "ENV KEYS", "CONTEXT")) + "\n")
	for i, p := range a.profiles {
		envCount := 0
		for _, l := range strings.Split(p.Env, "\n") {
			if strings.Contains(l, "=") {
				envCount++
			}
		}
		ctxInfo := "empty"
		if strings.TrimSpace(p.Context) != "" {
			ctxInfo = fmt.Sprintf("%dB (masked)", len(p.Context))
		}
		line := fmt.Sprintf("  %-12s %-24s %-12s %-12s", p.ID, trunc(p.Name, 24), fmt.Sprintf("%d vars", envCount), ctxInfo)
		if i == a.profIdx {
			b.WriteString(stSelected.Width(a.width).Render(line))
		} else {
			b.WriteString(line)
		}
		b.WriteByte('\n')
	}
	return b.String()
}

func (a *App) updateProfileForm(m tea.KeyMsg) (tea.Model, tea.Cmd) {
	f := a.profForm
	switch m.String() {
	case "esc":
		a.mode = viewProfiles
		return a, nil
	case "tab", "down":
		f.focus = (f.focus + 1) % 3
		return a, nil
	case "shift+tab", "up":
		f.focus = (f.focus - 1 + 3) % 3
		return a, nil
	case "ctrl+s":
		if strings.TrimSpace(f.name) == "" {
			a.errMsg = "profile name required"
			return a, nil
		}
		p := store.Profile{
			ID:      f.id,
			Name:    strings.TrimSpace(f.name),
			Env:     f.env,
			Context: f.context,
		}
		a.mode = viewProfiles
		return a, func() tea.Msg {
			if err := a.store.SaveProfile(p); err != nil {
				return opDoneMsg{err: err}
			}
			return opDoneMsg{msg: "saved profile " + p.Name}
		}
	}
	switch f.focus {
	case 0:
		f.name = editText(f.name, m, false)
	case 1:
		f.env = editText(f.env, m, true)
	case 2:
		f.context = editText(f.context, m, true)
	}
	return a, nil
}

func (a *App) viewProfileForm() string {
	f := a.profForm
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
	b.WriteString(lbl(0, "Name") + ": " + f.name + cur(0) + "\n\n")
	b.WriteString(lbl(1, "Env (KEY=VAL per line)") + "\n  " + strings.ReplaceAll(f.env, "\n", "\n  ") + cur(1) + "\n\n")
	b.WriteString(lbl(2, "Context (text/JSON)") + "\n  " + strings.ReplaceAll(f.context, "\n", "\n  ") + cur(2) + "\n")
	return b.String()
}

func (a *App) updateProviders(m tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch m.String() {
	case "j", "down":
		if a.provIdx < len(a.provNames)-1 {
			a.provIdx++
		}
	case "k", "up":
		if a.provIdx > 0 {
			a.provIdx--
		}
	case "e", "enter":
		a.provKeyBuf = ""
		a.mode = viewProviderForm
	case "d":
		name := a.provNames[a.provIdx]
		a.confirmDelete = name
		a.confirmDeleteKind = "provider"
	}
	return a, nil
}

func (a *App) viewProviders() string {
	var b strings.Builder
	b.WriteString(stDim.Render(fmt.Sprintf("  %-14s %-16s %s", "PROVIDER", "STATUS", "UPDATED")) + "\n")
	for i, name := range a.provNames {
		p, ok := a.providers[name]
		status := "unset"
		updated := "-"
		if ok && p.APIKey != "" {
			status = "configured"
			updated = p.UpdatedAt.UTC().Format("2006-01-02 15:04")
		}
		line := fmt.Sprintf("  %-14s %-16s %s", name, status, updated)
		if i == a.provIdx {
			b.WriteString(stSelected.Width(a.width).Render(line))
		} else {
			if ok && p.APIKey != "" {
				b.WriteString(fmt.Sprintf("  %-14s %s %s", name, stGood.Render(fmt.Sprintf("%-16s", status)), updated))
			} else {
				b.WriteString(stDim.Render(line))
			}
		}
		b.WriteByte('\n')
	}
	return b.String()
}

func (a *App) updateProviderForm(m tea.KeyMsg) (tea.Model, tea.Cmd) {
	name := a.provNames[a.provIdx]
	switch m.String() {
	case "esc":
		a.provKeyBuf = ""
		a.mode = viewProviders
	case "enter":
		key := strings.TrimSpace(a.provKeyBuf)
		a.provKeyBuf = ""
		a.mode = viewProviders
		if key == "" {
			return a, nil
		}
		return a, func() tea.Msg {
			if err := a.store.SetProviderKey(name, key); err != nil {
				return opDoneMsg{err: err}
			}
			return opDoneMsg{msg: "updated " + name}
		}
	case "backspace":
		if len(a.provKeyBuf) > 0 {
			r := []rune(a.provKeyBuf)
			a.provKeyBuf = string(r[:len(r)-1])
		}
	default:
		if m.Type == tea.KeyRunes {
			chunk := strings.TrimSpace(string(m.Runes))
			a.provKeyBuf += chunk
		}
	}
	return a, nil
}

func (a *App) viewProviderForm() string {
	name := a.provNames[a.provIdx]
	masked := strings.Repeat("*", len(a.provKeyBuf))
	return "\n  " + stFocus.Render("API Key for "+name) + "\n\n  > " + masked + "█\n"
}
