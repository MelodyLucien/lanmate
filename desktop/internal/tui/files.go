package tui

import (
	"context"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/MelodyLucien/lanmate/internal/client"
)

type fileRow struct {
	name    string
	size    int64
	modTime time.Time
	dir     bool
	parent  bool // "../"
}

type pane struct {
	title   string
	path    string
	rows    []fileRow
	sel     int
	err     string
	loading bool
}

type transferState struct {
	kind     string // download | upload
	name     string
	progress client.Progress
	started  time.Time
	cancel   context.CancelFunc
}

type filesState struct {
	remote, local pane
	focusRemote   bool
	transfer      *transferState
	deleteConfirm bool
	mkdirMode     bool
}

type (
	remoteListMsg struct {
		path string
		rows []fileRow
		err  error
	}
	localListMsg struct {
		path string
		rows []fileRow
		err  error
	}
	transferProgressMsg struct{ p client.Progress }
	transferDoneMsg     struct {
		kind, name string
		res        *client.Result
		err        error
		cancelled  bool
	}
	fsOpDoneMsg struct {
		op   string // delete | mkdir
		name string
		err  error
	}
)

func isFilesMsg(msg tea.Msg) bool {
	switch msg.(type) {
	case remoteListMsg, localListMsg, transferProgressMsg, transferDoneMsg, fsOpDoneMsg:
		return true
	}
	return false
}

func newFilesState() filesState {
	return filesState{
		focusRemote: true,
		remote:      pane{title: "手机", path: "", loading: true},
		local:       pane{title: "本机", path: ".", loading: true},
	}
}

func (p *pane) current() (fileRow, bool) {
	if p.sel < 0 || p.sel >= len(p.rows) {
		return fileRow{}, false
	}
	return p.rows[p.sel], true
}

func (p *pane) move(delta int) {
	if len(p.rows) == 0 {
		return
	}
	p.sel += delta
	if p.sel < 0 {
		p.sel = 0
	}
	if p.sel >= len(p.rows) {
		p.sel = len(p.rows) - 1
	}
}

func (m *model) loadRemote(p string) tea.Cmd {
	conn := m.conn
	m.files.remote.loading = true
	m.files.remote.err = ""
	return func() tea.Msg {
		fs, err := conn.SFTP()
		if err != nil {
			return remoteListMsg{path: p, err: err}
		}
		if p == "" {
			p = fs.StartDir()
		}
		items, err := fs.List(p)
		if err != nil {
			return remoteListMsg{path: p, err: err}
		}
		if real, err := fs.RealPath(p); err == nil && real != "" {
			p = real
		}
		rows := make([]fileRow, 0, len(items)+1)
		rows = append(rows, fileRow{name: "../", dir: true, parent: true})
		for _, it := range items {
			rows = append(rows, fileRow{name: it.Name, size: it.Size, modTime: it.ModTime, dir: it.Dir})
		}
		return remoteListMsg{path: p, rows: rows}
	}
}

func (m *model) loadLocal(p string) tea.Cmd {
	m.files.local.loading = true
	m.files.local.err = ""
	return func() tea.Msg {
		if p == "" {
			p = "."
		}
		abs, err := filepath.Abs(p)
		if err != nil {
			return localListMsg{path: p, err: err}
		}
		entries, err := os.ReadDir(abs)
		if err != nil {
			return localListMsg{path: abs, err: err}
		}
		rows := []fileRow{{name: "../", dir: true, parent: true}}
		for _, e := range entries {
			info, err := e.Info()
			if err != nil {
				continue
			}
			r := fileRow{name: e.Name(), modTime: info.ModTime()}
			if e.Type()&os.ModeSymlink != 0 {
				if st, err := os.Stat(filepath.Join(abs, e.Name())); err == nil {
					info = st
				}
			}
			r.dir = info.IsDir()
			if !r.dir {
				r.size = info.Size()
			}
			rows = append(rows, r)
		}
		return localListMsg{path: abs, rows: rows}
	}
}

func (m *model) updateFiles(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch x := msg.(type) {
	case remoteListMsg:
		m.files.remote.loading = false
		if x.err != nil {
			m.files.remote.err = x.err.Error()
			return m, nil
		}
		if x.path != m.files.remote.path {
			m.files.remote.sel = 0
		}
		m.files.remote.path, m.files.remote.rows, m.files.remote.err = x.path, x.rows, ""
		if m.files.remote.sel >= len(x.rows) {
			m.files.remote.sel = len(x.rows) - 1
		}
	case localListMsg:
		m.files.local.loading = false
		if x.err != nil {
			m.files.local.err = x.err.Error()
			return m, nil
		}
		if x.path != m.files.local.path {
			m.files.local.sel = 0
		}
		m.files.local.path, m.files.local.rows, m.files.local.err = x.path, x.rows, ""
		if m.files.local.sel >= len(x.rows) {
			m.files.local.sel = len(x.rows) - 1
		}
	case transferProgressMsg:
		if m.files.transfer != nil {
			m.files.transfer.progress = x.p
		}
	case transferDoneMsg:
		m.files.transfer = nil
		var refresh []tea.Cmd
		switch {
		case x.cancelled:
			m.notice = "已取消" + transferVerb(x.kind) + " " + x.name
		case x.err != nil:
			m.notice = transferVerb(x.kind) + "失败：" + x.err.Error()
		case x.res != nil && len(x.res.Failed) > 0:
			m.notice = fmt.Sprintf("%s完成，但 %d 项失败：%s", transferVerb(x.kind), len(x.res.Failed), firstFailure(x.res))
		case x.res != nil:
			m.notice = fmt.Sprintf("%s完成：%s", transferVerb(x.kind), summarize(x.res))
		}
		if x.kind == "download" {
			refresh = append(refresh, m.loadLocal(m.files.local.path))
		} else {
			refresh = append(refresh, m.loadRemote(m.files.remote.path))
		}
		return m, tea.Batch(refresh...)
	case fsOpDoneMsg:
		if x.err != nil {
			m.notice = map[bool]string{true: "删除失败：", false: "新建目录失败："}[x.op == "delete"] + x.err.Error()
		} else if x.op == "delete" {
			m.notice = "已从手机删除 " + x.name
		} else {
			m.notice = "已在手机上创建目录 " + x.name
		}
		return m, m.loadRemote(m.files.remote.path)
	}
	return m, nil
}

func transferVerb(kind string) string {
	if kind == "download" {
		return "下载"
	}
	return "上传"
}

func firstFailure(r *client.Result) string {
	return r.Failed[0].Path + ": " + r.Failed[0].Err.Error()
}

func summarize(r *client.Result) string {
	s := fmt.Sprintf("%d 个文件", r.Files)
	if r.Dirs > 0 {
		s += fmt.Sprintf("、%d 个目录", r.Dirs)
	}
	if r.Bytes > 0 {
		s += fmt.Sprintf("，共 %s", client.HumanSize(r.Bytes))
	}
	return s
}

func (m *model) focused() *pane {
	if m.files.focusRemote {
		return &m.files.remote
	}
	return &m.files.local
}

// ---- 按键 ----

func (m *model) filesKey(k tea.KeyMsg) (tea.Model, tea.Cmd) {
	f := &m.files
	if f.transfer != nil && k.Type == tea.KeyCtrlC {
		f.transfer.cancel()
		m.notice = "正在取消传输…"
		return m, nil
	}
	if f.deleteConfirm {
		f.deleteConfirm = false
		if k.String() == "y" || k.String() == "Y" {
			m.notice = ""
			return m, m.deleteRemote()
		}
		m.notice = "已取消删除"
		return m, nil
	}
	if f.mkdirMode {
		switch k.String() {
		case "esc":
			f.mkdirMode = false
			m.notice = "已取消"
			return m, nil
		case "enter":
			name := strings.TrimSpace(m.input.Value())
			f.mkdirMode = false
			m.input.Blur()
			if name == "" || strings.ContainsAny(name, "/\\") {
				m.notice = "目录名不能为空，也不能包含 /"
				return m, nil
			}
			return m, m.mkdirRemote(name)
		}
		if k.Type == tea.KeyRunes {
			for _, r := range k.Runes {
				if r == '/' || r == '\\' || r < 0x20 {
					return m, nil
				}
			}
		}
		var cmd tea.Cmd
		m.input, cmd = m.input.Update(k)
		return m, cmd
	}
	if f.transfer != nil {
		// 传输进行中：允许继续浏览，但不叠加新的传输/删除
		switch k.String() {
		case "up", "k":
			m.focused().move(-1)
		case "down", "j":
			m.focused().move(1)
		case "tab":
			f.focusRemote = !f.focusRemote
		}
		return m, nil
	}
	p := m.focused()
	switch k.String() {
	case "up", "k":
		p.move(-1)
	case "down", "j":
		p.move(1)
	case "tab", "left", "right":
		f.focusRemote = !f.focusRemote
	case "h", "backspace":
		return m, m.enterDir(p, "..")
	case "l":
		if row, ok := p.current(); ok && row.dir {
			return m, m.enterDir(p, row.name)
		}
	case "enter":
		row, ok := p.current()
		if !ok {
			return m, nil
		}
		switch {
		case row.parent:
			return m, m.enterDir(p, "..")
		case row.dir:
			return m, m.enterDir(p, row.name)
		case p == &m.files.remote:
			return m.startTransfer("download")
		default:
			return m.startTransfer("upload")
		}
	case "d":
		return m.startTransfer("download")
	case "u":
		return m.startTransfer("upload")
	case "x", "delete":
		if row, ok := f.remote.current(); ok && !row.parent {
			f.deleteConfirm = true
			m.notice = ""
		}
	case "n":
		f.mkdirMode = true
		m.input.Reset()
		m.input.Prompt = "手机上新建目录 "
		m.input.Placeholder = "目录名"
		return m, m.input.Focus()
	case "r":
		return m, tea.Batch(m.loadRemote(f.remote.path), m.loadLocal(f.local.path))
	case "q", "esc":
		m.mode = modeDevices
		m.notice = ""
	}
	return m, nil
}

func (m *model) enterDir(p *pane, name string) tea.Cmd {
	remote := p == &m.files.remote
	var target string
	switch {
	case name == "..":
		target = parentDir(p.path, remote)
	case remote:
		target = path.Join(p.path, name)
	default:
		target = filepath.Join(p.path, name)
	}
	if remote {
		return m.loadRemote(target)
	}
	return m.loadLocal(target)
}

func parentDir(p string, remote bool) string {
	if p == "" {
		return p
	}
	if remote {
		return path.Dir(p)
	}
	return filepath.Dir(p)
}

// startTransfer 启动一次后台传输：download 把手机上选中的项下载到本机当前目录，
// upload 把本机选中的项上传到手机当前目录。
func (m *model) startTransfer(kind string) (tea.Model, tea.Cmd) {
	if m.conn == nil {
		m.notice = "连接已断开，请返回设备列表重新连接"
		return m, nil
	}
	f := &m.files
	var src, dst, name string
	if kind == "download" {
		row, ok := f.remote.current()
		if !ok || row.parent {
			return m, nil
		}
		src, dst, name = path.Join(f.remote.path, row.name), f.local.path, row.name
	} else {
		row, ok := f.local.current()
		if !ok || row.parent {
			return m, nil
		}
		src, dst, name = filepath.Join(f.local.path, row.name), f.remote.path, row.name
	}
	ctx, cancel := context.WithCancel(context.Background())
	f.transfer = &transferState{kind: kind, name: name, started: time.Now(), cancel: cancel}
	m.notice = ""
	conn := m.conn
	program := m.program
	var lastDraw time.Time
	prog := func(pg client.Progress) {
		now := time.Now()
		if now.Sub(lastDraw) < 80*time.Millisecond && pg.Done < pg.Total {
			return
		}
		lastDraw = now
		program.Send(transferProgressMsg{p: pg})
	}
	return m, func() tea.Msg {
		fs, err := conn.SFTP()
		if err != nil {
			cancel()
			return transferDoneMsg{kind: kind, name: name, err: err}
		}
		var res *client.Result
		if kind == "download" {
			res, err = fs.Download(ctx, src, dst, prog)
		} else {
			res, err = fs.Upload(ctx, src, dst, prog)
		}
		return transferDoneMsg{kind: kind, name: name, res: res, err: err, cancelled: ctx.Err() != nil}
	}
}

func (m *model) deleteRemote() tea.Cmd {
	row, ok := m.files.remote.current()
	if !ok || row.parent || m.conn == nil {
		return nil
	}
	target := path.Join(m.files.remote.path, row.name)
	conn := m.conn
	return func() tea.Msg {
		fs, err := conn.SFTP()
		if err == nil {
			err = fs.RemoveAll(target)
		}
		return fsOpDoneMsg{op: "delete", name: row.name, err: err}
	}
}

func (m *model) mkdirRemote(name string) tea.Cmd {
	if m.conn == nil {
		return nil
	}
	target := path.Join(m.files.remote.path, name)
	conn := m.conn
	return func() tea.Msg {
		fs, err := conn.SFTP()
		if err == nil {
			err = fs.Mkdir(target)
		}
		return fsOpDoneMsg{op: "mkdir", name: name, err: err}
	}
}

// ---- 视图 ----

func (m *model) viewFiles() string {
	var b strings.Builder
	b.WriteString(m.header() + "\n")
	outerH := m.h - 4 // 表头 1 行 + 底部 3 行
	if outerH < 6 {
		outerH = 6
	}
	leftW := m.w / 2
	rightW := m.w - leftW
	left := m.renderPane(&m.files.remote, leftW, outerH, m.files.focusRemote)
	right := m.renderPane(&m.files.local, rightW, outerH, !m.files.focusRemote)
	b.WriteString(lipgloss.JoinHorizontal(lipgloss.Top, left, right) + "\n")
	switch {
	case m.files.deleteConfirm:
		row, _ := m.files.remote.current()
		target := path.Join(m.files.remote.path, row.name)
		b.WriteString(stRed.Render(clip(" 确认从手机上删除 "+target+" ？目录会被递归删除。y 确认 / n 取消", maxInt(m.w-1, 1))) + "\n")
	case m.files.mkdirMode:
		b.WriteString(" " + m.input.View() + stDim.Render("  enter 创建 / esc 取消") + "\n")
	default:
		b.WriteString(stDim.Render(clip(" ↑/↓ 移动  tab 切换面板  enter 进入目录 / 传输  ← 上级  d 下载到本机  u 上传到手机  x 删除(手机)  n 新建目录(手机)  r 刷新  q 返回  ctrl+c 中断传输", maxInt(m.w-1, 1))) + "\n")
	}
	b.WriteString(m.transferLine() + "\n")
	b.WriteString(" " + clip(m.notice, maxInt(m.w-2, 1)) + "\n")
	return b.String()
}

func (m *model) transferLine() string {
	t := m.files.transfer
	if t == nil {
		return ""
	}
	p := t.progress
	verb := transferVerb(t.kind)
	if p.Total <= 0 {
		return fmt.Sprintf(" %s %s 正在传输 %s…", m.spinner.View(), verb, t.name)
	}
	elapsed := time.Since(t.started).Seconds()
	speed := ""
	if elapsed > 0.2 {
		speed = client.HumanSize(int64(float64(p.Done)/elapsed)) + "/s"
	}
	if p.Files > 1 {
		speed = fmt.Sprintf("%d/%d  %s", p.FileIndex, p.Files, speed)
	}
	const barW = 24
	filled := int(barW * p.Done / p.Total)
	if filled > barW {
		filled = barW
	}
	bar := strings.Repeat("█", filled) + strings.Repeat("░", barW-filled)
	text := fmt.Sprintf(" %s %s %s  [%s] %3.0f%%  %s / %s  %s", m.spinner.View(), verb, t.name, bar,
		100*float64(p.Done)/float64(p.Total), client.HumanSize(p.Done), client.HumanSize(p.Total), speed)
	return clip(text, maxInt(m.w-1, 1))
}

func (m *model) renderPane(p *pane, outerW, outerH int, focus bool) string {
	style := stBox
	if focus {
		style = stBoxFocus
	}
	innerW := outerW - 4
	if innerW < 10 {
		innerW = 10
	}
	innerH := outerH - 2
	if innerH < 3 {
		innerH = 3
	}
	title := stBold.Render(p.title) + stDim.Render(" · "+p.path)
	lines := []string{clip(title, innerW), stDim.Render(strings.Repeat("─", innerW))}
	visible := innerH - 2
	rows := p.rows
	start := 0
	if p.sel >= start+visible {
		start = p.sel - visible + 1
	}
	if start < 0 {
		start = 0
	}
	if len(rows) == 0 {
		msg := ""
		if p.loading {
			msg = "读取中…"
		} else {
			msg = "(空)"
		}
		lines = append(lines, stDim.Render(msg))
	}
	for i := start; i < len(rows) && i < start+visible; i++ {
		lines = append(lines, renderFileRow(rows[i], innerW, i == p.sel, focus))
	}
	return style.Width(innerW).Height(innerH).Render(strings.Join(lines, "\n"))
}

func renderFileRow(r fileRow, width int, sel, focus bool) string {
	mark := "  "
	if sel {
		mark = "▸ "
	}
	name := r.name
	if r.dir && !strings.HasSuffix(name, "/") {
		name += "/"
	}
	nameW := width - 2 - 24
	if nameW < 6 {
		return mark + clip(name, width-2)
	}
	meta := "         "
	if !r.dir && !r.parent {
		meta = client.HumanSize(r.size)
	}
	date := ""
	if !r.parent && !r.modTime.IsZero() {
		date = " " + r.modTime.Format("01-02 15:04")
	}
	line := mark + padRight(clip(name, nameW), nameW) + padLeft(clip(meta, 9), 9) + date
	if r.dir {
		line = mark + stBold.Render(padRight(clip(name, nameW), nameW)) + padRight("", 9) + date
	}
	line = clip(line, width)
	if sel && focus {
		return stSel.Render(line)
	}
	if sel && !focus {
		return stYellow.Render(line)
	}
	if r.parent {
		return stDim.Render(line)
	}
	return line
}

func padLeft(s string, w int) string {
	if n := lipgloss.Width(s); n < w {
		return strings.Repeat(" ", w-n) + s
	}
	return s
}
