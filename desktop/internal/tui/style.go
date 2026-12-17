package tui

import (
	"strings"

	"github.com/charmbracelet/lipgloss"
)

var (
	colAccent = lipgloss.AdaptiveColor{Light: "#1D4ED8", Dark: "#89B4FA"}
	colDim    = lipgloss.AdaptiveColor{Light: "#767676", Dark: "#6C7086"}
	colGreen  = lipgloss.AdaptiveColor{Light: "#1A7F37", Dark: "#A6E3A1"}
	colYellow = lipgloss.AdaptiveColor{Light: "#9A6700", Dark: "#F9E2AF"}
	colRed    = lipgloss.AdaptiveColor{Light: "#B42318", Dark: "#F38BA8"}
	colBorder = lipgloss.AdaptiveColor{Light: "#8C8C8C", Dark: "#45475A"}

	stTitle    = lipgloss.NewStyle().Bold(true).Foreground(colAccent)
	stDim      = lipgloss.NewStyle().Foreground(colDim)
	stGreen    = lipgloss.NewStyle().Foreground(colGreen)
	stYellow   = lipgloss.NewStyle().Foreground(colYellow)
	stRed      = lipgloss.NewStyle().Foreground(colRed)
	stBold     = lipgloss.NewStyle().Bold(true)
	stCode     = lipgloss.NewStyle().Bold(true).Foreground(colAccent)
	stSel      = lipgloss.NewStyle().Reverse(true)
	stBox      = lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(colBorder).Padding(0, 1)
	stBoxFocus = lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(colAccent).Padding(0, 1)
)

// padRight 把 s（可含 ANSI 转义）补空格到可见宽度 w。
func padRight(s string, w int) string {
	if n := lipgloss.Width(s); n < w {
		return s + strings.Repeat(" ", w-n)
	}
	return s
}

// clip 把 s 截断到可见宽度 w（忽略其中的 ANSI 转义）。
func clip(s string, w int) string {
	if w <= 0 || lipgloss.Width(s) <= w {
		return s
	}
	return lipgloss.NewStyle().MaxWidth(w).Render(s)
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}
