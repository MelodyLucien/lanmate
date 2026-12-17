package pairing

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
)

func testKey(t *testing.T) ssh.PublicKey {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	pub, err := ssh.NewPublicKey(&k.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	return pub
}

func TestOpenCreatesKeyAndFiles(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "lanmate")
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if s.ClientSigner() == nil {
		t.Fatal("应生成客户端密钥")
	}
	if s.LocalName() == "" {
		t.Fatal("本机名称不应为空")
	}
	fi, err := os.Stat(filepath.Join(dir, clientKeyFile))
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Errorf("私钥权限应为 0600，实际 %o", fi.Mode().Perm())
	}
	// 重新打开应得到同一把密钥
	again, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if Fingerprint(again.ClientPublicKey()) != Fingerprint(s.ClientPublicKey()) {
		t.Fatal("重新打开后客户端密钥发生了变化")
	}
}

func TestRememberListForgetAndKnownHosts(t *testing.T) {
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	phone := testKey(t)
	d := Device{Name: "Pixel 8", HostKey: AuthorizeKey(phone), Addr: "192.168.1.23:4422"}
	if err := s.Remember(d); err != nil {
		t.Fatal(err)
	}
	got, ok := s.Get(HostKeyID(phone))
	if !ok || got.Name != "Pixel 8" || got.PairedAt.IsZero() {
		t.Fatalf("Get = %+v, %v", got, ok)
	}
	if byName, ok := s.FindByName("pixel 8"); !ok || byName.ID != HostKeyID(phone) {
		t.Fatal("FindByName 应不区分大小写")
	}
	if byHost, ok := s.FindByHost("192.168.1.23"); !ok || byHost.ID != HostKeyID(phone) {
		t.Fatal("FindByHost 应按地址主机部分命中")
	}
	if !s.IsPaired(HostKeyID(phone)) {
		t.Fatal("IsPaired")
	}
	if s.IsPaired("") {
		t.Fatal("空 ID 不应视为已配对")
	}

	data, err := os.ReadFile(filepath.Join(dir, knownHostsFile))
	if err != nil {
		t.Fatal(err)
	}
	want := "lanmate-" + HostKeyID(phone) + ",[192.168.1.23]:4422 " + AuthorizeKey(phone)
	if !strings.Contains(string(data), want) {
		t.Errorf("known_hosts 应包含 %q\n实际:\n%s", want, data)
	}

	// Touch 更新地址并重写 known_hosts
	if err := s.Touch(HostKeyID(phone), "10.0.0.5:4422"); err != nil {
		t.Fatal(err)
	}
	data, _ = os.ReadFile(filepath.Join(dir, knownHostsFile))
	if !strings.Contains(string(data), "[10.0.0.5]:4422") {
		t.Errorf("Touch 后 known_hosts 未更新:\n%s", data)
	}

	// 重新加载
	re, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(re.List()) != 1 || re.List()[0].Addr != "10.0.0.5:4422" {
		t.Fatalf("重新加载后的设备 = %+v", re.List())
	}

	if err := s.Forget(HostKeyID(phone)); err != nil {
		t.Fatal(err)
	}
	if len(s.List()) != 0 || s.IsPaired(HostKeyID(phone)) {
		t.Fatal("Forget 后不应残留设备")
	}
	data, _ = os.ReadFile(filepath.Join(dir, knownHostsFile))
	if strings.Contains(string(data), "lanmate-") {
		t.Errorf("Forget 后 known_hosts 不应残留设备行:\n%s", data)
	}
}

func TestRememberRejectsMismatchedID(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Remember(Device{ID: "deadbeef", HostKey: AuthorizeKey(testKey(t))}); err == nil {
		t.Fatal("ID 与主机密钥不符时应报错")
	}
}

func TestHostKeyCallback(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	phone, other := testKey(t), testKey(t)
	addr := "192.168.1.23:4422"

	// 未知设备：非配对模式拒绝，配对模式放行（TOFU）
	if err := s.HostKeyCallback("", false)(addr, nil, phone); err == nil {
		t.Fatal("未知设备在非配对模式下应被拒绝")
	}
	if err := s.HostKeyCallback("", true)(addr, nil, phone); err != nil {
		t.Fatalf("配对模式应放行未知设备: %v", err)
	}

	if err := s.Remember(Device{Name: "Pixel 8", HostKey: AuthorizeKey(phone), Addr: addr}); err != nil {
		t.Fatal(err)
	}
	if err := s.HostKeyCallback(HostKeyID(phone), false)(addr, nil, phone); err != nil {
		t.Fatalf("已配对设备应通过: %v", err)
	}
	// 同一地址换了密钥：非配对模式报不一致
	if err := s.HostKeyCallback("", false)(addr, nil, other); err == nil {
		t.Fatal("同地址不同主机密钥应报 ErrHostKeyMismatch")
	}
	// 配对模式放行但给出告警
	if err := s.HostKeyCallback("", true)(addr, nil, other); err != nil {
		t.Fatalf("配对模式应放行: %v", err)
	}
	if w := s.TakeWarning(); !strings.Contains(w, "Pixel 8") {
		t.Errorf("应产生提及旧设备的告警，实际 %q", w)
	}
	if w := s.TakeWarning(); w != "" {
		t.Errorf("告警取走后应清空，实际 %q", w)
	}
	// mDNS 公告的 ID 与实际密钥不符
	if err := s.HostKeyCallback(HostKeyID(other), true)(addr, nil, phone); err == nil {
		t.Fatal("公告 ID 与主机密钥不符应报错")
	}
}

func TestLocalNameFromEnv(t *testing.T) {
	host, _ := os.Hostname()
	name := localName()
	if name == "" {
		t.Fatal("名称为空")
	}
	if !strings.HasPrefix(strings.ToLower(host), strings.ToLower(name[:1])) && name != "pc" {
		t.Errorf("localName=%q 与主机名 %q 无关", name, host)
	}
}
