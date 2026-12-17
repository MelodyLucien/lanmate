package client

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/MelodyLucien/lanmate/internal/discovery"
	"github.com/MelodyLucien/lanmate/internal/pairing"
)

// TestKotlinFakePhoneClipboard 是与 Android 端（或桌面 JVM 上的 runFakePhone 伪手机）
// 的端到端剪贴板联调测试。需要两个环境变量，缺省跳过，不影响常规 CI：
//
//	LANMATE_FAKE_PHONE=127.0.0.1:14422   伪手机地址
//	LANMATE_E2E_DIR=/tmp/lanmate-e2e     已完成配对的桌面端数据目录
//
// 启动伪手机：cd android && ./gradlew :app:runFakePhone --args="14422"
func TestKotlinFakePhoneClipboard(t *testing.T) {
	addr := os.Getenv("LANMATE_FAKE_PHONE")
	dir := os.Getenv("LANMATE_E2E_DIR")
	if addr == "" || dir == "" {
		t.Skip("未配置 LANMATE_FAKE_PHONE / LANMATE_E2E_DIR，跳过与伪手机的联调")
	}

	store, err := pairing.Open(dir)
	if err != nil {
		t.Fatalf("打开配对存储: %v", err)
	}
	dev := discovery.Device{
		Name:   "Kotlin-Test-Phone",
		Source: discovery.SourceManual,
		Port:   14422,
	}
	host := strings.Split(addr, ":")[0] // Endpoints() 会自己补端口
	dev.Addrs = []string{host}

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	conn, err := Connect(ctx, Options{Store: store, Device: dev, Timeout: 10 * time.Second})
	if err != nil {
		t.Fatalf("连接伪手机: %v", err)
	}
	defer conn.Close()

	cc, err := conn.OpenClipboard()
	if err != nil {
		t.Fatalf("打开剪贴板通道: %v", err)
	}

	// 1) 手机在通道建立时会先发 hello
	sawHello := make(chan string, 1)
	acked := make(chan string, 1)
	echoed := make(chan string, 1)

	go func() {
		for m := range cc.Messages() {
			switch m.Type {
			case TypeHello:
				select {
				case sawHello <- m.Device:
				default:
				}
			case TypeAck:
				select {
				case acked <- m.Status:
				default:
				}
			case TypeClipboard:
				select {
				case echoed <- m.Data:
				default:
				}
			}
		}
	}()

	select {
	case name := <-sawHello:
		if name == "" {
			t.Log("hello 未带设备名")
		}
		t.Logf("收到手机 hello：%s", name)
	case <-time.After(5 * time.Second):
		t.Fatal("5 秒内没收到手机的 hello")
	}

	// 2) 电脑 → 手机：推送一条剪贴板，期待 ok 回执
	probe := "lanmate-e2e-probe-" + time.Now().Format("150405")
	if err := cc.Send(Message{Type: TypeClipboard, Origin: OriginPC, Mime: MimeText, Data: probe}); err != nil {
		t.Fatalf("发送剪贴板: %v", err)
	}
	select {
	case status := <-acked:
		if status != "ok" {
			t.Fatalf("手机回执 = %s，期望 ok", status)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("5 秒内没收到手机回执")
	}

	// 3) 手机 → 电脑：伪手机每 30 秒推送一条「手机侧自动推送 …」
	select {
	case text := <-echoed:
		if !strings.HasPrefix(text, "手机侧自动推送") {
			t.Fatalf("手机推送了意外内容: %q", text)
		}
		t.Logf("收到手机剪贴板：%s", text)
	case <-time.After(35 * time.Second):
		t.Log("（35 秒内没有等到手机的周期推送，这一步依赖伪手机的 30 秒定时器）")
	}

	if err := cc.Close(); err != nil {
		t.Fatalf("关闭剪贴板通道: %v", err)
	}
}
