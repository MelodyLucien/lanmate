// Package client 封装桌面端到手机的全部 SSH 能力：连接与配对认证、交互式
// shell（pty-req / SIGWINCH）、SFTP 文件传输，以及自定义通道 lanmate-clipboard
// 上的剪贴板同步。
package client

import (
	"context"
	"errors"
	"fmt"
	"net"
	"regexp"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/MelodyLucien/lanmate/internal/discovery"
	"github.com/MelodyLucien/lanmate/internal/pairing"
)

// ClipboardChannel 是剪贴板同步用的自定义 SSH 通道类型，两端必须一致。
const ClipboardChannelType = "lanmate-clipboard"

var (
	// ErrPairingRequired 表示手机拒绝了本机密钥，需要先走配对码流程。
	ErrPairingRequired = errors.New("需要配对")
	// ErrAuthFailed 表示手机认证失败且无法进一步处理（例如配对码错误或已锁定）。
	ErrAuthFailed = errors.New("手机拒绝了认证")
	// ErrUnreachable 表示目标地址在 TCP 层面连不上（手机没开服务，或 IP 已变）。
	ErrUnreachable = errors.New("无法连接到设备")
)

var deviceNameRe = regexp.MustCompile(`「([^」]*)」`)

// CodePrompt 是手机通过 keyboard-interactive 发来的配对码询问。
type CodePrompt struct {
	Name        string   // 询问的名称字段
	Instruction string   // 手机端给出的说明，「」内是手机设备名
	Questions   []string // 问题列表，第一项是配对码
	Echo        []bool
}

// DeviceName 从说明文字里取出手机设备名（手机端用「」包起来）。
func (p CodePrompt) DeviceName() string {
	return deviceNameFromInstruction(p.Instruction)
}

func deviceNameFromInstruction(instruction string) string {
	if m := deviceNameRe.FindStringSubmatch(instruction); len(m) == 2 {
		return m[1]
	}
	return ""
}

// PromptCodeFunc 向用户要手机上显示的配对码。
type PromptCodeFunc func(ctx context.Context, p CodePrompt) (string, error)

// Options 是建立连接所需的参数。
type Options struct {
	Store  *pairing.Store
	Device discovery.Device // 目标设备
	Addr   string           // 直接指定 host:port，优先于 Device
	// Pair 为 true 时允许走配对码流程，PromptCode 负责向用户要 6 位配对码。
	Pair       bool
	PromptCode PromptCodeFunc
	Timeout    time.Duration // 连接超时，默认 5s
	// Notify 收到连接过程中的状态说明（可选）。
	Notify func(msg string)
}

// Conn 是一条已认证的 SSH 连接。
type Conn struct {
	client *ssh.Client
	addr   string
	device pairing.Device
	paired bool // 本次连接是否完成了新的配对

	keepCancel context.CancelFunc
	closeOnce  sync.Once
	sftpOnce   sync.Once
	sftp       *FS
	sftpErr    error
}

func (o Options) endpoints() []string {
	if o.Addr != "" {
		return []string{o.Addr}
	}
	return o.Device.Endpoints()
}

func (o Options) notify(format string, a ...any) {
	if o.Notify != nil {
		o.Notify(fmt.Sprintf(format, a...))
	}
}

// Connect 连接手机并完成认证。
//
// 先用本机客户端密钥做 publickey 认证：已配对的设备直接成功；否则 Pair 模式下
// 继续走 keyboard-interactive，由 PromptCode 取得手机上显示的配对码。非 Pair
// 模式不尝试配对，返回包装了 pairing.ErrNotPaired 的错误。
func Connect(ctx context.Context, opt Options) (*Conn, error) {
	if opt.Store == nil {
		return nil, errors.New("未配置配对存储")
	}
	if opt.Pair && opt.PromptCode == nil {
		return nil, errors.New("配对模式缺少配对码输入回调")
	}
	timeout := opt.Timeout
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	endpoints := opt.endpoints()
	if len(endpoints) == 0 {
		return nil, errors.New("目标设备没有可用地址")
	}

	// 这些值在 SSH 回调里写入，回调与主流程不在同一协程。
	var (
		mu        sync.Mutex
		hostKey   ssh.PublicKey
		peerName  string
		promptErr error
		prompted  bool
	)
	cfg := ssh.ClientConfig{
		User: opt.Store.LocalName(),
		HostKeyCallback: func(hostname string, remote net.Addr, key ssh.PublicKey) error {
			if err := opt.Store.HostKeyCallback(opt.Device.ID, opt.Pair)(hostname, remote, key); err != nil {
				return err
			}
			mu.Lock()
			hostKey = key
			mu.Unlock()
			return nil
		},
		Timeout: timeout,
	}
	cfg.Auth = []ssh.AuthMethod{ssh.PublicKeys(opt.Store.ClientSigner())}
	if opt.Pair {
		cfg.Auth = append(cfg.Auth, ssh.KeyboardInteractive(func(user, instruction string, questions []string, echos []bool) ([]string, error) {
			mu.Lock()
			prompted = true
			mu.Unlock()
			opt.notify("手机要求输入配对码")
			code, err := opt.PromptCode(ctx, CodePrompt{Name: user, Instruction: instruction, Questions: questions, Echo: echos})
			if err != nil {
				mu.Lock()
				promptErr = err
				mu.Unlock()
				return nil, err
			}
			if n := deviceNameFromInstruction(instruction); n != "" {
				mu.Lock()
				peerName = n
				mu.Unlock()
			}
			answers := make([]string, len(questions))
			if len(answers) > 0 {
				answers[0] = code
			}
			return answers, nil
		}))
	}

	var lastErr error
	for _, addr := range endpoints {
		opt.notify("正在连接 %s …", addr)
		sshConn, chans, reqs, err := dialSSH(ctx, addr, &cfg)
		if err != nil {
			mu.Lock()
			pe, wasPrompted := promptErr, prompted
			mu.Unlock()
			if pe != nil {
				return nil, pe
			}
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			lastErr = classifyError(err, opt.Pair && wasPrompted)
			if errors.Is(lastErr, pairing.ErrHostKeyMismatch) {
				return nil, lastErr
			}
			continue
		}
		mu.Lock()
		key, name := hostKey, peerName
		mu.Unlock()
		if key == nil {
			sshConn.Close()
			return nil, errors.New("未获取到手机主机密钥")
		}
		c := &Conn{client: ssh.NewClient(sshConn, chans, reqs), addr: addr}
		dev, isNew, err := adoptDevice(opt.Store, opt.Device, key, addr, name)
		if err != nil {
			opt.notify("保存配对信息失败: %v", err)
		}
		c.device, c.paired = dev, isNew
		c.startKeepalive()
		if isNew {
			opt.notify("配对成功：%s", dev.Name)
		}
		return c, nil
	}
	if len(endpoints) > 0 && errors.Is(lastErr, ErrUnreachable) {
		return nil, fmt.Errorf("%w（%s）。请确认手机端 LanMate 正在运行、两端在同一个局域网，且路由器没有开启 AP 隔离", ErrUnreachable, strings.Join(endpoints, "、"))
	}
	return nil, lastErr
}

// Dial 与 Connect 相同，但对“已配对但保存的地址失效”做了兜底：TCP 连不上时
// 通过 mDNS 按 ID 或名称重新找到手机再连一次。
func Dial(ctx context.Context, opt Options) (*Conn, error) {
	c, err := Connect(ctx, opt)
	if err == nil || !errors.Is(err, ErrUnreachable) || opt.Addr != "" || opt.Device.Source != discovery.SourceStored {
		return c, err
	}
	if ctx.Err() != nil {
		return nil, err
	}
	if opt.Notify != nil {
		opt.Notify("保存的地址已失效，正在通过 mDNS 重新查找 " + opt.Device.Name + " …")
	}
	found := rediscover(ctx, opt.Device)
	if found == nil {
		return nil, err
	}
	opt.Device = *found
	return Connect(ctx, opt)
}

// rediscover 扫描片刻，按 ID（优先）或名称找到对应设备。
func rediscover(ctx context.Context, want discovery.Device) *discovery.Device {
	sctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	devs, _ := discovery.Scan(sctx, 3*time.Second)
	for i := range devs {
		if want.ID != "" && devs[i].ID == want.ID {
			return &devs[i]
		}
	}
	for i := range devs {
		if strings.EqualFold(devs[i].Name, want.Name) {
			return &devs[i]
		}
	}
	return nil
}

// dialSSH 建立 TCP 连接并完成 SSH 握手，ctx 结束时立即中止。
func dialSSH(ctx context.Context, addr string, cfg *ssh.ClientConfig) (ssh.Conn, <-chan ssh.NewChannel, <-chan *ssh.Request, error) {
	conn, err := (&net.Dialer{Timeout: cfg.Timeout}).DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("%w: %s: %v", ErrUnreachable, addr, err)
	}
	type result struct {
		conn  ssh.Conn
		chans <-chan ssh.NewChannel
		reqs  <-chan *ssh.Request
		err   error
	}
	res := make(chan result, 1)
	go func() {
		c, ch, rq, err := ssh.NewClientConn(conn, addr, cfg)
		res <- result{c, ch, rq, err}
	}()
	select {
	case r := <-res:
		if r.err != nil {
			conn.Close()
			return nil, nil, nil, r.err
		}
		return r.conn, r.chans, r.reqs, nil
	case <-ctx.Done():
		// 关掉套接字让握手协程退出，避免它在后台悬挂。
		conn.Close()
		<-res
		return nil, nil, nil, ctx.Err()
	}
}

func classifyError(err error, pairingAttempted bool) error {
	switch {
	case errors.Is(err, pairing.ErrHostKeyMismatch), errors.Is(err, pairing.ErrNotPaired):
		return err
	case strings.Contains(err.Error(), "unable to authenticate"):
		if pairingAttempted {
			return fmt.Errorf("%w：配对码错误，或手机端已锁定（连续 3 次失败会锁定 5 分钟）", ErrAuthFailed)
		}
		return fmt.Errorf("%w：设备未与本机配对，或配对已被手机端撤销。请先运行 lanmate pair 配对", pairing.ErrNotPaired)
	}
	return fmt.Errorf("SSH 握手失败: %w", err)
}

// adoptDevice 把刚连上的主机密钥归入配对存储：已认识的设备刷新地址和名字，
// 陌生设备（刚配对、或对方早已信任本机）则登记为新设备。
func adoptDevice(st *pairing.Store, target discovery.Device, key ssh.PublicKey, addr, peerName string) (pairing.Device, bool, error) {
	id := pairing.HostKeyID(key)
	old, known := st.Get(id)
	name := old.Name
	switch {
	case target.ID == id && target.Name != "":
		name = target.Name // 以 mDNS 最新公告的名字为准
	case !known && peerName != "":
		name = peerName // 按 IP 配对时，手机在配对询问里报上的名字
	case !known && target.Name != "":
		name = target.Name
	}
	d := pairing.Device{ID: id, Name: name, HostKey: pairing.AuthorizeKey(key), Addr: addr, PairedAt: old.PairedAt}
	if known && old.Addr == addr && old.Name == name && old.HostKey == d.HostKey {
		return d, false, nil
	}
	if known {
		err := st.Remember(d)
		return d, false, err
	}
	err := st.Remember(d)
	return d, true, err
}

// Device 返回连接对应的已配对设备。
func (c *Conn) Device() pairing.Device { return c.device }

// Addr 返回实际使用的连接地址。
func (c *Conn) Addr() string { return c.addr }

// IsNewPairing 报告本次连接是否建立了新的配对。
func (c *Conn) IsNewPairing() bool { return c.paired }

// Client 暴露底层 ssh.Client（标准用法之外的高级场景）。
func (c *Conn) Client() *ssh.Client { return c.client }

// Close 关闭连接。
func (c *Conn) Close() error {
	c.closeOnce.Do(func() {
		if c.keepCancel != nil {
			c.keepCancel()
		}
		// 先关底层连接：sftp 等子系统里的接收协程会立刻出错退出，
		// 后面的 Close 不会因为等待对端回应而卡住。
		c.client.Close()
		if c.sftp != nil {
			c.sftp.Close()
		}
	})
	return nil
}

func (c *Conn) startKeepalive() {
	ctx, cancel := context.WithCancel(context.Background())
	c.keepCancel = cancel
	go func() {
		t := time.NewTicker(15 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				res := make(chan struct{}, 1)
				go func() {
					c.client.SendRequest("keepalive@openssh.com", true, nil)
					res <- struct{}{}
				}()
				select {
				case <-res:
				case <-time.After(5 * time.Second):
					// 5 秒收不到回应：连接已经挂死，主动断开让上层尽快感知。
					c.client.Close()
					return
				case <-ctx.Done():
					return
				}
			}
		}
	}()
}
