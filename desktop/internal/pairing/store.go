// Package pairing 管理桌面端的配对状态：已配对设备、手机主机密钥指纹
// （known_hosts）以及本机向手机证明身份用的客户端密钥。
//
// 数据目录默认是 ~/.config/lanmate/（遵循 XDG_CONFIG_HOME）：
//
//	client_key      本机 SSH 客户端私钥（ECDSA P-256，0600）
//	client_key.pub  对应公钥
//	devices.json    已配对设备（名称、ID、主机密钥、最近地址）
//	known_hosts     手机主机密钥，OpenSSH known_hosts 格式，可直接配合标准 ssh 使用
package pairing

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"
)

const (
	// DefaultPort 是手机端 LanMate SSH 服务的约定端口。
	DefaultPort = 4422

	devicesFile    = "devices.json"
	knownHostsFile = "known_hosts"
	clientKeyFile  = "client_key"
)

var (
	// ErrNotPaired 表示目标设备未配对（或配对已被手机端撤销）。
	ErrNotPaired = errors.New("设备未配对")
	// ErrHostKeyMismatch 表示手机主机密钥与已保存的指纹不一致。
	ErrHostKeyMismatch = errors.New("设备主机密钥与已保存的指纹不一致")
)

// Device 是一台已配对的手机。
type Device struct {
	// ID 是设备的稳定标识：SHA-256(主机公钥) 的十六进制。手机端把它公告在
	// mDNS TXT 记录的 id 字段里，所以改名、换 IP 都不会影响识别。
	ID       string    `json:"id"`
	Name     string    `json:"name"`
	HostKey  string    `json:"hostKey"` // authorized_keys 格式：<类型> <base64>
	Addr     string    `json:"addr"`    // 最近一次成功连接的 host:port
	PairedAt time.Time `json:"pairedAt"`
}

type devicesDoc struct {
	Version int      `json:"version"`
	Devices []Device `json:"devices"`
}

// Store 是 ~/.config/lanmate/ 下的配对存储，所有方法并发安全。
type Store struct {
	dir string

	mu        sync.Mutex
	devices   []Device
	signer    ssh.Signer
	localName string
	warning   string // HostKeyCallback 产生的、待调用方取走的告警
}

// DefaultDir 返回默认数据目录（~/.config/lanmate）。
func DefaultDir() (string, error) {
	base, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, "lanmate"), nil
}

// Open 加载 dir 下的配对数据，必要时创建目录和客户端密钥。
func Open(dir string) (*Store, error) {
	if dir == "" {
		var err error
		if dir, err = DefaultDir(); err != nil {
			return nil, err
		}
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("创建数据目录 %s: %w", dir, err)
	}
	s := &Store{dir: dir, localName: localName()}
	if err := s.loadDevices(); err != nil {
		return nil, err
	}
	if err := s.loadOrCreateKey(); err != nil {
		return nil, err
	}
	return s, nil
}

// Dir 返回数据目录。
func (s *Store) Dir() string { return s.dir }

// LocalName 是本机在手机端「已配对设备」列表里显示的名字，同时用作 SSH 用户名。
func (s *Store) LocalName() string { return s.localName }

// ClientSigner 返回本机客户端签名密钥。
func (s *Store) ClientSigner() ssh.Signer { return s.signer }

// ClientPublicKey 返回本机客户端公钥。
func (s *Store) ClientPublicKey() ssh.PublicKey { return s.signer.PublicKey() }

// HostKeyID 用手机主机公钥推导稳定设备 ID：SHA-256(SSH 公钥编码) 的十六进制。
func HostKeyID(key ssh.PublicKey) string {
	sum := sha256.Sum256(key.Marshal())
	return hex.EncodeToString(sum[:])
}

// Fingerprint 返回 OpenSSH 风格指纹（SHA256:base64，无填充）。
func Fingerprint(key ssh.PublicKey) string {
	return ssh.FingerprintSHA256(key)
}

// AuthorizeKey 把公钥编码成 authorized_keys 的一行。
func AuthorizeKey(key ssh.PublicKey) string {
	return key.Type() + " " + base64.StdEncoding.EncodeToString(key.Marshal())
}

// ParseAuthorizedKey 解析 authorized_keys 格式的一行。
func ParseAuthorizedKey(line string) (ssh.PublicKey, error) {
	key, _, _, _, err := ssh.ParseAuthorizedKey([]byte(strings.TrimSpace(line) + "\n"))
	if err != nil {
		return nil, err
	}
	return key, nil
}

// List 返回全部已配对设备，按名称排序。
func (s *Store) List() []Device {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := append([]Device(nil), s.devices...)
	return out
}

// Get 按 ID 查找设备。
func (s *Store) Get(id string) (Device, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, d := range s.devices {
		if d.ID == id {
			return d, true
		}
	}
	return Device{}, false
}

// FindByName 按名称查找设备（不区分大小写）。
func (s *Store) FindByName(name string) (Device, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, d := range s.devices {
		if strings.EqualFold(d.Name, name) {
			return d, true
		}
	}
	return Device{}, false
}

// FindByHost 按最近一次连接地址的主机部分查找设备，用于判断手动输入的 IP 是否已配对。
func (s *Store) FindByHost(host string) (Device, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.findByHostLocked(host)
}

// Remember 登记一台设备（新增或更新），并同步重写 known_hosts。
func (s *Store) Remember(d Device) error {
	key, err := ParseAuthorizedKey(d.HostKey)
	if err != nil {
		return fmt.Errorf("主机密钥无效: %w", err)
	}
	if d.ID != "" && d.ID != HostKeyID(key) {
		return errors.New("设备 ID 与主机密钥不匹配")
	}
	d.ID = HostKeyID(key)
	d.HostKey = AuthorizeKey(key)
	d.Name = strings.TrimSpace(d.Name)
	if d.Name == "" {
		d.Name = "未命名设备"
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	replaced := false
	for i := range s.devices {
		if s.devices[i].ID == d.ID {
			d.PairedAt = s.devices[i].PairedAt // 保留首次配对时间
			s.devices[i] = d
			replaced = true
			break
		}
	}
	if !replaced {
		if d.PairedAt.IsZero() {
			d.PairedAt = time.Now()
		}
		s.devices = append(s.devices, d)
	}
	sort.Slice(s.devices, func(i, j int) bool {
		if s.devices[i].Name != s.devices[j].Name {
			return s.devices[i].Name < s.devices[j].Name
		}
		return s.devices[i].ID < s.devices[j].ID
	})
	return s.persistLocked()
}

// Touch 更新设备最近一次成功连接的地址。
func (s *Store) Touch(id, addr string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.devices {
		if s.devices[i].ID == id {
			if s.devices[i].Addr == addr {
				return nil
			}
			s.devices[i].Addr = addr
			return s.persistLocked()
		}
	}
	return nil
}

// Forget 删除一台设备的配对记录。注意这只是本机忘记对方，不会解除手机端的信任。
func (s *Store) Forget(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	kept := s.devices[:0]
	for _, d := range s.devices {
		if d.ID != id {
			kept = append(kept, d)
		}
	}
	s.devices = kept
	return s.persistLocked()
}

// TakeWarning 返回并清除 HostKeyCallback 最近一次产生的告警。
func (s *Store) TakeWarning() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	w := s.warning
	s.warning = ""
	return w
}

// HostKeyCallback 返回 SSH 客户端使用的主机密钥校验函数。
//
//   - expectedID 非空时（来自 mDNS TXT 的 id），连接到的主机密钥必须与之相符；
//   - 已保存的设备必须与保存的密钥完全一致；
//   - 未知设备只在 allowNew（配对模式）下放行，由调用方在配对成功后 Remember。
func (s *Store) HostKeyCallback(expectedID string, allowNew bool) ssh.HostKeyCallback {
	return func(hostname string, remote net.Addr, key ssh.PublicKey) error {
		id := HostKeyID(key)
		if expectedID != "" && expectedID != id {
			return fmt.Errorf("%w：mDNS 公告的设备 ID 与实际主机密钥不符", ErrHostKeyMismatch)
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		for _, d := range s.devices {
			if d.ID != id {
				continue
			}
			stored, err := ParseAuthorizedKey(d.HostKey)
			if err != nil || !bytes.Equal(stored.Marshal(), key.Marshal()) {
				return fmt.Errorf("%w：%s 的主机密钥已变化", ErrHostKeyMismatch, d.Name)
			}
			return nil
		}
		if expectedID == "" {
			// 按 IP 直连时地址可能被另一台设备占用，或手机重装后换了主机密钥。
			if other, ok := s.findByHostLocked(hostname); ok {
				msg := fmt.Sprintf("地址 %s 上已保存的设备是「%s」，但本次连接的主机密钥不同（手机重装过 App，或 IP 被其他设备占用）", hostnameOnly(hostname), other.Name)
				if !allowNew {
					return fmt.Errorf("%w：%s", ErrHostKeyMismatch, msg)
				}
				s.warning = msg + "，本次配对会将其替换。"
			}
		}
		if !allowNew {
			return fmt.Errorf("%w：请先运行 lanmate pair 配对", ErrNotPaired)
		}
		return nil
	}
}

// IsPaired 判断给定 ID 的设备是否已配对。
func (s *Store) IsPaired(id string) bool {
	if id == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, d := range s.devices {
		if d.ID == id {
			return true
		}
	}
	return false
}

// findByHostLocked 按地址主机部分查找设备（须持锁）。
func (s *Store) findByHostLocked(addr string) (Device, bool) {
	host := hostnameOnly(addr)
	for _, d := range s.devices {
		if hostnameOnly(d.Addr) == host {
			return d, true
		}
	}
	return Device{}, false
}

func hostnameOnly(addr string) string {
	if h, _, err := net.SplitHostPort(addr); err == nil {
		return h
	}
	return addr
}

func (s *Store) loadDevices() error {
	data, err := os.ReadFile(filepath.Join(s.dir, devicesFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("读取 %s: %w", devicesFile, err)
	}
	var f devicesDoc
	if len(bytes.TrimSpace(data)) == 0 {
		return nil
	}
	if err := json.Unmarshal(data, &f); err != nil {
		return fmt.Errorf("解析 %s: %w", devicesFile, err)
	}
	s.devices = f.Devices
	return nil
}

// persistLocked 写出 devices.json，并按 OpenSSH 格式重建 known_hosts（须持锁）。
func (s *Store) persistLocked() error {
	data, err := json.MarshalIndent(devicesDoc{Version: 1, Devices: s.devices}, "", "  ")
	if err != nil {
		return err
	}
	if err := writeFileAtomic(filepath.Join(s.dir, devicesFile), append(data, '\n'), 0o600); err != nil {
		return err
	}

	var b strings.Builder
	b.WriteString("# LanMate known_hosts —— 由 lanmate 自动维护\n")
	b.WriteString("# 格式与 OpenSSH 一致，可直接用于：ssh -p 4422 -o UserKnownHostsFile=~/.config/lanmate/known_hosts <用户>@<手机IP>\n")
	for _, d := range s.devices {
		patterns := []string{"lanmate-" + d.ID}
		if d.Addr != "" {
			patterns = append(patterns, knownHostPattern(d.Addr))
		}
		fmt.Fprintf(&b, "%s %s\n", strings.Join(patterns, ","), d.HostKey)
	}
	return writeFileAtomic(filepath.Join(s.dir, knownHostsFile), []byte(b.String()), 0o644)
}

// knownHostPattern 把 host:port 转成 OpenSSH known_hosts 的匹配模式。
func knownHostPattern(addr string) string {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return addr
	}
	if port == "22" {
		return host
	}
	return "[" + host + "]:" + port
}

// loadOrCreateKey 加载本机客户端密钥，不存在时生成。
//
// 选用 ECDSA P-256 而不是 Ed25519：Android 8+ 自带的 JCA 提供者就能校验
// ECDSA 签名，手机端不需要额外捆绑密码学库。
func (s *Store) loadOrCreateKey() error {
	path := filepath.Join(s.dir, clientKeyFile)
	if data, err := os.ReadFile(path); err == nil {
		block, _ := pem.Decode(data)
		if block == nil {
			return fmt.Errorf("%s 不是有效的 PEM 私钥", path)
		}
		k, err := x509.ParseECPrivateKey(block.Bytes)
		if err != nil {
			return fmt.Errorf("解析 %s: %w", path, err)
		}
		signer, err := ssh.NewSignerFromKey(k)
		if err != nil {
			return fmt.Errorf("加载 %s: %w", path, err)
		}
		s.signer = signer
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return fmt.Errorf("生成客户端密钥: %w", err)
	}
	der, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return err
	}
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: der})
	if err := writeFileAtomic(path, pemBytes, 0o600); err != nil {
		return err
	}
	signer, err := ssh.NewSignerFromKey(key)
	if err != nil {
		return err
	}
	// 公钥文件只是方便用户查看，写失败不影响使用。
	_ = os.WriteFile(path+".pub", ssh.MarshalAuthorizedKey(signer.PublicKey()), 0o644)
	s.signer = signer
	return nil
}

func localName() string {
	host, err := os.Hostname()
	if err != nil {
		return "pc"
	}
	short := strings.SplitN(host, ".", 2)[0]
	var b strings.Builder
	for _, r := range short {
		// 主机名只保留可见 ASCII，避免把控制字符带进 SSH 用户名。
		if r > ' ' && r < 0x7f {
			b.WriteRune(r)
		}
	}
	name := b.String()
	if len(name) > 64 {
		name = name[:64]
	}
	if name == "" {
		name = "pc"
	}
	return name
}

// writeFileAtomic 先写临时文件再 rename，避免中断留下半截文件。
func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName) // rename 成功后是空操作
	if err := tmp.Chmod(perm); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}
