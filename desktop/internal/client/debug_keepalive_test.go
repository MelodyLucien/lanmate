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

// TestDebugKeepaliveSession 观察真机/伪手机上 SSH 会话 20 秒左右被断开的现象：
// 打印 keepalive 往返与会话关闭原因，定位断连发起方。
func TestDebugKeepaliveSession(t *testing.T) {
	addr := os.Getenv("LANMATE_FAKE_PHONE")
	dir := os.Getenv("LANMATE_E2E_DIR")
	if addr == "" || dir == "" {
		t.Skip("需要 LANMATE_FAKE_PHONE / LANMATE_E2E_DIR")
	}
	store, err := pairing.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	dev := discovery.Device{Name: "phone", Source: discovery.SourceManual, Port: 14422}
	dev.Addrs = []string{strings.Split(addr, ":")[0]}

	conn, err := Connect(context.Background(), Options{Store: store, Device: dev, Timeout: 10 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	sessionClosed := make(chan error, 1)
	go func() {
		err := conn.Client().Wait() // 阻塞到 SSH 会话结束
		sessionClosed <- err
	}()

	cc, err := conn.OpenClipboard()
	if err != nil {
		t.Fatal(err)
	}

	// 可选变体：模拟 clip 的 Sync 行为发一条 hello（LANMATE_DEBUG_HELLO=1 时启用）
	if os.Getenv("LANMATE_DEBUG_HELLO") == "1" {
		if err := cc.Send(Message{Type: TypeHello, Origin: OriginPC, Device: "debug-probe"}); err != nil {
			t.Fatalf("发送 hello: %v", err)
		}
		go func() {
			for m := range cc.Messages() {
				t.Logf("收到消息: type=%s device=%s status=%s", m.Type, m.Device, m.Status)
			}
		}()
	}

	for i := 1; i <= 40; i++ {
		select {
		case err := <-sessionClosed:
			t.Logf("t=%ds SSH 会话关闭: %v", i, err)
			t.Logf("剪贴板通道 Err: %v", cc.Err())
			return
		default:
		}
		start := time.Now()
		ok, _, err := conn.Client().SendRequest("keepalive@openssh.com", true, nil)
		t.Logf("t=%ds keepalive: reply=%v err=%v 耗时=%v", i, ok, err, time.Since(start).Round(time.Millisecond))
		select {
		case err := <-sessionClosed:
			t.Logf("t=%ds SSH 会话关闭(keepalive期间): %v", i, err)
			t.Logf("剪贴板通道 Err: %v", cc.Err())
			return
		default:
		}
		time.Sleep(time.Second)
	}
	t.Log("40 秒内会话稳定")
}
