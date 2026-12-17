package client_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	iofs "io/fs"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelodyLucien/lanmate/internal/client"
	"github.com/MelodyLucien/lanmate/internal/client/clienttest"
	"github.com/MelodyLucien/lanmate/internal/discovery"
	"github.com/MelodyLucien/lanmate/internal/pairing"
)

func setup(t *testing.T) (*clienttest.Server, *pairing.Store, discovery.Device) {
	t.Helper()
	srv, err := clienttest.Start()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(srv.Close)
	st, err := pairing.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	host, portS, _ := net.SplitHostPort(srv.Addr)
	port, _ := strconv.Atoi(portS)
	return srv, st, discovery.Device{Name: "192.168.1.23", Addrs: []string{host}, Port: port, Source: discovery.SourceManual}
}

func pair(t *testing.T, srv *clienttest.Server, st *pairing.Store, dev discovery.Device) *client.Conn {
	t.Helper()
	var prompted *client.CodePrompt
	c, err := client.Dial(context.Background(), client.Options{
		Store:  st,
		Device: dev,
		Pair:   true,
		PromptCode: func(ctx context.Context, p client.CodePrompt) (string, error) {
			prompted = &p
			return srv.Code(), nil
		},
	})
	if err != nil {
		t.Fatalf("配对连接失败: %v", err)
	}
	t.Cleanup(func() { c.Close() })
	if prompted == nil {
		t.Fatal("未配对的设备应触发配对码询问")
	}
	if prompted.DeviceName() != srv.DeviceName {
		t.Errorf("应从询问说明里解析出手机名 %q，实际 %q", srv.DeviceName, prompted.DeviceName())
	}
	return c
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("等待超时：%s", what)
}

func TestUnpairedDeviceRejectedWithoutPairing(t *testing.T) {
	srv, st, dev := setup(t)
	_, err := client.Dial(context.Background(), client.Options{Store: st, Device: dev})
	if !errors.Is(err, pairing.ErrNotPaired) {
		t.Fatalf("非配对模式应返回 ErrNotPaired，实际 %v", err)
	}
	if srv.Prompts() != 0 {
		t.Fatal("非配对模式不应让手机弹出配对码")
	}
}

func TestPairThenReconnectPasswordless(t *testing.T) {
	srv, st, dev := setup(t)
	c := pair(t, srv, st, dev)

	if !c.IsNewPairing() {
		t.Error("首次连接应报告新配对")
	}
	if got := c.Device().Name; got != srv.DeviceName {
		t.Errorf("设备名应取自配对询问里的手机名，实际 %q", got)
	}
	if want := pairing.HostKeyID(srv.HostKey); c.Device().ID != want {
		t.Errorf("设备 ID = %q，应为 %q", c.Device().ID, want)
	}
	if !srv.IsTrusted(st.ClientPublicKey()) {
		t.Fatal("配对成功后手机端应信任本机公钥")
	}
	devices := st.List()
	if len(devices) != 1 || devices[0].ID != pairing.HostKeyID(srv.HostKey) {
		t.Fatalf("本机应保存设备 %q，实际 %+v", srv.DeviceName, devices)
	}
	c.Close()

	// 已配对：不再询问配对码，直接成功，且不算新配对
	again, err := client.Dial(context.Background(), client.Options{Store: st, Device: dev})
	if err != nil {
		t.Fatalf("已配对设备应免密连接: %v", err)
	}
	defer again.Close()
	if again.IsNewPairing() || srv.Prompts() != 1 {
		t.Errorf("再次连接不应重新配对（prompts=%d）", srv.Prompts())
	}
}

func TestWrongCodeFailsAndSavesNothing(t *testing.T) {
	srv, st, dev := setup(t)
	_, err := client.Dial(context.Background(), client.Options{
		Store: st, Device: dev, Pair: true,
		PromptCode: func(context.Context, client.CodePrompt) (string, error) { return "000000", nil },
	})
	if !errors.Is(err, client.ErrAuthFailed) {
		t.Fatalf("配对码错误应返回 ErrAuthFailed，实际 %v", err)
	}
	if len(st.List()) != 0 {
		t.Fatal("配对失败不应保存设备")
	}
	if srv.IsTrusted(st.ClientPublicKey()) {
		t.Fatal("配对码错误时手机端不应信任本机")
	}
}

func TestUserCancelPrompt(t *testing.T) {
	_, st, dev := setup(t)
	_, err := client.Dial(context.Background(), client.Options{
		Store: st, Device: dev, Pair: true,
		PromptCode: func(context.Context, client.CodePrompt) (string, error) { return "", errors.New("用户取消") },
	})
	if err == nil || !strings.Contains(err.Error(), "用户取消") {
		t.Fatalf("应原样返回取消原因，实际 %v", err)
	}
}

func TestShellExecExitCodeAndOutput(t *testing.T) {
	srv, st, dev := setup(t)
	c := pair(t, srv, st, dev)

	var out, errOut bytes.Buffer
	status, err := client.RunShell(context.Background(), c, os.Stdin, &out, &errOut, "echo hello; echo err >&2; exit 3")
	if err != nil {
		t.Fatalf("RunShell: %v", err)
	}
	if status.Code != 3 {
		t.Errorf("退出码 = %d，应为 3", status.Code)
	}
	if !strings.Contains(out.String(), "hello") {
		t.Errorf("stdout = %q", out.String())
	}
	if !strings.Contains(errOut.String(), "err") {
		t.Errorf("stderr = %q", errOut.String())
	}
}

func TestShellReadsPipedCommands(t *testing.T) {
	srv, st, dev := setup(t)
	c := pair(t, srv, st, dev)

	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		fmt.Fprint(w, "echo from-stdin\nexit 7\n")
		w.Close()
	}()
	// stdout 和 stderr 由不同协程并发拷贝，必须用不同的缓冲区
	var out, errOut bytes.Buffer
	status, err := client.RunShell(context.Background(), c, r, &out, &errOut, "")
	if err != nil {
		t.Fatalf("RunShell: %v", err)
	}
	if status.Code != 7 || !strings.Contains(out.String(), "from-stdin") {
		t.Errorf("status=%+v out=%q", status, out.String())
	}
}

func TestShellSignalExitStatus(t *testing.T) {
	srv, st, dev := setup(t)
	c := pair(t, srv, st, dev)
	var out, errOut bytes.Buffer
	status, err := client.RunShell(context.Background(), c, os.Stdin, &out, &errOut, "kill -TERM $$")
	if err != nil {
		t.Fatalf("RunShell: %v", err)
	}
	if status.Signal != "TERM" || status.Code != 128+15 {
		t.Errorf("被信号终止应换算为 128+信号编号，实际 %+v", status)
	}
}

func TestSFTPRoundTripRecursive(t *testing.T) {
	srv, st, dev := setup(t)
	c := pair(t, srv, st, dev)
	fs, err := c.SFTP()
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	local := t.TempDir()
	writeFile := func(rel, content string) {
		t.Helper()
		p := filepath.Join(local, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeFile("photos/a.jpg", "aaaa")
	writeFile("photos/sub/b.jpg", "bb")
	writeFile("notes.txt", "hello")

	// 上传目录到手机上尚不存在的路径：以其为根目录名
	res, err := fs.Upload(ctx, filepath.Join(local, "photos"), filepath.Join(srv.Root, "Pictures", "LanMate"), nil)
	if err != nil || res.Err() != nil {
		t.Fatalf("上传目录: res=%+v err=%v", res, err)
	}
	if res.Files != 2 || res.Dirs != 2 {
		t.Errorf("应上传 2 个文件、建 2 个目录（根目录和子目录），实际 %+v", res)
	}
	data, err := os.ReadFile(filepath.Join(srv.Root, "Pictures", "LanMate", "sub", "b.jpg"))
	if err != nil || string(data) != "bb" {
		t.Fatalf("手机端文件内容不对: %q %v", data, err)
	}

	// 上传单个文件到已存在的目录：放入其中
	res, err = fs.Upload(ctx, filepath.Join(local, "notes.txt"), filepath.Join(srv.Root, "Pictures", "LanMate"), nil)
	if err != nil || res.Files != 1 {
		t.Fatalf("上传文件: res=%+v err=%v", res, err)
	}
	if _, err := os.Stat(filepath.Join(srv.Root, "Pictures", "LanMate", "notes.txt")); err != nil {
		t.Fatal("文件应放入已存在的目录")
	}
	// 下载单个文件到本地已存在的目录
	one := t.TempDir()
	if res, err := fs.Download(ctx, filepath.Join(srv.Root, "Pictures", "LanMate", "notes.txt"), one, nil); err != nil || res.Files != 1 {
		t.Fatalf("下载文件: res=%+v err=%v", res, err)
	}
	if b, err := os.ReadFile(filepath.Join(one, "notes.txt")); err != nil || string(b) != "hello" {
		t.Fatalf("单文件下载内容不对: %q %v", b, err)
	}
	var leftovers []string
	filepath.WalkDir(srv.Root, func(p string, d iofs.DirEntry, err error) error {
		if err == nil && strings.HasSuffix(p, tempSuffixName()) {
			leftovers = append(leftovers, p)
		}
		return nil
	})
	if len(leftovers) > 0 {
		t.Errorf("不应残留临时文件: %v", leftovers)
	}

	// 列目录：目录在前
	items, err := fs.List(filepath.Join(srv.Root, "Pictures", "LanMate"))
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 3 || !items[0].Dir || items[0].Name != "sub" {
		t.Errorf("List = %+v", items)
	}

	// 下载目录到本地已存在的目录
	dl := t.TempDir()
	res, err = fs.Download(ctx, filepath.Join(srv.Root, "Pictures", "LanMate"), dl, nil)
	if err != nil || res.Files != 3 {
		t.Fatalf("下载目录: res=%+v err=%v", res, err)
	}
	if b, err := os.ReadFile(filepath.Join(dl, "LanMate", "a.jpg")); err != nil || string(b) != "aaaa" {
		t.Fatalf("下载内容不对: %q %v", b, err)
	}
}

func tempSuffixName() string { return ".lanmate-part" }

func TestUploadFailureDoesNotStopBatch(t *testing.T) {
	srv, st, dev := setup(t)
	c := pair(t, srv, st, dev)
	fs, err := c.SFTP()
	if err != nil {
		t.Fatal(err)
	}
	local := t.TempDir()
	if err := os.WriteFile(filepath.Join(local, "ok.txt"), []byte("ok"), 0o644); err != nil {
		t.Fatal(err)
	}
	// 一个本机读不了的文件：应记为失败，其余文件照常上传
	bad := filepath.Join(local, "secret.txt")
	if err := os.WriteFile(bad, []byte("x"), 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(bad, 0o644) })

	res, err := fs.Upload(context.Background(), local, filepath.Join(srv.Root, "batch"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Files != 1 || len(res.Failed) != 1 || res.Failed[0].Path != "secret.txt" {
		t.Fatalf("一个失败不应影响其余文件: %+v", res)
	}
	if res.Err() == nil {
		t.Fatal("应能取到失败汇总")
	}
	if b, err := os.ReadFile(filepath.Join(srv.Root, "batch", "ok.txt")); err != nil || string(b) != "ok" {
		t.Fatalf("可读的文件应已上传: %q %v", b, err)
	}
}

// SFTP v3 的 RENAME 在目标已存在时可能被服务端拒绝；客户端应能覆盖已有文件。
func TestUploadReplacesExistingFile(t *testing.T) {
	srv, st, dev := setup(t)
	c := pair(t, srv, st, dev)
	fs, err := c.SFTP()
	if err != nil {
		t.Fatal(err)
	}
	local := filepath.Join(t.TempDir(), "a.txt")
	os.WriteFile(local, []byte("new"), 0o644)
	remote := filepath.Join(srv.Root, "a.txt")
	os.WriteFile(remote, []byte("old-content-longer"), 0o644)

	res, err := fs.Upload(context.Background(), local, remote, nil)
	if err != nil || res.Files != 1 {
		t.Fatalf("覆盖上传: res=%+v err=%v", res, err)
	}
	if b, err := os.ReadFile(remote); err != nil || string(b) != "new" {
		t.Fatalf("目标文件应被替换: %q %v", b, err)
	}
	if leftovers, _ := filepath.Glob(remote + "*"); len(leftovers) != 1 {
		t.Errorf("不应残留临时文件: %v", leftovers)
	}
}

func TestRemoveAll(t *testing.T) {
	srv, st, dev := setup(t)
	c := pair(t, srv, st, dev)
	fs, err := c.SFTP()
	if err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(srv.Root, "tree")
	os.MkdirAll(filepath.Join(target, "a", "b"), 0o755)
	os.WriteFile(filepath.Join(target, "a", "b", "f.txt"), []byte("x"), 0o644)
	if err := fs.RemoveAll(target); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Fatalf("目录应被递归删除，err=%v", err)
	}
}

type fakeClipboard struct {
	mu   sync.Mutex
	text string
}

func (f *fakeClipboard) Read() (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.text == "" {
		return "", client.ErrEmptyClipboard
	}
	return f.text, nil
}
func (f *fakeClipboard) Write(s string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.text = s
	return nil
}
func (f *fakeClipboard) Kind() string { return "fake" }
func (f *fakeClipboard) get() string  { f.mu.Lock(); defer f.mu.Unlock(); return f.text }

func TestClipboardSyncBothWaysWithoutEcho(t *testing.T) {
	srv, st, dev := setup(t)
	srv.OnClipboard = func(client.Message) string { return "notify" }
	c := pair(t, srv, st, dev)
	cc, err := c.OpenClipboard()
	if err != nil {
		t.Fatal(err)
	}
	defer cc.Close()
	local := &fakeClipboard{}
	sync := client.NewSync(cc, local, client.SyncOptions{Interval: 30 * time.Millisecond, Name: "pc"})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- sync.Run(ctx) }()

	// hello
	waitFor(t, "hello", func() bool {
		for _, m := range srv.ClipboardMessages() {
			if m.Type == client.TypeHello && m.Device == "pc" {
				return true
			}
		}
		return false
	})

	// 电脑 → 手机
	local.Write("from pc")
	waitFor(t, "手机收到电脑剪贴板", func() bool {
		for _, m := range srv.ClipboardMessages() {
			if m.Type == client.TypeClipboard && m.Data == "from pc" && m.Origin == client.OriginPC && m.Mime == client.MimeText {
				return true
			}
		}
		return false
	})
	waitFor(t, "收到手机回执", func() bool {
		for _, e := range sync.Events() {
			if e.Kind == "ack" && strings.Contains(e.Text, "通知") {
				return true
			}
		}
		return false
	})

	// 手机 → 电脑
	if err := srv.PushClipboard("from phone"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "写入本机剪贴板", func() bool { return local.get() == "from phone" })
	waitFor(t, "手机收到回执", func() bool {
		for _, m := range srv.ClipboardMessages() {
			if m.Type == client.TypeAck && m.Status == "ok" {
				return true
			}
		}
		return false
	})

	// 回声抑制：刚从手机写入的内容不应再被推回手机
	time.Sleep(300 * time.Millisecond)
	for _, m := range srv.ClipboardMessages() {
		if m.Type == client.TypeClipboard && m.Data == "from phone" {
			t.Fatal("手机发来的内容不应被原样推回手机")
		}
	}

	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("取消后应返回 context.Canceled，实际 %v", err)
	}
}

func TestSyncEndsWhenChannelCloses(t *testing.T) {
	srv, st, dev := setup(t)
	c := pair(t, srv, st, dev)
	cc, err := c.OpenClipboard()
	if err != nil {
		t.Fatal(err)
	}
	sync := client.NewSync(cc, &fakeClipboard{}, client.SyncOptions{Interval: 30 * time.Millisecond})
	errCh := make(chan error, 1)
	go func() { errCh <- sync.Run(context.Background()) }()
	srv.Close() // 模拟手机断开
	select {
	case err := <-errCh:
		if err == nil {
			t.Fatal("通道关闭后 Run 应返回错误")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("通道关闭后 Run 应及时返回")
	}
}
