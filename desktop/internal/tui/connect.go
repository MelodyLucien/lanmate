package tui

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/MelodyLucien/lanmate/internal/client"
	"github.com/MelodyLucien/lanmate/internal/discovery"
	"github.com/MelodyLucien/lanmate/internal/pairing"
)

// startConnect 在后台连接设备。未配对的设备会自动进入配对码流程。
func (m *model) startConnect(dev discovery.Device, act action) tea.Cmd {
	m.closeConn()
	m.stopSync()
	ctx, cancel := context.WithCancel(context.Background())
	m.connecting = true
	m.cancelConn = cancel
	m.connectAddr = dev.DisplayAddr()
	m.notice = ""
	m.confirmForget = false
	m.mode = modeDevices
	store := m.store
	program := m.program
	return func() tea.Msg {
		c, err := client.Dial(ctx, client.Options{
			Store:  store,
			Device: dev,
			Pair:   true,
			PromptCode: func(ctx context.Context, p client.CodePrompt) (string, error) {
				return m.promptCode(ctx, p)
			},
			Notify: func(s string) { program.Send(statusMsg(s)) },
		})
		warning := store.TakeWarning()
		if err != nil {
			return connectedMsg{action: act, err: err}
		}
		return connectedMsg{conn: c, action: act, warning: warning}
	}
}

// promptCode 在 SSH 握手协程里被调用：把手机的配对询问交给界面，等用户输入。
func (m *model) promptCode(ctx context.Context, p client.CodePrompt) (string, error) {
	reply := make(chan codeReply, 1)
	m.program.Send(needCodeMsg{prompt: p})
	select {
	case r := <-reply:
		return r.code, r.err
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

func (m *model) cancelConnect() {
	if m.cancelConn != nil {
		m.cancelConn()
	}
	m.connecting = false
}

func (m *model) closeConn() {
	if m.conn != nil {
		m.conn.Close()
		m.conn = nil
		m.connDev = pairing.Device{}
	}
}

func (m *model) onConnected(msg connectedMsg) (tea.Model, tea.Cmd) {
	m.connecting = false
	m.cancelConn = nil
	if msg.err != nil {
		m.mode = modeDevices
		if errors.Is(msg.err, context.Canceled) {
			m.notice = "已取消"
		} else {
			m.notice = "连接失败：" + msg.err.Error()
		}
		return m, nil
	}
	m.conn, m.connDev = msg.conn, msg.conn.Device()
	switch {
	case msg.conn.IsNewPairing():
		m.notice = "配对成功：" + m.connDev.Name
	case msg.warning != "":
		m.notice = "注意：" + msg.warning
	default:
		m.notice = ""
	}
	if msg.conn.IsNewPairing() && msg.warning != "" {
		m.notice += "（" + msg.warning + "）"
	}
	m.syncSelection()
	switch msg.action {
	case actShell:
		return m, m.runShell()
	case actFiles:
		m.mode = modeFiles
		m.files = newFilesState()
		return m, tea.Batch(m.loadRemote(""), m.loadLocal("."))
	case actClipboard:
		m.mode = modeClipboard
		m.clip.events = nil
		m.clip.unavailable = ""
		return m, m.startSync()
	}
	return m, nil
}

// shellExec 让 bubbletea 释放终端期间，在进程内直接跑交互式 shell。
type shellExec struct {
	ctx    context.Context
	conn   *client.Conn
	in     io.Reader
	out    io.Writer
	status *client.ExitStatus
}

func (s *shellExec) SetStdin(r io.Reader)  { s.in = r }
func (s *shellExec) SetStdout(w io.Writer) { s.out = w }
func (s *shellExec) SetStderr(io.Writer)   {}

func (s *shellExec) Run() error {
	in, ok := s.in.(*os.File)
	if !ok {
		return errors.New("当前终端不支持交互式 shell")
	}
	status, err := client.RunShell(s.ctx, s.conn, in, s.out, io.Discard, "")
	s.status = status
	return err
}

func (m *model) runShell() tea.Cmd {
	ex := &shellExec{ctx: m.rootCtx, conn: m.conn}
	return tea.Exec(ex, func(err error) tea.Msg {
		return shellDoneMsg{err: err, status: ex.status}
	})
}

func (m *model) onShellDone(msg shellDoneMsg) (tea.Model, tea.Cmd) {
	switch {
	case msg.err != nil:
		m.notice = "shell 异常结束：" + msg.err.Error()
	case msg.status != nil && msg.status.Code != 0:
		m.notice = fmt.Sprintf("shell 已退出（%s）", msg.status)
	default:
		m.notice = "shell 已退出"
	}
	return m, nil
}
