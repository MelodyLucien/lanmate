package tui

import (
	"context"
	"errors"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/MelodyLucien/lanmate/internal/discovery"
	"github.com/MelodyLucien/lanmate/internal/pairing"
)

// PickDevice 用一个内嵌列表让用户从多台设备中选择。Ctrl+C / esc 返回 context.Canceled。
func PickDevice(ctx context.Context, devs []discovery.Device, store *pairing.Store) (discovery.Device, error) {
	if len(devs) == 0 {
		return discovery.Device{}, errors.New("没有发现设备")
	}
	if len(devs) == 1 {
		return devs[0], nil
	}
	pm := newPickModel(devs, store)
	p := tea.NewProgram(pm, tea.WithContext(ctx))
	if _, err := p.Run(); err != nil {
		return discovery.Device{}, err
	}
	if pm.choice < 0 {
		return discovery.Device{}, context.Canceled
	}
	return devs[pm.choice], nil
}

type pickModel struct {
	devs   []discovery.Device
	paired []bool
	sel    int
	choice int
}

func newPickModel(devs []discovery.Device, store *pairing.Store) *pickModel {
	paired := make([]bool, len(devs))
	for i := range devs {
		paired[i] = store.IsPaired(devs[i].ID)
	}
	return &pickModel{devs: devs, paired: paired, choice: -1}
}

func (m *pickModel) Init() tea.Cmd { return nil }

func (m *pickModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	k, ok := msg.(tea.KeyMsg)
	if !ok {
		return m, nil
	}
	switch k.String() {
	case "up", "k":
		if m.sel > 0 {
			m.sel--
		}
	case "down", "j":
		if m.sel < len(m.devs)-1 {
			m.sel++
		}
	case "enter":
		m.choice = m.sel
		return m, tea.Quit
	case "esc", "ctrl+c", "q":
		m.choice = -1
		return m, tea.Quit
	}
	return m, nil
}

func (m *pickModel) View() string {
	var b strings.Builder
	b.WriteString(stTitle.Render("发现多台设备，请选择：") + "\n\n")
	for i, d := range m.devs {
		status := stYellow.Render("未配对")
		if m.paired[i] {
			status = stGreen.Render("已配对")
		}
		line := "  " + padRight(d.Name, 28) + padRight(d.DisplayAddr(), 26) + status
		if i == m.sel {
			line = stSel.Render(clip("▸ "+line[2:], 70))
		}
		b.WriteString(line + "\n")
	}
	b.WriteString("\n" + stDim.Render("↑/↓ 选择  enter 确认  ctrl+c 取消"))
	return lipgloss.NewStyle().Margin(1, 2).Render(b.String())
}
