package tui

import (
	"context"
	"errors"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/MelodyLucien/lanmate/internal/client"
)

// clipState 是剪贴板同步界面及其后台任务。同步拥有自己的一条 SSH 连接，
// 离开界面后仍在后台运行，直到用户停止或程序退出。
type clipState struct {
	conn        *client.Conn
	sync        *client.Sync
	cancel      context.CancelFunc
	deviceID    string
	deviceName  string
	tool        string // 本机剪贴板工具
	unavailable string // 本机没有可用剪贴板工具时的原因
	starting    bool
	events      []client.Event
}

type (
	syncStartedMsg struct {
		sync *client.Sync
		tool string
		err  error
	}
	syncEventMsg struct{ e client.Event }
	syncEndedMsg struct{ err error }
)

func isClipMsg(msg tea.Msg) bool {
	switch msg.(type) {
	case syncStartedMsg, syncEventMsg, syncEndedMsg:
		return true
	}
	return false
}

func (c *clipState) syncing(deviceID string) bool {
	return c.cancel != nil && c.deviceID != "" && c.deviceID == deviceID
}

// startSync 把当前连接交给剪贴板同步（连接归同步所有，之后连接到该设备的
// 其他操作会重新建连），并打开 lanmate-clipboard 通道。
func (m *model) startSync() tea.Cmd {
	if m.clip.syncing(m.connDev.ID) {
		return nil
	}
	m.stopSync()
	m.clip.conn, m.clip.deviceID, m.clip.deviceName = m.conn, m.connDev.ID, m.connDev.Name
	m.conn = nil
	m.clip.unavailable = ""
	m.clip.events = nil
	local, err := client.DetectClipboard()
	if err != nil {
		m.clip.conn.Close()
		m.clip.conn = nil
		m.clip.deviceID = ""
		m.clip.unavailable = err.Error()
		return nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	m.clip.cancel = cancel
	m.clip.starting = true
	conn := m.clip.conn
	program := m.program
	name := m.store.LocalName()
	return func() tea.Msg {
		cc, err := conn.OpenClipboard()
		if err != nil {
			cancel()
			return syncStartedMsg{err: err}
		}
		sync := client.NewSync(cc, local, client.SyncOptions{
			Interval: time.Second,
			Name:     name,
			Events:   func(e client.Event) { program.Send(syncEventMsg{e}) },
		})
		go func() {
			err := sync.Run(ctx)
			program.Send(syncEndedMsg{err: err})
		}()
		return syncStartedMsg{sync: sync, tool: local.Kind()}
	}
}

func (m *model) stopSync() {
	if m.clip.cancel != nil {
		m.clip.cancel()
		m.clip.cancel = nil
	}
	m.clip.sync = nil
	m.clip.starting = false
	if m.clip.conn != nil {
		m.clip.conn.Close()
		m.clip.conn = nil
	}
	m.clip.deviceID = ""
}

func (m *model) updateClipboard(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch x := msg.(type) {
	case syncStartedMsg:
		m.clip.starting = false
		if x.err != nil {
			m.notice = "无法建立剪贴板同步：" + x.err.Error()
			m.stopSync()
			return m, nil
		}
		m.clip.sync, m.clip.tool = x.sync, x.tool
		m.notice = ""
	case syncEventMsg:
		if x.e.Kind == "error" || x.e.Kind == "info" {
			m.notice = x.e.Text
		}
		if m.mode != modeClipboard && (x.e.Kind == "received" || x.e.Kind == "ack") {
			m.notice = x.e.Text
		}
		m.clip.events = append(m.clip.events, x.e)
		if len(m.clip.events) > 200 {
			m.clip.events = m.clip.events[100:]
		}
	case syncEndedMsg:
		if errors.Is(x.err, context.Canceled) {
			m.notice = "剪贴板同步已停止"
		} else if x.err != nil {
			m.notice = "剪贴板同步已断开：" + x.err.Error()
		} else {
			m.notice = "剪贴板同步已断开"
		}
		m.clip.sync = nil
		m.clip.cancel = nil
		m.clip.starting = false
		if m.clip.conn != nil {
			m.clip.conn.Close()
			m.clip.conn = nil
		}
		m.clip.deviceID = ""
	}
	return m, nil
}

func (m *model) clipboardKey(k tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch k.String() {
	case "s":
		if m.clip.sync != nil {
			if err := m.clip.sync.SendNow(); err != nil {
				m.notice = err.Error()
			}
		}
	case "t":
		if m.clip.cancel != nil {
			m.stopSync()
			m.notice = "剪贴板同步已停止"
		} else {
			return m, m.startSync()
		}
	case "q", "esc":
		m.mode = modeDevices
		m.notice = ""
	}
	return m, nil
}

func (m *model) viewClipboard() string {
	var b strings.Builder
	b.WriteString(m.header() + "\n")
	b.WriteString(stTitle.Render(" 剪贴板同步") + stDim.Render(" · "+m.connDev.Name) + "\n\n")

	status := ""
	switch {
	case m.clip.unavailable != "":
		status = stRed.Render("● 无法同步：") + m.clip.unavailable
	case m.clip.starting:
		status = m.spinner.View() + " 正在建立同步…"
	case m.clip.cancel == nil:
		status = stYellow.Render("● 同步未运行")
	default:
		status = stGreen.Render("● 双向同步中") + stDim.Render("（本机剪贴板工具："+m.clip.tool+"；离开本界面后继续运行）")
	}
	b.WriteString(status + "\n\n")

	if m.clip.unavailable != "" {
		b.WriteString(stDim.Render("  说明：电脑端通过 xclip / xsel（X11）或 wl-clipboard（Wayland）读写剪贴板。") + "\n\n")
	}
	b.WriteString(stDim.Render("  手机 → 电脑：需要在手机上开启 LanMate 的无障碍服务（与 KDE Connect 相同的方案），") + "\n")
	b.WriteString(stDim.Render("              或者使用手机 App 里的「发送剪贴板」按钮。") + "\n")
	b.WriteString(stDim.Render("  电脑 → 手机：本机复制后会自动推送，手机端以通知提示（部分机型可直接写入）。") + "\n\n")

	h := m.h - 14
	if h < 3 {
		h = 3
	}
	events := m.clip.events
	if len(events) > h {
		events = events[len(events)-h:]
	}
	if len(events) == 0 {
		b.WriteString(stDim.Render("  暂无事件。在本机复制一段文字试试。") + "\n")
	}
	for _, e := range events {
		style := stDim
		switch e.Kind {
		case "sent", "received":
			style = stGreen
		case "ack":
			style = stYellow
		case "error":
			style = stRed
		}
		b.WriteString("  " + style.Render(e.At.Format("15:04:05")+"  "+e.Text) + "\n")
	}
	// 把帮助固定在底部
	for strings.Count(b.String(), "\n") < m.h-3 {
		b.WriteString("\n")
	}
	if m.clip.cancel != nil {
		b.WriteString(stDim.Render(" s 立即发送本机剪贴板  t 停止同步  q 返回设备列表（同步继续）  ctrl+c 退出") + "\n")
	} else {
		b.WriteString(stDim.Render(" t 启动同步  q 返回设备列表  ctrl+c 退出") + "\n")
	}
	b.WriteString(" " + clip(m.notice, maxInt(m.w-2, 1)) + "\n")
	return b.String()
}
