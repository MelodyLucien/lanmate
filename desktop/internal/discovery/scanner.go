// Package discovery 负责发现局域网内的 LanMate 手机：基于纯 Go 的 mDNS 浏览
// （_lanmate._tcp，不依赖 Avahi daemon），以及按 IP 手动直连时的目标解析。
package discovery

import (
	"context"
	"fmt"
	"net"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/grandcat/zeroconf"
)

const (
	// ServiceType 是 LanMate 的 mDNS 服务类型。
	ServiceType = "_lanmate._tcp"
	// ServiceDomain 是浏览的 DNS-SD 域。
	ServiceDomain = "local."
	// DefaultPort 是手机端 SSH 服务的约定端口。
	DefaultPort = 4422

	// browseCycle 是一轮 browse 的时长。zeroconf 在一轮内对每个服务只上报一次，
	// 所以定期开新一轮，让仍在广播的设备刷新“最近可见”时间。
	browseCycle = 30 * time.Second
	// staleAfter 之后仍未被重新上报的设备视为离线。
	staleAfter = 75 * time.Second
)

// Source 标记设备是怎么被发现的。
type Source string

const (
	SourceMDNS   Source = "mdns"   // mDNS 发现
	SourceManual Source = "manual" // 用户手动输入的地址
	SourceStored Source = "stored" // 来自本机配对记录里保存的地址
)

// Device 是一台被发现（或手动指定）的手机。
type Device struct {
	// ID 是手机主机公钥的指纹（mDNS TXT 记录的 id 字段），与 pairing.Device.ID 相同；
	// 手机没有公告或手动添加时为空。
	ID     string
	Name   string   // 设备名（mDNS 实例名，或手动输入的地址）
	Addrs  []string // 主机地址，IPv4 在前
	Port   int
	Source Source
	TTL    time.Duration
	Seen   time.Time // 最近一次被 mDNS 上报的时间
}

// Endpoints 返回按优先级排列的连接地址（host:port）。
func (d Device) Endpoints() []string {
	if len(d.Addrs) == 0 {
		return nil
	}
	port := d.Port
	if port <= 0 {
		port = DefaultPort
	}
	out := make([]string, 0, len(d.Addrs))
	for _, a := range d.Addrs {
		out = append(out, net.JoinHostPort(a, strconv.Itoa(port)))
	}
	return out
}

// Addr 返回首选连接地址。
func (d Device) Addr() string {
	if eps := d.Endpoints(); len(eps) > 0 {
		return eps[0]
	}
	return ""
}

// DisplayAddr 返回用于界面展示的地址。
func (d Device) DisplayAddr() string {
	if a := d.Addr(); a != "" {
		return a
	}
	return "地址未知"
}

// Scanner 持续浏览局域网内的 _lanmate._tcp 服务，并维护当前在线设备列表。
type Scanner struct {
	mu      sync.Mutex
	devices map[string]Device // key：小写实例名
	changed chan struct{}
	started bool
	cancel  context.CancelFunc
	done    chan struct{}
	err     error
}

// NewScanner 创建扫描器。实际的多播套接字在 Start 时才会打开。
func NewScanner() *Scanner {
	return &Scanner{
		devices: make(map[string]Device),
		changed: make(chan struct{}, 1),
		done:    make(chan struct{}),
	}
}

// Start 在后台开始持续浏览；重复调用无效果。
func (s *Scanner) Start(ctx context.Context) {
	s.mu.Lock()
	if s.started {
		s.mu.Unlock()
		return
	}
	s.started = true
	runCtx, cancel := context.WithCancel(ctx)
	s.cancel = cancel
	s.mu.Unlock()
	go s.run(runCtx)
}

// Stop 停止浏览并释放套接字。
func (s *Scanner) Stop() {
	s.mu.Lock()
	cancel := s.cancel
	s.mu.Unlock()
	if cancel != nil {
		cancel()
		<-s.done
	}
}

// Err 返回浏览过程中发生的第一个错误（例如没有任何多播网络接口）。
func (s *Scanner) Err() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.err
}

// Changes 在设备列表发生变化时收到一个信号（已合并）。
func (s *Scanner) Changes() <-chan struct{} { return s.changed }

// List 返回当前在线设备，按名称排序；同一 ID 只保留最近可见的条目。
func (s *Scanner) List() []Device {
	s.mu.Lock()
	defer s.mu.Unlock()
	byKey := make(map[string]Device, len(s.devices))
	for _, d := range s.devices {
		if len(d.Addrs) == 0 {
			continue
		}
		key := "name:" + strings.ToLower(d.Name)
		if d.ID != "" {
			key = "id:" + d.ID
		}
		if prev, ok := byKey[key]; ok && prev.Seen.After(d.Seen) {
			continue
		}
		byKey[key] = d
	}
	out := make([]Device, 0, len(byKey))
	for _, d := range byKey {
		out = append(out, d)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Name != out[j].Name {
			return out[i].Name < out[j].Name
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// Lookup 按名称查找已发现的设备（不区分大小写）。
func (s *Scanner) Lookup(name string) (Device, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.devices[strings.ToLower(name)]
	if !ok || len(d.Addrs) == 0 {
		return Device{}, false
	}
	return d, true
}

func (s *Scanner) run(ctx context.Context) {
	defer close(s.done)
	r, err := zeroconf.NewResolver()
	if err != nil {
		s.setErr(fmt.Errorf("启动 mDNS 发现: %w", err))
		return
	}
	for {
		s.browseCycle(ctx, r)
		if ctx.Err() != nil {
			return
		}
	}
}

// browseCycle 浏览一轮，并把超时未刷新的设备剔除。
func (s *Scanner) browseCycle(ctx context.Context, r *zeroconf.Resolver) {
	entries := make(chan *zeroconf.ServiceEntry)
	cctx, cancel := context.WithTimeout(ctx, browseCycle)
	defer cancel()
	if err := r.Browse(cctx, ServiceType, ServiceDomain, entries); err != nil {
		s.setErr(fmt.Errorf("浏览 %s: %w", ServiceType, err))
		time.Sleep(2 * time.Second)
		return
	}
	for e := range entries {
		s.absorb(e)
	}
	s.expire()
}

func (s *Scanner) absorb(e *zeroconf.ServiceEntry) {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := strings.ToLower(e.Instance)
	if e.TTL == 0 { // 对方下线时发出的 goodbye
		if _, ok := s.devices[key]; ok {
			delete(s.devices, key)
			s.notifyLocked()
		}
		return
	}
	d, ok := s.devices[key]
	changed := !ok
	set := func(diff bool) {
		if diff {
			changed = true
		}
	}
	set(d.Name != e.Instance)
	d.Name = e.Instance
	id := deviceID(e.Text)
	set(d.ID != id)
	d.ID = id
	set(d.Port != e.Port)
	d.Port = e.Port
	addrs := addresses(e)
	set(!sameStrings(d.Addrs, addrs))
	d.Addrs = addrs
	d.Source = SourceMDNS
	d.TTL = time.Duration(e.TTL) * time.Second
	d.Seen = time.Now()
	s.devices[key] = d
	if changed {
		s.notifyLocked()
	}
}

func (s *Scanner) expire() {
	s.mu.Lock()
	defer s.mu.Unlock()
	deadline := time.Now().Add(-staleAfter)
	removed := false
	for k, d := range s.devices {
		if d.Seen.Before(deadline) {
			delete(s.devices, k)
			removed = true
		}
	}
	if removed {
		s.notifyLocked()
	}
}

func (s *Scanner) notifyLocked() {
	select {
	case s.changed <- struct{}{}:
	default:
	}
}

func (s *Scanner) setErr(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err == nil {
		s.err = err
	}
}

// deviceID 从 TXT 记录里取 id 字段，格式不对时视为没有。
func deviceID(txt []string) string {
	id := txtValue(txt, "id")
	if len(id) != 64 {
		return ""
	}
	for _, c := range id {
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return ""
		}
	}
	return strings.ToLower(id)
}

func txtValue(txt []string, key string) string {
	for _, t := range txt {
		if strings.HasPrefix(t, key+"=") {
			return t[len(key)+1:]
		}
	}
	return ""
}

// addresses 把 mDNS 条目里的地址整理成优先级列表：IPv4 在前，链路本地地址垫底。
func addresses(e *zeroconf.ServiceEntry) []string {
	v4 := make([]string, 0, len(e.AddrIPv4))
	for _, ip := range e.AddrIPv4 {
		v4 = append(v4, ip.String())
	}
	v6 := make([]string, 0, len(e.AddrIPv6))
	for _, ip := range e.AddrIPv6 {
		v6 = append(v6, ip.String())
	}
	rank := func(ip string) int {
		parsed := net.ParseIP(ip)
		switch {
		case parsed == nil:
			return 3
		case parsed.IsLoopback():
			return 2
		case parsed.IsLinkLocalUnicast() || parsed.IsLinkLocalMulticast():
			return 1
		default:
			return 0
		}
	}
	sort.SliceStable(v4, func(i, j int) bool { return rank(v4[i]) < rank(v4[j]) })
	sort.SliceStable(v6, func(i, j int) bool { return rank(v6[i]) < rank(v6[j]) })
	return dedupeStrings(append(append([]string{}, v4...), v6...))
}

// Scan 浏览 duration 这么久后返回发现的设备；ctx 提前结束时立即返回已发现的部分。
func Scan(ctx context.Context, duration time.Duration) ([]Device, error) {
	s := NewScanner()
	s.Start(ctx)
	defer s.Stop()
	t := time.NewTimer(duration)
	defer t.Stop()
	select {
	case <-t.C:
	case <-ctx.Done():
	}
	return s.List(), s.Err()
}

// ParseTarget 解析 "<host>[:<port>]" 形式的手动连接目标（IPv6 用方括号，
// 如 [fe80::1]:4422），返回一个 SourceManual 设备。
func ParseTarget(arg string) (Device, error) {
	arg = strings.TrimSpace(arg)
	if arg == "" {
		return Device{}, fmt.Errorf("地址为空")
	}
	host, portStr := arg, ""
	if h, p, err := net.SplitHostPort(arg); err == nil {
		host, portStr = h, p
	}
	host = strings.Trim(host, "[]")
	if host == "" {
		return Device{}, fmt.Errorf("无法解析地址 %q", arg)
	}
	port := DefaultPort
	if portStr != "" {
		n, err := strconv.Atoi(portStr)
		if err != nil || n < 1 || n > 65535 {
			return Device{}, fmt.Errorf("端口 %q 无效", portStr)
		}
		port = n
	}
	if net.ParseIP(host) == nil && !isHostnameLike(host) {
		return Device{}, fmt.Errorf("无法解析地址 %q", arg)
	}
	return Device{Name: arg, Addrs: []string{host}, Port: port, Source: SourceManual}, nil
}

// isHostnameLike 粗略判断是否像主机名（字母、数字、连字符、点）。
func isHostnameLike(s string) bool {
	if len(s) > 253 {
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

func sameStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func dedupeStrings(in []string) []string {
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, s := range in {
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out
}
