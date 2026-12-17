package client

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"
)

// lanmate-clipboard 通道上传输换行分隔的 JSON 消息，两端格式一致：
//
//	{"v":1,"type":"clipboard","origin":"pc","mime":"text/plain","data":"...","ts":1733300000}
//
// type=clipboard 携带剪贴板内容：text/* 的 data 是原文，其他 MIME 是 base64；
// hello 是通道建立时双方的自我介绍；ack 用来回执。
const (
	ProtocolVersion = 1

	TypeHello     = "hello"
	TypeClipboard = "clipboard"
	TypeAck       = "ack"

	OriginPC    = "pc"
	OriginPhone = "phone"

	MimeText = "text/plain"

	maxMessageSize = 16 << 20 // 单条消息上限，防止异常对端撑爆内存
	sendQueueSize  = 64
)

// Message 是 lanmate-clipboard 通道里的一条消息。
type Message struct {
	V      int    `json:"v"`                // 协议版本，目前为 1
	Type   string `json:"type"`             // hello | clipboard | ack
	Origin string `json:"origin"`           // pc | phone
	Mime   string `json:"mime,omitempty"`   // clipboard：内容类型
	Data   string `json:"data,omitempty"`   // clipboard：text/* 为原文，其他为 base64
	Ts     int64  `json:"ts"`               // 发送方时间戳（秒）
	Device string `json:"device,omitempty"` // hello：发送方设备名
	Status string `json:"status,omitempty"` // ack：auto | notify | ok | error
}

func newMessage(typ, origin string) Message {
	return Message{V: ProtocolVersion, Type: typ, Origin: origin, Ts: time.Now().Unix()}
}

// IsText 报告消息是否是当前支持的文本内容。
func (m Message) IsText() bool {
	return m.Type == TypeClipboard && (m.Mime == "" || strings.HasPrefix(m.Mime, "text/"))
}

// ErrClosed 表示剪贴板通道已关闭。
var ErrClosed = errors.New("剪贴板通道已关闭")

// ClipboardChannel 是一条已打开的 lanmate-clipboard 通道。
type ClipboardChannel struct {
	ch      ssh.Channel
	msgs    chan Message
	queue   chan []byte
	closing chan struct{}
	done    chan struct{} // 读循环结束
	wdone   chan struct{} // 写循环结束
	errMu   sync.Mutex    // 保护 err：读、写两个循环都可能写入，Err 可在任意协程调用
	err     error         // 关闭原因（第一个错误）
	once    sync.Once
}

// OpenClipboard 打开剪贴板同步通道。
func (c *Conn) OpenClipboard() (*ClipboardChannel, error) {
	ch, reqs, err := c.client.OpenChannel(ClipboardChannelType, nil)
	if err != nil {
		return nil, fmt.Errorf("打开剪贴板通道失败: %w", err)
	}
	go ssh.DiscardRequests(reqs)
	cc := &ClipboardChannel{
		ch:      ch,
		msgs:    make(chan Message, 16),
		queue:   make(chan []byte, sendQueueSize),
		closing: make(chan struct{}),
		done:    make(chan struct{}),
		wdone:   make(chan struct{}),
	}
	go cc.writeLoop()
	go cc.readLoop()
	return cc, nil
}

// Messages 返回接收到的消息；通道关闭后该 channel 也随之关闭。
func (cc *ClipboardChannel) Messages() <-chan Message { return cc.msgs }

// Send 发送一条消息。对端读取过慢导致队列满时立即报错，不会阻塞调用方。
func (cc *ClipboardChannel) Send(m Message) error {
	if m.V == 0 {
		m.V = ProtocolVersion
	}
	if m.Ts == 0 {
		m.Ts = time.Now().Unix()
	}
	data, err := json.Marshal(m)
	if err != nil {
		return err
	}
	data = append(data, '\n')
	select {
	case <-cc.closing:
		return ErrClosed
	default:
	}
	select {
	case cc.queue <- data:
		return nil
	case <-cc.closing:
		return ErrClosed
	default:
		return errors.New("手机端读取过慢，发送队列已满")
	}
}

// Close 关闭通道并等待收发循环退出。
func (cc *ClipboardChannel) Close() error {
	cc.once.Do(func() {
		close(cc.closing)
		cc.ch.Close()
	})
	<-cc.wdone
	<-cc.done
	return nil
}

// setErr 记录关闭原因，第一个错误优先。
func (cc *ClipboardChannel) setErr(err error) {
	cc.errMu.Lock()
	defer cc.errMu.Unlock()
	if cc.err == nil {
		cc.err = err
	}
}

// Err 返回通道的关闭原因（仅在 Messages 关闭之后有意义）。
func (cc *ClipboardChannel) Err() error {
	select {
	case <-cc.done:
	default:
		return nil
	}
	cc.errMu.Lock()
	defer cc.errMu.Unlock()
	return cc.err
}

func (cc *ClipboardChannel) readLoop() {
	defer close(cc.done)
	defer close(cc.msgs)
	sc := bufio.NewScanner(cc.ch)
	sc.Buffer(make([]byte, 64*1024), maxMessageSize)
	for sc.Scan() {
		if len(bytes.TrimSpace(sc.Bytes())) == 0 {
			continue
		}
		var m Message
		if err := json.Unmarshal(sc.Bytes(), &m); err != nil {
			cc.setErr(fmt.Errorf("手机发来了无法解析的剪贴板消息: %w", err))
			break
		}
		select {
		case cc.msgs <- m:
		case <-cc.closing:
			return
		}
	}
	if err := sc.Err(); err != nil {
		cc.setErr(fmt.Errorf("读取剪贴板通道: %w", err))
	}
	cc.once.Do(func() { // 对端关闭或出错：把整条通道收尾，顺便唤醒写循环
		close(cc.closing)
		cc.ch.Close()
	})
}

func (cc *ClipboardChannel) writeLoop() {
	defer close(cc.wdone)
	for {
		select {
		case data := <-cc.queue:
			if _, err := cc.ch.Write(data); err != nil {
				cc.setErr(fmt.Errorf("发送失败: %w", err))
				cc.once.Do(func() {
					close(cc.closing)
					cc.ch.Close()
				})
				return
			}
		case <-cc.closing:
			return
		}
	}
}

// Event 是剪贴板同步过程中发生的一件事，供界面展示。
type Event struct {
	Kind string // info | sent | received | ack | error
	Text string
	At   time.Time
}

const eventHistory = 50

// SyncOptions 配置同步引擎。
type SyncOptions struct {
	Interval time.Duration // 轮询本机剪贴板的间隔，默认 1s
	Events   func(Event)   // 每产生一个事件就调用（可选）
	Name     string        // 本机名称，随 hello 消息发给手机
}

// Sync 在一条剪贴板通道上做双向同步：
//
//   - 本机剪贴板变化 → 推送到手机（origin=pc），并显示手机的回执；
//   - 手机推来的内容 → 写入本机剪贴板，并回执；
//   - 刚从对端写入的内容不会被再推回去（避免循环）。
type Sync struct {
	ch    *ClipboardChannel
	local LocalClipboard
	opt   SyncOptions

	mu      sync.Mutex
	history []Event

	lastLocal  string // 上次读到的本机剪贴板
	lastRemote string // 最近一次由手机写入本机的内容
	readErrAt  time.Time
}

// NewSync 创建同步引擎。
func NewSync(cc *ClipboardChannel, local LocalClipboard, opt SyncOptions) *Sync {
	if opt.Interval <= 0 {
		opt.Interval = time.Second
	}
	return &Sync{ch: cc, local: local, opt: opt}
}

// Events 返回最近的事件（旧→新）。
func (s *Sync) Events() []Event {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Event(nil), s.history...)
}

func (s *Sync) emit(kind, format string, a ...any) {
	e := Event{Kind: kind, Text: fmt.Sprintf(format, a...), At: time.Now()}
	s.mu.Lock()
	s.history = append(s.history, e)
	if len(s.history) > eventHistory {
		s.history = s.history[len(s.history)-eventHistory:]
	}
	fn := s.opt.Events
	s.mu.Unlock()
	if fn != nil {
		fn(e)
	}
}

// SendNow 立即把本机当前剪贴板推送到手机。
func (s *Sync) SendNow() error {
	if s.local == nil {
		return errors.New("本机没有可用的剪贴板工具")
	}
	text, err := s.local.Read()
	if errors.Is(err, ErrEmptyClipboard) {
		return errors.New("本机剪贴板为空")
	}
	if err != nil {
		return err
	}
	s.lastLocal = text
	return s.send(text)
}

func (s *Sync) send(text string) error {
	m := newMessage(TypeClipboard, OriginPC)
	m.Mime, m.Data = MimeText, text
	if err := s.ch.Send(m); err != nil {
		s.emit("error", "发送到手机失败: %v", err)
		return err
	}
	s.emit("sent", "已发送到手机：%s", Preview(text))
	return nil
}

// Run 运行同步直到 ctx 结束或通道关闭。
func (s *Sync) Run(ctx context.Context) error {
	if s.local == nil {
		return errors.New("本机没有可用的剪贴板工具")
	}
	if text, err := s.local.Read(); err == nil {
		s.lastLocal = text // 以当前内容为基线，只推送之后的变化
	}
	hello := newMessage(TypeHello, OriginPC)
	hello.Device = s.opt.Name
	if err := s.ch.Send(hello); err != nil {
		s.emit("error", "发送 hello 失败: %v", err)
		return err
	}
	t := time.NewTicker(s.opt.Interval)
	defer t.Stop()
	s.emit("info", "剪贴板同步已启动（%s，每 %s 检查一次本机剪贴板）", s.local.Kind(), s.opt.Interval)
	for {
		select {
		case <-ctx.Done():
			s.emit("info", "剪贴板同步已停止")
			return ctx.Err()
		case m, ok := <-s.ch.Messages():
			if !ok {
				err := s.ch.Err()
				if err != nil {
					err = fmt.Errorf("剪贴板通道已断开: %w", err)
					s.emit("error", "%v", err)
				} else {
					err = ErrClosed
					s.emit("error", "剪贴板通道已断开")
				}
				return err
			}
			s.handle(m)
		case <-t.C:
			s.poll()
		}
	}
}

func (s *Sync) handle(m Message) {
	switch m.Type {
	case TypeHello:
		name := m.Device
		if name == "" {
			name = "手机"
		}
		s.emit("info", "已连接到「%s」的剪贴板通道", name)
	case TypeClipboard:
		if !m.IsText() {
			s.emit("error", "手机发来了暂不支持的内容类型 %s，已忽略", m.Mime)
			s.ack("error")
			return
		}
		s.emit("received", "收到手机剪贴板：%s", Preview(m.Data))
		if err := s.local.Write(m.Data); err != nil {
			s.emit("error", "写入本机剪贴板失败: %v", err)
			s.ack("error")
			return
		}
		s.lastLocal, s.lastRemote = m.Data, m.Data
		s.emit("info", "已写入本机剪贴板")
		s.ack("ok")
	case TypeAck:
		switch m.Status {
		case "auto":
			s.emit("ack", "手机已自动写入剪贴板")
		case "notify":
			s.emit("ack", "手机已收到通知：在手机上点击通知即可写入剪贴板")
		case "ok":
			s.emit("ack", "手机已确认收到")
		case "error":
			s.emit("ack", "手机未能应用这条剪贴板内容")
		default:
			s.emit("ack", "手机回执: %s", m.Status)
		}
	}
}

func (s *Sync) ack(status string) {
	m := newMessage(TypeAck, OriginPC)
	m.Status = status
	_ = s.ch.Send(m)
}

func (s *Sync) poll() {
	text, err := s.local.Read()
	if errors.Is(err, ErrEmptyClipboard) {
		s.lastLocal = ""
		return
	}
	if err != nil {
		// 工具偶发出错时不要刷屏：5 秒最多报一次
		if time.Since(s.readErrAt) > 5*time.Second {
			s.readErrAt = time.Now()
			s.emit("error", "读取本机剪贴板失败: %v", err)
		}
		return
	}
	if text == s.lastLocal {
		return
	}
	s.lastLocal = text
	if text == s.lastRemote { // 这是我们刚从手机写进来的内容
		return
	}
	_ = s.send(text)
}

// Preview 返回剪贴板内容的单行摘要。
func Preview(text string) string {
	text = strings.ReplaceAll(strings.ReplaceAll(text, "\r", " "), "\n", " ")
	r := []rune(strings.TrimSpace(text))
	if len(r) > 60 {
		return string(r[:60]) + "…"
	}
	if len(r) == 0 {
		return "(空)"
	}
	return string(r)
}

// ---- 本机剪贴板 ----

// ErrEmptyClipboard 表示本机剪贴板当前为空。
var ErrEmptyClipboard = errors.New("剪贴板为空")

// LocalClipboard 抽象本机剪贴板的读写方式：X11 用 xclip/xsel，Wayland 用 wl-clipboard。
type LocalClipboard interface {
	Read() (text string, err error) // 没有内容时返回 ErrEmptyClipboard
	Write(text string) error
	Kind() string
}

// DetectClipboard 按 $WAYLAND_DISPLAY / $DISPLAY 探测可用的剪贴板工具。
// Wayland 下优先 wl-clipboard，缺失时退回 XWayland 的 X11 工具。
func DetectClipboard() (LocalClipboard, error) {
	wayland := os.Getenv("WAYLAND_DISPLAY") != ""
	x11 := os.Getenv("DISPLAY") != ""
	if wayland && haveCommand("wl-paste") && haveCommand("wl-copy") {
		return commandClipboard{
			kind:  "wl-clipboard",
			read:  []string{"wl-paste", "--no-newline", "--type", "text/plain"},
			write: []string{"wl-copy", "--no-newline", "--type", "text/plain"},
		}, nil
	}
	if (x11 || wayland) && haveCommand("xclip") {
		return commandClipboard{
			kind:  "xclip",
			read:  []string{"xclip", "-selection", "clipboard", "-o"},
			write: []string{"xclip", "-selection", "clipboard", "-i"},
		}, nil
	}
	if (x11 || wayland) && haveCommand("xsel") {
		return commandClipboard{
			kind:  "xsel",
			read:  []string{"xsel", "--clipboard", "--output"},
			write: []string{"xsel", "--clipboard", "--input"},
		}, nil
	}
	if !x11 && !wayland {
		return nil, errors.New("未检测到图形会话（DISPLAY / WAYLAND_DISPLAY 均未设置），无法访问剪贴板")
	}
	return nil, errors.New("未找到剪贴板工具：X11 下请安装 xclip 或 xsel，Wayland 下请安装 wl-clipboard（Ubuntu: sudo apt install xclip wl-clipboard）")
}

func haveCommand(name string) bool {
	_, err := exec.LookPath(name)
	return err == nil
}

// commandClipboard 通过外部命令读写剪贴板。
type commandClipboard struct {
	kind  string
	read  []string
	write []string
}

func (c commandClipboard) Kind() string { return c.kind }

func (c commandClipboard) Read() (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var stdout, stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, c.read[0], c.read[1:]...)
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		msg := stderr.String()
		if isEnvironmentError(msg) || ctx.Err() != nil {
			return "", fmt.Errorf("%s 读取失败: %v %s", c.kind, err, strings.TrimSpace(msg))
		}
		// 剪贴板为空（或只有非文本内容）时这些工具都以非 0 退出
		return "", ErrEmptyClipboard
	}
	if stdout.Len() == 0 {
		return "", ErrEmptyClipboard
	}
	return stdout.String(), nil
}

func (c commandClipboard) Write(text string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, c.write[0], c.write[1:]...)
	cmd.Stdin = strings.NewReader(text)
	// 这些命令写入时都会 fork 出常驻子进程来持有剪贴板，子进程会继承 stderr；
	// 若用管道接收 stderr，Wait 会一直等到子进程退出。所以改用临时文件。
	tmp, err := os.CreateTemp("", "lanmate-clip-*.log")
	if err == nil {
		cmd.Stderr = tmp
	}
	runErr := cmd.Run()
	var msg string
	if tmp != nil {
		data, _ := os.ReadFile(tmp.Name())
		tmp.Close()
		os.Remove(tmp.Name())
		msg = strings.TrimSpace(string(data))
	}
	if runErr != nil {
		return fmt.Errorf("%s 写入失败: %v %s", c.kind, runErr, msg)
	}
	return nil
}

// isEnvironmentError 判断工具的报错是不是“连不上显示服务器”一类环境问题，
// 而不是剪贴板为空。
func isEnvironmentError(msg string) bool {
	for _, kw := range []string{
		"can't open display", "cannot open display", "open display",
		"failed to connect", "unable to connect", "could not connect",
		"wl_display_connect", "xdg_runtime_dir", "no compositor",
		"invalid or missing", "not available on this",
	} {
		if strings.Contains(strings.ToLower(msg), kw) {
			return true
		}
	}
	return false
}
