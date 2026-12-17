package main

import (
	"os"
	"testing"

	"github.com/MelodyLucien/lanmate/internal/discovery"
	"github.com/MelodyLucien/lanmate/internal/pairing"
)

func TestSplitRemote(t *testing.T) {
	cases := []struct {
		in, device, path string
		ok               bool
	}{
		{"Pixel 8:/sdcard/Download/", "Pixel 8", "/sdcard/Download/", true},
		{"192.168.1.23:/sdcard/a.txt", "192.168.1.23", "/sdcard/a.txt", true},
		{"192.168.1.23:4422:/sdcard/a.txt", "192.168.1.23:4422", "/sdcard/a.txt", true},
		{"[fe80::1%wlan0]:/sdcard", "[fe80::1%wlan0]", "/sdcard", true},
		{"[fe80::1]:4422:/sdcard", "[fe80::1]:4422", "/sdcard", true},
		{"Pixel:Download/a.txt", "Pixel", "Download/a.txt", true},
		{"Pixel:", "Pixel", "", true},
		{"./local/file.txt", "", "", false},
	}
	for _, c := range cases {
		dev, p, ok := splitRemote(c.in)
		if ok != c.ok || dev != c.device || p != c.path {
			t.Errorf("splitRemote(%q) = (%q, %q, %v)，期望 (%q, %q, %v)", c.in, dev, p, ok, c.device, c.path, c.ok)
		}
	}
}

func TestTargetClassification(t *testing.T) {
	for _, s := range []string{"192.168.1.23", "10.0.0.2:4422", "[fe80::1]", "fe80::1", "[fd00::5]:2200"} {
		if !isIPTarget(s) {
			t.Errorf("%q 应被识别为 IP 目标", s)
		}
	}
	for _, s := range []string{"Pixel 8", "Galaxy-S21", "my-pc"} {
		if isIPTarget(s) {
			t.Errorf("%q 不应被识别为 IP 目标", s)
		}
	}
	for _, s := range []string{"myphone.local", "myphone.local:4422", "phone.home:4422"} {
		if !isHostTarget(s) {
			t.Errorf("%q 应被识别为主机名目标", s)
		}
	}
	if isHostTarget("Pixel 8") {
		t.Error("带空格的设备名不是主机名")
	}
}

func TestStoredTarget(t *testing.T) {
	d := pairing.Device{ID: "x", Name: "Pixel 8", Addr: "192.168.1.23:4422"}
	got := storedTarget(d)
	if got.Addr() != "192.168.1.23:4422" || got.Source != discovery.SourceStored || got.ID != "x" {
		t.Errorf("storedTarget = %+v", got)
	}
	if got := storedTarget(pairing.Device{Name: "P", Addr: "bad"}); got.Addrs[0] != "bad" || got.Port != discovery.DefaultPort {
		t.Errorf("地址缺端口时应用默认端口，实际 %+v", got)
	}
}

func TestDisplayWidth(t *testing.T) {
	if got := displayWidth("Pixel 8"); got != 7 {
		t.Errorf("displayWidth = %d", got)
	}
	if got := displayWidth("手机"); got != 4 {
		t.Errorf("中文应按 2 列计算，实际 %d", got)
	}
}

func TestParseCpArgsDirection(t *testing.T) {
	// 用真实存在的本地路径，避免 os.Stat 失败导致误判
	f, err := os.CreateTemp(t.TempDir(), "lanmate-cp-*")
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
	local := f.Name()

	up, err := parseCpArgs([]string{local, "Pixel 8:/sdcard/a.txt"})
	if err != nil {
		t.Fatalf("上传解析失败: %v", err)
	}
	if !up.upload {
		t.Errorf("本地在前应为上传，实际 upload=%v", up.upload)
	}
	if up.local != local || up.remote != "/sdcard/a.txt" || up.deviceArg != "Pixel 8" {
		t.Errorf("上传解析结果 = %+v", up)
	}

	down, err := parseCpArgs([]string{"Pixel 8:/sdcard/a.txt", local})
	if err != nil {
		t.Fatalf("下载解析失败: %v", err)
	}
	if down.upload {
		t.Errorf("本地在后应为下载，实际 upload=%v", down.upload)
	}
	if down.local != local || down.remote != "/sdcard/a.txt" || down.deviceArg != "Pixel 8" {
		t.Errorf("下载解析结果 = %+v", down)
	}
}
