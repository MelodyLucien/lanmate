package discovery

import (
	"net"
	"strconv"
	"testing"
	"time"

	"github.com/grandcat/zeroconf"
)

func TestParseTarget(t *testing.T) {
	cases := []struct {
		in   string
		host string
		port int
		ok   bool
	}{
		{"192.168.1.23", "192.168.1.23", DefaultPort, true},
		{"192.168.1.23:4422", "192.168.1.23", 4422, true},
		{"10.0.0.2:2200", "10.0.0.2", 2200, true},
		{"[fe80::1]:4422", "fe80::1", 4422, true},
		{"[fe80::1]", "fe80::1", DefaultPort, true},
		{"fe80::1", "fe80::1", DefaultPort, true},
		{"myphone.local", "myphone.local", DefaultPort, true},
		{"myphone.local:5000", "myphone.local", 5000, true},
		{"", "", 0, false},
		{"192.168.1.23:0", "", 0, false},
		{"192.168.1.23:99999", "", 0, false},
		{"bad host!", "", 0, false},
	}
	for _, c := range cases {
		dev, err := ParseTarget(c.in)
		if c.ok != (err == nil) {
			t.Errorf("ParseTarget(%q) err=%v，期望 ok=%v", c.in, err, c.ok)
			continue
		}
		if !c.ok {
			continue
		}
		if dev.Addrs[0] != c.host || dev.Port != c.port || dev.Source != SourceManual {
			t.Errorf("ParseTarget(%q) = %+v", c.in, dev)
		}
		want := net.JoinHostPort(c.host, strconv.Itoa(c.port))
		if dev.Addr() != want {
			t.Errorf("ParseTarget(%q).Addr() = %q，期望 %q", c.in, dev.Addr(), want)
		}
	}
}

func TestDeviceIDFromTXT(t *testing.T) {
	good := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	if got := deviceID([]string{"v=1", "id=" + good}); got != good {
		t.Errorf("deviceID = %q", got)
	}
	if got := deviceID([]string{"v=1", "id=" + good[:32]}); got != "" {
		t.Error("长度不对的 id 应视为没有")
	}
	if got := deviceID([]string{"id=" + good[:63] + "z"}); got != "" {
		t.Error("非十六进制的 id 应视为没有")
	}
	if got := deviceID(nil); got != "" {
		t.Error("没有 TXT 记录时 id 应为空")
	}
}

func TestAddressesPrefersIPv4AndDemotesLinkLocal(t *testing.T) {
	e := &zeroconf.ServiceEntry{
		ServiceRecord: *zeroconf.NewServiceRecord("test", ServiceType, ServiceDomain),
		Port:          4422,
		AddrIPv4:      []net.IP{net.ParseIP("169.254.9.9"), net.ParseIP("192.168.1.23")},
		AddrIPv6:      []net.IP{net.ParseIP("fe80::1"), net.ParseIP("fd00::5")},
	}
	got := addresses(e)
	want := []string{"192.168.1.23", "169.254.9.9", "fd00::5", "fe80::1"}
	if len(got) != len(want) {
		t.Fatalf("addresses = %v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("addresses = %v，期望 %v", got, want)
		}
	}
}

func TestListDeduplicatesByIDKeepingFreshest(t *testing.T) {
	s := NewScanner()
	now := time.Now()
	s.devices["旧名字"] = Device{ID: "aaa", Name: "旧名字", Addrs: []string{"1.1.1.1"}, Port: 4422, Source: SourceMDNS, Seen: now.Add(-time.Minute)}
	s.devices["新名字"] = Device{ID: "aaa", Name: "新名字", Addrs: []string{"2.2.2.2"}, Port: 4422, Source: SourceMDNS, Seen: now}
	s.devices["另一台"] = Device{ID: "ccc", Name: "另一台", Addrs: []string{"3.3.3.3"}, Port: 4422, Source: SourceMDNS, Seen: now}
	got := s.List()
	if len(got) != 2 {
		t.Fatalf("同一 ID 的两行应合并为一行，实际 %+v", got)
	}
	var fresh *Device
	for i := range got {
		if got[i].ID == "aaa" {
			fresh = &got[i]
		}
	}
	if fresh == nil || fresh.Name != "新名字" || fresh.Addrs[0] != "2.2.2.2" {
		t.Fatalf("应保留最近可见的那一行，实际 %+v", got)
	}
}

func TestExpireRemovesStaleDevices(t *testing.T) {
	s := NewScanner()
	s.devices["x"] = Device{Name: "x", Addrs: []string{"1.1.1.1"}, Port: 4422, Source: SourceMDNS, Seen: time.Now().Add(-2 * staleAfter)}
	s.devices["y"] = Device{Name: "y", Addrs: []string{"1.1.1.2"}, Port: 4422, Source: SourceMDNS, Seen: time.Now()}
	s.expire()
	got := s.List()
	if len(got) != 1 || got[0].Name != "y" {
		t.Fatalf("expire 后 List = %+v", got)
	}
}

func TestGoodbyeRemovesDevice(t *testing.T) {
	s := NewScanner()
	s.absorb(&zeroconf.ServiceEntry{
		ServiceRecord: *zeroconf.NewServiceRecord("Pixel 8", ServiceType, ServiceDomain),
		Port:          4422,
		AddrIPv4:      []net.IP{net.ParseIP("192.168.1.23")},
		TTL:           120,
	})
	if len(s.List()) != 1 {
		t.Fatalf("应发现 1 台设备，实际 %+v", s.List())
	}
	s.absorb(&zeroconf.ServiceEntry{
		ServiceRecord: *zeroconf.NewServiceRecord("Pixel 8", ServiceType, ServiceDomain),
		TTL:           0, // goodbye
	})
	if got := s.List(); len(got) != 0 {
		t.Fatalf("收到 goodbye 后设备应消失，实际 %+v", got)
	}
}
