package client

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"sync"
	"syscall"

	"golang.org/x/crypto/ssh"
	"golang.org/x/sys/unix"
	"golang.org/x/term"
)

// ExitStatus 描述远端 shell 的结束状态。
type ExitStatus struct {
	Code   int    // 退出码；被信号终止时为 128 + 信号编号
	Signal string // 非空表示远端进程被该信号终止
}

func (s *ExitStatus) String() string {
	if s.Signal != "" {
		return fmt.Sprintf("被信号 %s 终止", s.Signal)
	}
	return fmt.Sprintf("退出码 %d", s.Code)
}

// RunShell 在连接上打开 shell 会话。
//
// command 为空时启动交互式 shell，否则执行 command。stdin 是终端时进入 raw
// 模式并申请 pty，本地窗口尺寸变化（SIGWINCH）会同步到手机（window-change）；
// stdin 不是终端时改用管道、不申请 pty。raw 模式下 Ctrl+C 等控制键原样透传。
func RunShell(ctx context.Context, c *Conn, stdin *os.File, stdout, stderr io.Writer, command string) (*ExitStatus, error) {
	sess, err := c.client.NewSession()
	if err != nil {
		return nil, fmt.Errorf("打开 SSH 会话: %w", err)
	}
	defer sess.Close()

	// stdout 和 stderr 由两个协程并发拷贝；调用方若给了同一个非并发安全的
	// writer（例如 bytes.Buffer），这里加锁避免输出互相踩踏。
	stdout, stderr = guardSharedWriter(stdout, stderr)

	fd := int(stdin.Fd())
	raw, err := term.MakeRaw(fd)
	if err != nil {
		// stdin 不是终端：无法提供交互，退化为管道模式。
		return runPiped(ctx, c, sess, stdin, stdout, stderr, command)
	}
	defer term.Restore(fd, raw)

	sess.Stdout = stdout // 有 pty 时远端会把 stderr 合并进来
	if err := requestPty(sess, fd); err != nil {
		return nil, err
	}
	stopResize := watchResize(fd, sess)
	defer stopResize()

	pr, pw := io.Pipe()
	sess.Stdin = pr
	pump := newStdinPump(fd, pw)
	go pump.run()

	if command != "" {
		err = sess.Start(command)
	} else {
		err = sess.Shell()
	}
	if err != nil {
		pump.stop()
		pr.CloseWithError(err)
		return nil, fmt.Errorf("启动 shell: %w", err)
	}

	// ctx 结束（例如 Ctrl+C 中断）时断开连接，让 Wait 立刻返回。
	watchDone := make(chan struct{})
	defer close(watchDone)
	go func() {
		select {
		case <-ctx.Done():
			c.client.Close()
		case <-watchDone:
		}
	}()

	err = sess.Wait()
	pump.stop()
	pr.Close()
	// 远端最后一行往往没有换行，先把光标挪到行首。
	fmt.Fprint(stdout, "\r\n")
	return exitStatusOf(err)
}

func requestPty(sess *ssh.Session, fd int) error {
	cols, rows := 80, 24
	if w, h, err := term.GetSize(fd); err == nil && w > 0 && h > 0 {
		cols, rows = w, h
	}
	termType := os.Getenv("TERM")
	if termType == "" {
		termType = "xterm-256color"
	}
	modes := ssh.TerminalModes{
		ssh.ECHO:          1,
		ssh.TTY_OP_ISPEED: 115200,
		ssh.TTY_OP_OSPEED: 115200,
	}
	if err := sess.RequestPty(termType, rows, cols, modes); err != nil {
		return fmt.Errorf("手机端拒绝分配终端 (pty-req): %w", err)
	}
	return nil
}

// watchResize 把本地的 SIGWINCH 转成 SSH window-change。
func watchResize(fd int, sess *ssh.Session) (stop func()) {
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, syscall.SIGWINCH)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-done:
				return
			case <-ch:
				if w, h, err := term.GetSize(fd); err == nil && w > 0 && h > 0 {
					_ = sess.WindowChange(h, w)
				}
			}
		}
	}()
	return func() {
		signal.Stop(ch)
		close(done)
		<-done
	}
}

// guardSharedWriter 在 stdout 与 stderr 是同一个对象时，用一把锁串行化对它的写入。
func guardSharedWriter(stdout, stderr io.Writer) (io.Writer, io.Writer) {
	if stdout == nil || stderr == nil || !sameWriter(stdout, stderr) {
		return stdout, stderr
	}
	mu := &sync.Mutex{}
	return &lockedWriter{w: stdout, mu: mu}, &lockedWriter{w: stderr, mu: mu}
}

// sameWriter 比较两个 writer 是否为同一对象；装着不可比较类型时视为不同。
func sameWriter(a, b io.Writer) (same bool) {
	defer func() { _ = recover() }()
	return a == b
}

type lockedWriter struct {
	w  io.Writer
	mu *sync.Mutex
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

// sshSignalNumber 把 RFC 4254 规定的信号名（如 TERM）转成本地信号编号。
func sshSignalNumber(name string) syscall.Signal {
	names := map[string]syscall.Signal{
		"HUP": unix.SIGHUP, "INT": unix.SIGINT, "QUIT": unix.SIGQUIT, "ILL": unix.SIGILL,
		"TRAP": unix.SIGTRAP, "ABRT": unix.SIGABRT, "BUS": unix.SIGBUS, "FPE": unix.SIGFPE,
		"KILL": unix.SIGKILL, "USR1": unix.SIGUSR1, "SEGV": unix.SIGSEGV, "USR2": unix.SIGUSR2,
		"PIPE": unix.SIGPIPE, "ALRM": unix.SIGALRM, "TERM": unix.SIGTERM, "XCPU": unix.SIGXCPU,
		"XFSZ": unix.SIGXFSZ, "VTALRM": unix.SIGVTALRM, "SYS": unix.SIGSYS,
	}
	if n, ok := names[name]; ok {
		return n
	}
	return 0
}

// stdinPump 把终端输入转发到远端。它用 select 同时等待终端和一个“停止管道”，
// 这样会话结束后读取协程能立刻退出，不会留下一个抢读终端的协程——否则
// 回到 TUI 后第一次按键会被这个僵尸协程吞掉。
type stdinPump struct {
	fd    int
	dst   io.WriteCloser
	stopR *os.File
	stopW *os.File
	done  chan struct{}
}

func newStdinPump(fd int, dst io.WriteCloser) *stdinPump {
	r, w, err := os.Pipe()
	if err != nil {
		return &stdinPump{fd: fd, dst: dst, done: make(chan struct{})}
	}
	return &stdinPump{fd: fd, dst: dst, stopR: r, stopW: w, done: make(chan struct{})}
}

func (p *stdinPump) run() {
	defer close(p.done)
	if p.stopR == nil {
		return
	}
	buf := make([]byte, 32*1024)
	stopFd := int(p.stopR.Fd())
	maxfd := p.fd
	if stopFd > maxfd {
		maxfd = stopFd
	}
	for {
		var set unix.FdSet
		set.Set(p.fd)
		set.Set(stopFd)
		if _, err := unix.Select(maxfd+1, &set, nil, nil, nil); err != nil {
			if errors.Is(err, unix.EINTR) {
				continue
			}
			return
		}
		if set.IsSet(stopFd) {
			return
		}
		n, err := unix.Read(p.fd, buf)
		if err != nil {
			if errors.Is(err, unix.EINTR) || errors.Is(err, unix.EAGAIN) || errors.Is(err, unix.EWOULDBLOCK) {
				continue
			}
			return
		}
		if n == 0 { // 本地终端关闭：通知远端 stdin 结束
			p.dst.Close()
			return
		}
		if _, err := p.dst.Write(buf[:n]); err != nil {
			return
		}
	}
}

// stop 唤醒并等待读取协程退出，然后关闭远端 stdin。
func (p *stdinPump) stop() {
	if p.stopW != nil {
		_, _ = p.stopW.Write([]byte{0})
	}
	<-p.done
	p.dst.Close()
	if p.stopR != nil {
		p.stopR.Close()
	}
	if p.stopW != nil {
		p.stopW.Close()
	}
}

// runPiped 在没有终端可用时用管道执行，不申请 pty。
//
// stdin 走 StdinPipe：Session.Wait 在收到退出状态后会自动关闭它，这样即使调用方
// 的 stdin 不会读到 EOF（例如被父进程持有的管道），命令结束时 Wait 也能返回。
func runPiped(ctx context.Context, c *Conn, sess *ssh.Session, stdin io.Reader, stdout, stderr io.Writer, command string) (*ExitStatus, error) {
	stdinW, err := sess.StdinPipe()
	if err != nil {
		return nil, err
	}
	sess.Stdout, sess.Stderr = stdout, stderr

	// 把调用方的 stdin 喂给远端。文件描述符用可中止的读取器：
	// 命令结束后立刻退出，不会留下一个还在读 stdin 的协程。
	var pump *stdinPump
	if f, ok := stdin.(*os.File); ok {
		pump = newStdinPump(int(f.Fd()), stdinW)
		go pump.run()
	} else {
		go func() {
			_, _ = io.Copy(stdinW, stdin)
			stdinW.Close()
		}()
	}

	watchDone := make(chan struct{})
	defer close(watchDone)
	go func() {
		select {
		case <-ctx.Done():
			c.client.Close()
		case <-watchDone:
		}
	}()

	if command != "" {
		err = sess.Start(command)
	} else {
		err = sess.Shell()
	}
	if err != nil {
		if pump != nil {
			pump.stop()
		}
		return nil, fmt.Errorf("启动 shell: %w", err)
	}
	err = sess.Wait()
	if pump != nil {
		pump.stop()
	}
	return exitStatusOf(err)
}

func exitStatusOf(err error) (*ExitStatus, error) {
	switch x := err.(type) {
	case nil:
		return &ExitStatus{Code: 0}, nil
	case *ssh.ExitError:
		if sig := x.Signal(); sig != "" {
			return &ExitStatus{Code: 128 + int(sshSignalNumber(sig)), Signal: sig}, nil
		}
		code := x.ExitStatus()
		if code < 0 {
			code = 255
		}
		return &ExitStatus{Code: code}, nil
	case *ssh.ExitMissingError:
		return nil, fmt.Errorf("连接在远端返回退出状态前断开")
	default:
		if errors.Is(err, io.EOF) {
			return nil, fmt.Errorf("连接在远端返回退出状态前断开")
		}
		return nil, fmt.Errorf("shell 会话异常结束: %w", err)
	}
}
