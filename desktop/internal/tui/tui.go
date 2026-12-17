// Package tui 是 lanmate 的终端界面（bubbletea）：设备列表 + 状态栏、配对、
// 文件浏览器和剪贴板同步。
package tui

import (
	"context"
	"errors"
	"fmt"
	"net"
	"sort"
	"strconv"
	"strings"

	"github.com/charmbracelet/bubbles/spinner"
	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/MelodyLucien/lanmate/internal/client"
	"github.com/MelodyLucien/lanmate/internal/discovery"
	"github.com/MelodyLucien/lanmate/internal/pairing"
)

// Options 配置 TUI。
type Options struct {
	Store  *pairing.Store
	Manual []discovery.Device // 预置的手动目标（lanmate connect <ip>）
}

// Run 启动 TUI，直到用户退出。
func Run(ctx context.Context, opt Options) error {
	m := newModel(ctx, opt)
	p := tea.NewProgram(m, tea.WithAltScreen())
	m.program = p
	defer m.shutdown()
	_, err := p.Run()
	return err
}

type mode int

const (
	modeDevices   mode = iota // 设备列表
	modeManual                // 手动输入地址
	modePairing               // 输入配对码
	modeFiles                 // 文件浏览器
	modeClipboard             // 剪贴板同步
)

type action int

const (
	actShell action = iota
	actFiles
	actClipboard
)

// entry 是设备列表里的一行。
type entry struct {
	dev    discovery.Device
	paired bool
	online bool // false：已配对但当前没有被 mDNS 发现
	key    string
}

type model struct {
	program *tea.Program
	store   *pairing.Store
	rootCtx context.Context
	sc      *discovery.Scanner
	scanCtx context.CancelFunc
	manual  []discovery.Device

	w, h    int
	mode    mode
	cursor  int
	selKey  string
	notice  string
	spinner spinner.Model
	input   textinput.Model

	connecting    bool
	cancelConn    context.CancelFunc
	connectAddr   string
	pending       action
	codeReply     chan codeReply // 等待用户输入配对码时非空
	pairName      string
	confirmForget bool

	conn    *client.Conn
	connDev pairing.Device

	files filesState
	clip  clipState
}

func newModel(ctx context.Context, opt Options) *model {
	sp := spinner.New(spinner.WithSpinner(spinner.Dot), spinner.WithStyle(stDim))
	ti := textinput.New()
	ti.CharLimit = 128
	ti.Cursor.Style = lipgloss.NewStyle().Foreground(colAccent)
	return &model{
		rootCtx: ctx,
		store:   opt.Store,
		manual:  opt.Manual,
		mode:    modeDevices,
		spinner: sp,
		input:   ti,
	}
}

func (m *model) Init() tea.Cmd {
	m.startScanner()
	return m.spinner.Tick
}

func (m *model) shutdown() {
	if m.sc != nil {
		m.sc.Stop()
	}
	m.stopSync()
	if m.conn != nil {
		m.conn.Close()
	}
}

// startScanner （重新）启动 mDNS 扫描，并把列表变化转成消息。
func (m *model) startScanner() {
	if m.sc != nil {
		m.sc.Stop()
	}
	ctx, cancel := context.WithCancel(m.rootCtx)
	m.scanCtx = cancel
	m.sc = discovery.NewScanner()
	m.sc.Start(ctx)
	changes := m.sc.Changes()
	go func() {
		for {
			select {
			case <-changes:
				m.program.Send(scannerChangedMsg{})
			case <-ctx.Done():
				return
			}
		}
	}()
}

// entries 汇总设备列表：在线的（mDNS 发现 + 手动）在前，离线的已配对设备在后。
func (m *model) entries() []entry {
	var online, offline []entry
	seen := map[string]bool{}
	for _, d := range m.sc.List() {
		online = append(online, entry{dev: d, paired: m.store.IsPaired(d.ID), online: true, key: entryKey(d)})
		if d.ID != "" {
			seen[d.ID] = true
		}
	}
	for _, d := range m.manual {
		paired := m.store.IsPaired(d.ID)
		if !paired && len(d.Addrs) > 0 {
			_, paired = m.store.FindByHost(d.Addrs[0])
		}
		if paired { // 这个地址上配对过的设备按 ID 归并，避免重复一行
			if dev, ok := m.store.FindByHost(d.Addrs[0]); ok && seen[dev.ID] {
				continue
			}
		}
		online = append(online, entry{dev: d, paired: paired, online: true, key: entryKey(d)})
	}
	for _, d := range m.store.List() {
		if seen[d.ID] {
			continue
		}
		offline = append(offline, entry{dev: storedDevice(d), paired: true, key: entryKey(storedDevice(d))})
	}
	sortEntries(online)
	sortEntries(offline)
	return append(online, offline...)
}

func sortEntries(es []entry) {
	sort.SliceStable(es, func(i, j int) bool {
		if es[i].dev.Name != es[j].dev.Name {
			return es[i].dev.Name < es[j].dev.Name
		}
		return es[i].dev.Addr() < es[j].dev.Addr()
	})
}

func entryKey(d discovery.Device) string {
	if d.ID != "" && d.Source != discovery.SourceManual {
		return "id:" + d.ID
	}
	return "addr:" + string(d.Source) + ":" + d.Addr()
}

// storedDevice 把配对记录里保存的地址转成可连接的目标。
func storedDevice(d pairing.Device) discovery.Device {
	host, port := splitHostPort(d.Addr)
	dev := discovery.Device{ID: d.ID, Name: d.Name, Addrs: []string{host}, Port: port, Source: discovery.SourceStored}
	if dev.Name == "" {
		dev.Name = host
	}
	return dev
}

func splitHostPort(addr string) (string, int) {
	host, portS, err := net.SplitHostPort(addr)
	if err != nil {
		return addr, discovery.DefaultPort
	}
	port, err := strconv.Atoi(portS)
	if err != nil || port <= 0 {
		port = discovery.DefaultPort
	}
	return host, port
}

func (m *model) index(entries []entry) int {
	if len(entries) == 0 {
		return -1
	}
	i := m.cursor
	if i < 0 || i >= len(entries) {
		i = len(entries) - 1
	}
	return i
}

// syncSelection 在列表变化后让光标尽量停在同一台设备上。
func (m *model) syncSelection() {
	entries := m.entries()
	idx := -1
	for i, e := range entries {
		if e.key == m.selKey {
			idx = i
			break
		}
	}
	if idx < 0 {
		idx = m.cursor
		if idx >= len(entries) {
			idx = len(entries) - 1
		}
	}
	if idx < 0 {
		idx = 0
	}
	m.cursor = idx
	if i := m.index(entries); i >= 0 {
		m.selKey = entries[i].key
	}
}

func (m *model) move(delta int) {
	entries := m.entries()
	i := m.index(entries) + delta
	if i < 0 {
		i = 0
	}
	if i >= len(entries) {
		i = len(entries) - 1
	}
	m.cursor = maxInt(i, 0)
	if i >= 0 && i < len(entries) {
		m.selKey = entries[i].key
	}
}

func (m *model) selected() (entry, bool) {
	entries := m.entries()
	i := m.index(entries)
	if i < 0 {
		return entry{}, false
	}
	return entries[i], true
}

// ---- 消息 ----

type (
	scannerChangedMsg struct{}
	statusMsg         string
	needCodeMsg       struct {
		prompt client.CodePrompt
	}
	connectedMsg struct {
		conn    *client.Conn
		action  action
		err     error
		warning string
	}
	shellDoneMsg struct {
		err    error
		status *client.ExitStatus
	}
)

type codeReply struct {
	code string
	err  error
}

func (m *model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch x := msg.(type) {
	case tea.WindowSizeMsg:
		m.w, m.h = x.Width, x.Height
		return m, nil
	case spinner.TickMsg:
		var cmd tea.Cmd
		m.spinner, cmd = m.spinner.Update(x)
		return m, cmd
	case tea.KeyMsg:
		return m.handleKey(x)
	case scannerChangedMsg:
		m.syncSelection()
		return m, nil
	case statusMsg:
		m.notice = string(x)
		return m, nil
	case needCodeMsg:
		m.mode = modePairing
		m.pairName = x.prompt.DeviceName()
		m.input.Reset()
		m.input.Prompt = "配对码 "
		m.input.Placeholder = "6 位数字"
		return m, m.input.Focus()
	case connectedMsg:
		return m.onConnected(x)
	case shellDoneMsg:
		return m.onShellDone(x)
	}
	var cmd tea.Cmd
	if isFilesMsg(msg) {
		return m.updateFiles(msg)
	}
	if isClipMsg(msg) {
		return m.updateClipboard(msg)
	}
	// 其余消息（如光标闪烁）交给输入框
	if m.mode == modeManual || m.mode == modePairing {
		m.input, cmd = m.input.Update(msg)
	}
	return m, cmd
}

func (m *model) handleKey(k tea.KeyMsg) (tea.Model, tea.Cmd) {
	// Ctrl+C 在任何界面下优先中断进行中的操作
	if k.Type == tea.KeyCtrlC {
		switch {
		case m.connecting:
			m.cancelConnect()
			return m, nil
		case m.mode == modePairing:
			return m.cancelPairing()
		case m.mode == modeManual:
			m.mode = modeDevices
			m.notice = "已取消"
			return m, nil
		case m.mode == modeFiles:
			return m.filesKey(k)
		case m.mode == modeClipboard:
			m.shutdown()
			return m, tea.Quit
		default:
			return m, tea.Quit
		}
	}
	switch m.mode {
	case modeManual, modePairing:
		return m.handleInputKey(k)
	case modeFiles:
		return m.filesKey(k)
	case modeClipboard:
		return m.clipboardKey(k)
	}
	return m.devicesKey(k)
}

func (m *model) devicesKey(k tea.KeyMsg) (tea.Model, tea.Cmd) {
	if m.confirmForget {
		switch k.String() {
		case "y", "Y":
			e, ok := m.selected()
			m.confirmForget = false
			if !ok {
				return m, nil
			}
			if m.clip.syncing(e.dev.ID) {
				m.stopSync()
			}
			if m.connDev.ID == e.dev.ID {
				m.closeConn()
			}
			if err := m.store.Forget(e.dev.ID); err != nil {
				m.notice = "忘记设备失败：" + err.Error()
			} else {
				m.notice = "已忘记「" + e.dev.Name + "」。注意：手机端仍信任本机，如需彻底解除请在手机 App 的已配对设备中撤销。"
			}
			m.manual = removeManual(m.manual, e.key)
			return m, nil
		case "n", "N", "esc":
			m.confirmForget = false
			return m, nil
		}
		return m, nil
	}
	if m.connecting {
		// 连接进行中：只响应中断
		return m, nil
	}
	switch k.String() {
	case "up", "k":
		m.move(-1)
	case "down", "j":
		m.move(1)
	case "enter":
		if e, ok := m.selected(); ok {
			return m, m.startConnect(e.dev, actShell)
		}
	case "f":
		if e, ok := m.selected(); ok {
			return m, m.startConnect(e.dev, actFiles)
		}
	case "b":
		if e, ok := m.selected(); ok {
			return m, m.startConnect(e.dev, actClipboard)
		}
	case "x":
		if e, ok := m.selected(); ok && e.paired {
			m.confirmForget = true
			m.notice = ""
		}
	case "c":
		m.mode = modeManual
		m.input.Reset()
		m.input.Prompt = "IP[:端口] "
		m.input.Placeholder = "例如 192.168.1.23 或 192.168.1.23:4422"
		return m, m.input.Focus()
	case "r":
		m.startScanner()
		m.notice = "正在重新扫描…"
	case "q":
		return m, tea.Quit
	}
	return m, nil
}

// handleInputKey 处理两个输入界面（手动地址、配对码）的按键。
func (m *model) handleInputKey(k tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch k.String() {
	case "esc":
		if m.mode == modePairing {
			return m.cancelPairing()
		}
		m.mode = modeDevices
		m.notice = "已取消"
		return m, nil
	case "enter":
		value := strings.TrimSpace(m.input.Value())
		if m.mode == modePairing {
			return m.submitCode(value)
		}
		return m.submitManual(value)
	}
	if m.mode == modePairing && k.Type == tea.KeyRunes {
		for _, r := range k.Runes {
			if r < '0' || r > '9' {
				return m, nil
			}
		}
	}
	var cmd tea.Cmd
	m.input, cmd = m.input.Update(k)
	return m, cmd
}

func (m *model) submitManual(value string) (tea.Model, tea.Cmd) {
	dev, err := discovery.ParseTarget(value)
	if err != nil {
		m.notice = err.Error()
		return m, nil
	}
	m.manual = append(m.manual, dev)
	m.mode = modeDevices
	m.cursor = 0
	m.notice = "已添加 " + value + "，回车即可连接"
	// 选中刚添加的条目
	for i, e := range m.entries() {
		if e.key == entryKey(dev) {
			m.cursor, m.selKey = i, e.key
		}
	}
	return m, nil
}

func (m *model) submitCode(value string) (tea.Model, tea.Cmd) {
	if len(value) != 6 {
		m.notice = "配对码是 6 位数字"
		return m, nil
	}
	r := m.codeReply
	m.codeReply = nil
	m.input.Blur()
	m.connecting = true
	m.notice = ""
	if r != nil {
		r <- codeReply{code: value}
	}
	return m, nil
}

func (m *model) cancelPairing() (tea.Model, tea.Cmd) {
	r := m.codeReply
	m.codeReply = nil
	m.input.Blur()
	m.mode = modeDevices
	m.notice = "已取消配对"
	if r != nil {
		r <- codeReply{err: errors.New("用户取消配对")}
	}
	return m, nil
}

func removeManual(list []discovery.Device, key string) []discovery.Device {
	out := list[:0:0]
	for _, d := range list {
		if entryKey(d) != key {
			out = append(out, d)
		}
	}
	return out
}

// ---- 视图 ----

func (m *model) View() string {
	switch m.mode {
	case modeManual:
		return m.viewManual()
	case modePairing:
		return m.viewPairing()
	case modeFiles:
		return m.viewFiles()
	case modeClipboard:
		return m.viewClipboard()
	}
	return m.viewDevices()
}

func (m *model) header() string {
	left := stTitle.Render(" LanMate ") + stDim.Render("· 手机-电脑局域网互联")
	right := m.spinner.View() + " 正在扫描 _lanmate._tcp"
	if m.connecting {
		right = m.spinner.View() + " 正在连接 " + m.connectAddr + " …"
	}
	if err := m.sc.Err(); err != nil && !m.connecting {
		right = stRed.Render("⚠ mDNS 发现不可用") + stDim.Render("（按 c 手动输入 IP）")
	}
	gap := m.w - lipgloss.Width(left) - lipgloss.Width(right) - 1
	if gap < 1 {
		gap = 1
	}
	return left + strings.Repeat(" ", gap) + right
}

func (m *model) viewDevices() string {
	var b strings.Builder
	b.WriteString(m.header() + "\n\n")
	entries := m.entries()
	nameW, addrW := 10, 18
	for _, e := range entries {
		nameW = maxInt(nameW, lipgloss.Width(e.dev.Name))
		addrW = maxInt(addrW, lipgloss.Width(addrText(e.dev)))
	}
	avail := m.w - 2 - 22 // 行首标记 + 状态列
	if avail < 20 {
		avail = 20
	}
	if nameW > avail/2 {
		nameW = avail / 2
	}
	if addrW > avail-nameW {
		addrW = avail - nameW
	}
	if addrW < 8 {
		addrW = 8
	}
	maxRows := m.h - 6
	if maxRows < 1 {
		maxRows = 1
	}
	shown := 0
	prevOnline := true
	for i, e := range entries {
		if !e.online && prevOnline {
			if shown+1 >= maxRows {
				break
			}
			b.WriteString(stDim.Render("  ── 已配对，当前未发现 ──") + "\n")
			shown++
		}
		prevOnline = e.online
		if shown >= maxRows {
			b.WriteString(stDim.Render(fmt.Sprintf("  …还有 %d 项（放大窗口查看）", len(entries)-i)) + "\n")
			break
		}
		b.WriteString(m.deviceLine(i, e, nameW, addrW))
		shown++
	}
	if len(entries) == 0 {
		if err := m.sc.Err(); err != nil {
			b.WriteString(stRed.Render("  无法扫描：") + wrapText(err.Error(), m.w-2) + "\n")
			b.WriteString(stDim.Render("  可以按 c 手动输入手机 IP 连接。") + "\n\n")
		} else {
			b.WriteString("  还没有发现设备。\n")
			b.WriteString(stDim.Render("  · 确认手机端 LanMate 已打开并显示“运行中”") + "\n")
			b.WriteString(stDim.Render("  · 确认手机和电脑连的是同一个 Wi-Fi / 局域网") + "\n")
			b.WriteString(stDim.Render("  · 路由器若开启了“AP 隔离”，mDNS 会被拦截：按 c 输入手机 IP 直连") + "\n")
		}
	}
	// 把帮助行固定在底部
	used := strings.Count(b.String(), "\n")
	for used < m.h-4 {
		b.WriteString("\n")
		used++
	}
	if m.confirmForget {
		b.WriteString(stRed.Render("  确认忘记这台设备（删除本机配对记录）？y 确认 / n 取消") + "\n")
	} else {
		b.WriteString(stDim.Render(clip("  ↑/↓ 选择  enter 连接并打开终端  f 文件  b 剪贴板  x 忘记  c 手动输入 IP  r 重新扫描  q 退出", maxInt(m.w-1, 1))) + "\n")
	}
	b.WriteString(m.statusLine() + "\n")
	return b.String()
}

func addrText(d discovery.Device) string {
	s := d.DisplayAddr()
	switch d.Source {
	case discovery.SourceManual:
		s += " 手动"
	case discovery.SourceStored:
		s += " 记录的地址"
	}
	return s
}

func (m *model) deviceLine(i int, e entry, nameW, addrW int) string {
	mark := "  "
	if i == m.cursor {
		mark = stBold.Render("▸ ")
	}
	name := clip(e.dev.Name, nameW)
	if e.online && e.key == m.selKey {
		name = stBold.Render(name)
	}
	status := stYellow.Render("未配对")
	if e.paired {
		status = stGreen.Render("已配对")
	}
	if e.paired && !e.online {
		status = stDim.Render("已配对")
	}
	if !e.online {
		name = stDim.Render(name)
	}
	line := mark + padRight(name, nameW) + padRight(clip(addrText(e.dev), addrW), addrW) + " " + status
	if m.clip.syncing(e.dev.ID) {
		line += " " + stGreen.Render("⧉同步中")
	}
	if i == m.cursor {
		return stSel.Render(clip(line, maxInt(m.w-1, 1))) + "\n"
	}
	return line + "\n"
}

func (m *model) statusLine() string {
	if m.confirmForget {
		return ""
	}
	if m.notice != "" {
		return " " + clip(m.notice, maxInt(m.w-2, 1))
	}
	if m.conn != nil {
		return stDim.Render(" 已连接：" + m.connDev.Name)
	}
	return ""
}

func (m *model) viewManual() string {
	var b strings.Builder
	b.WriteString(m.header() + "\n\n")
	body := stTitle.Render("手动连接") + "\n\n" +
		stDim.Render("手机端 LanMate 主界面会显示本机 IP 和端口（默认 4422）。") + "\n\n" +
		m.input.View() + "\n\n" +
		stDim.Render("enter 确认    esc 取消    ctrl+c 退出")
	b.WriteString(stBox.Render(body) + "\n")
	return b.String()
}

func (m *model) viewPairing() string {
	var b strings.Builder
	b.WriteString(m.header() + "\n\n")
	name := m.pairName
	if name == "" {
		name = "手机"
	}
	body := stTitle.Render("配对") + "\n\n" +
		"手机「" + stBold.Render(name) + "」上弹出了配对请求，通知里显示了一个 6 位配对码，\n" +
		stDim.Render("60 秒内有效；连续输错 3 次会锁定 5 分钟。") + "\n\n" +
		m.input.View() + "\n\n" +
		stDim.Render("enter 提交    esc 取消")
	b.WriteString(stBox.Render(body) + "\n")
	if m.notice != "" {
		b.WriteString(" " + stRed.Render(m.notice) + "\n")
	}
	return b.String()
}

// wrapText 按显示宽度粗略换行（中英文混排够用）。
func wrapText(s string, width int) string {
	if width <= 0 {
		return s
	}
	var out []string
	for _, para := range strings.Split(s, "\n") {
		var line strings.Builder
		w := 0
		for _, r := range para {
			rw := lipgloss.Width(string(r))
			if w+rw > width && line.Len() > 0 {
				out = append(out, line.String()+"\n  ")
				line.Reset()
				w = 0
			}
			line.WriteRune(r)
			w += rw
		}
		out = append(out, line.String())
	}
	return strings.Join(out, "")
}
