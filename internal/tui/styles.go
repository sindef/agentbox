package tui

import "github.com/charmbracelet/lipgloss"

var (
	colBorder  = lipgloss.Color("240")
	colFocus   = lipgloss.Color("81")
	colDim     = lipgloss.Color("244")
	colGood    = lipgloss.Color("78")
	colWarn    = lipgloss.Color("221")
	colErr     = lipgloss.Color("203")
	colTool    = lipgloss.Color("117")
	colNudge   = lipgloss.Color("213")

	stTabActive   = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("15")).Background(lipgloss.Color("31")).Padding(0, 1)
	stTabInactive = lipgloss.NewStyle().Foreground(colDim).Padding(0, 1)
	stHeaderBar   = lipgloss.NewStyle().BorderStyle(lipgloss.NormalBorder()).BorderBottom(true).BorderForeground(colBorder)
	stFooter      = lipgloss.NewStyle().Foreground(colDim)
	stSelected    = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("15")).Background(lipgloss.Color("237"))
	stDim         = lipgloss.NewStyle().Foreground(colDim)
	stErr         = lipgloss.NewStyle().Foreground(colErr)
	stGood        = lipgloss.NewStyle().Foreground(colGood)
	stWarn        = lipgloss.NewStyle().Foreground(colWarn)
	stTool        = lipgloss.NewStyle().Foreground(colTool)
	stNudge       = lipgloss.NewStyle().Foreground(colNudge)
	stFocus       = lipgloss.NewStyle().Foreground(colFocus).Bold(true)
	stBox         = lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(colFocus).Padding(1, 2)
)

func statusStyle(status string) lipgloss.Style {
	switch status {
	case "running":
		return stGood
	case "sleeping":
		return stWarn
	case "paused":
		return stTool
	case "done":
		return lipgloss.NewStyle().Foreground(lipgloss.Color("114"))
	case "error":
		return stErr
	default:
		return stDim
	}
}
