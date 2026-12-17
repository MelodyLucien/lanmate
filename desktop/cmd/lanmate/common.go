package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/MelodyLucien/lanmate/internal/client"
	"github.com/MelodyLucien/lanmate/internal/discovery"
	"github.com/MelodyLucien/lanmate/internal/pairing"
	"github.com/MelodyLucien/lanmate/internal/tui"
)

const scanHints = `提示：
  · 确认手机端 LanMate App 已打开并显示“运行中”
  · 确认手机和电脑连接的是同一个 Wi-Fi / 局由器
  · 路由器若开启了“AP 隔离 / 访客网络隔离”，mDNS 会被拦截，
    可改用 IP 直连：lanmate connect <手机IP>`

// app 是各子命令共用的运行环境。
type app struct {
	ctx         context.Context
	store       *pairing.Store
	scanFor     time.Duration
	stdinIsTTY  bool
	stderrIsTTY bool
}

func openApp(cmd *cobra.Command) (*app, error) {
	dir, _ := cmd.Flags().GetString("dir")
	store, err := pairing.Open(dir)
	if err != nil {
		return nil, err
	}
	scanFor, _ := cmd.Flags().GetDuration("scan")
	if scanFor <= 0 {
		scanFor = 2 * time.Second
	}
	return &app{
		ctx:         cmd.Context(),
		store:       store,
		scanFor:     scanFor,
		stdinIsTTY:  term.IsTerminal(int(os.Stdin.Fd())),
		stderrIsTTY: term.IsTerminal(int(os.Stderr.Fd())),
	}, nil
}

func (a *app) scanOnce() ([]discovery.Device, error) {
	devs, err := discovery.Scan(a.ctx, a.scanFor)
	if a.ctx.Err() != nil {
		return devs, a.ctx.Err()
	}
	return devs, err
}

// deviceLines 把设备列表排成对齐的文本，用于提示信息。
func deviceLines(devs []discovery.Device, store *pairing.Store) string {
	nameW, addrW := 4, 7
	for _, d := range devs {
		nameW = max(nameW, displayWidth(d.Name))
		addrW = max(addrW, len(d.DisplayAddr()))
	}
	var b strings.Builder
	for _, d := range devs {
		status := "未配对"
		if store.IsPaired(d.ID) {
			status = "已配对"
		}
		fmt.Fprintf(&b, "  %s  %s  %s\n", d.Name+strings.Repeat(" ", nameW-displayWidth(d.Name)), d.DisplayAddr()+strings.Repeat(" ", addrW-len(d.DisplayAddr())), status)
	}
	return b.String()
}

// displayWidth 粗略估算终端显示宽度（中日韩字符占 2 列）。
func displayWidth(s string) int {
	w := 0
	for _, r := range s {
		if r > 0x2E7F {
			w += 2
		} else {
			w++
		}
	}
	return w
}

// hostOf 从 "host"、"host:port"、"[v6]:port"、"v6" 里取出主机部分，并报告是否带了显式端口/括号。
func hostOf(arg string) (host string, explicit bool) {
	if strings.HasPrefix(arg, "[") {
		if h, _, err := net.SplitHostPort(arg); err == nil {
			return h, true
		}
		if i := strings.Index(arg, "]"); i > 0 {
			return arg[1:i], true
		}
	}
	if h, p, err := net.SplitHostPort(arg); err == nil && allDigits(p) {
		return h, true
	}
	return arg, false
}

func isIPTarget(arg string) bool {
	host, _ := hostOf(arg)
	return net.ParseIP(host) != nil
}

// isHostTarget 判断参数是否更像主机名（带端口，或以 .local 结尾）而不是设备名。
func isHostTarget(arg string) bool {
	host, explicit := hostOf(arg)
	return (explicit || strings.HasSuffix(strings.ToLower(host), ".local")) && isHostname(host)
}

func isHostname(s string) bool {
	if s == "" || net.ParseIP(s) != nil {
		return false
	}
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '.', r == '_':
		default:
			return false
		}
	}
	return true
}

func allDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// storedTarget 把配对记录里保存的地址转成连接目标。
func storedTarget(d pairing.Device) discovery.Device {
	host, portS, err := net.SplitHostPort(d.Addr)
	port := discovery.DefaultPort
	if err != nil {
		host = d.Addr
	} else if n, err := strconv.Atoi(portS); err == nil && n > 0 && n < 65536 {
		port = n
	}
	if host == "" {
		host = d.Name
	}
	return discovery.Device{ID: d.ID, Name: d.Name, Addrs: []string{host}, Port: port, Source: discovery.SourceStored}
}

func matchName(devs []discovery.Device, name string) (discovery.Device, bool) {
	for _, d := range devs {
		if strings.EqualFold(d.Name, name) {
			return d, true
		}
	}
	var subs []discovery.Device
	for _, d := range devs {
		if strings.Contains(strings.ToLower(d.Name), strings.ToLower(name)) {
			subs = append(subs, d)
		}
	}
	if len(subs) == 1 {
		return subs[0], true
	}
	return discovery.Device{}, false
}

// resolve 把用户给的设备参数解析成连接目标。参数为空时自动发现并选择。
func (a *app) resolve(arg string) (discovery.Device, error) {
	if arg == "" {
		return a.resolveAuto()
	}
	if isIPTarget(arg) {
		return discovery.ParseTarget(arg)
	}
	if d, ok := a.store.FindByName(arg); ok {
		return storedTarget(d), nil
	}
	devs, _ := a.scanOnce()
	if d, ok := matchName(devs, arg); ok {
		return d, nil
	}
	if isHostTarget(arg) {
		return discovery.ParseTarget(arg)
	}
	msg := fmt.Sprintf("未找到设备 %q", arg)
	if len(devs) > 0 {
		msg += "。当前发现的设备：\n" + deviceLines(devs, a.store)
	} else {
		msg += "，且没有发现任何设备。\n" + scanHints
	}
	return discovery.Device{}, errors.New(msg)
}

func (a *app) resolveAuto() (discovery.Device, error) {
	devs, scanErr := a.scanOnce()
	if len(devs) == 0 {
		msg := "没有发现设备。\n" + scanHints
		if scanErr != nil {
			msg = "mDNS 发现不可用：" + scanErr.Error() + "\n" + scanHints
		}
		return discovery.Device{}, errors.New(msg)
	}
	if len(devs) == 1 {
		return devs[0], nil
	}
	var paired []discovery.Device
	for _, d := range devs {
		if a.store.IsPaired(d.ID) {
			paired = append(paired, d)
		}
	}
	if len(paired) == 1 {
		return paired[0], nil
	}
	if !a.stdinIsTTY {
		return discovery.Device{}, fmt.Errorf("发现了多台设备，请用设备名或 IP 指定其中一个：\n%s", deviceLines(devs, a.store))
	}
	sort.Slice(devs, func(i, j int) bool { return devs[i].Name < devs[j].Name })
	return tui.PickDevice(a.ctx, devs, a.store)
}

// dial 连接手机；非 Pair 模式下未配对会返回 pairing.ErrNotPaired。
func (a *app) dial(dev discovery.Device, pair bool, prompt client.PromptCodeFunc) (*client.Conn, error) {
	return client.Dial(a.ctx, client.Options{
		Store:      a.store,
		Device:     dev,
		Pair:       pair,
		PromptCode: prompt,
		Notify: func(s string) {
			if a.stderrIsTTY {
				fmt.Fprintln(os.Stderr, "· "+s)
			}
		},
	})
}

// promptCode 在终端里向用户要手机上显示的配对码。
func (a *app) promptCode(dev discovery.Device) client.PromptCodeFunc {
	return func(ctx context.Context, p client.CodePrompt) (string, error) {
		name := p.DeviceName()
		if name == "" {
			name = dev.Name
		}
		fmt.Fprintf(os.Stderr, "\n手机「%s」上显示了配对请求。\n", name)
		fmt.Fprintln(os.Stderr, "请查看手机通知（或 LanMate 界面）里的 6 位配对码，60 秒内有效。")
		for try := 0; try < 3; try++ {
			code, err := readLine(ctx, "配对码: ")
			if err != nil {
				return "", err
			}
			code = strings.TrimSpace(code)
			if len(code) == 6 && allDigits(code) {
				return code, nil
			}
			fmt.Fprintln(os.Stderr, "配对码应为 6 位数字。")
		}
		return "", errors.New("配对码输入无效")
	}
}

// readLine 读一行输入；ctx 结束（Ctrl+C）时立即返回。
func readLine(ctx context.Context, prompt string) (string, error) {
	fmt.Fprint(os.Stderr, prompt)
	type result struct {
		line string
		err  error
	}
	ch := make(chan result, 1)
	go func() {
		line, err := bufio.NewReader(os.Stdin).ReadString('\n')
		ch <- result{line, err}
	}()
	select {
	case r := <-ch:
		if r.err != nil && r.line == "" {
			return "", r.err
		}
		return strings.TrimRight(r.line, "\r\n"), nil
	case <-ctx.Done():
		fmt.Fprintln(os.Stderr)
		return "", ctx.Err()
	}
}

func runTUI(cmd *cobra.Command, _ []string) error {
	if !isTTY(os.Stdin) || !isTTY(os.Stdout) {
		return errors.New("交互界面需要在终端中运行。非交互场景请使用子命令：\n  lanmate scan        发现设备\n  lanmate pair        配对\n  lanmate shell       打开手机 shell\n  lanmate cp          传输文件\n  lanmate clip        剪贴板同步\n查看完整帮助：lanmate --help")
	}
	a, err := openApp(cmd)
	if err != nil {
		return err
	}
	// TUI 自己处理 Ctrl+C（先中断进行中的连接，再退出），所以用独立的 ctx。
	return tui.Run(context.Background(), tui.Options{Store: a.store})
}
