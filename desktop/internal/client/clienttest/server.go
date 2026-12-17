// Package clienttest 提供一个用 Go 实现的“参考手机端”，用于在没有真机时测试
// 桌面客户端：它按 LanMate 协议提供 publickey + keyboard-interactive（配对码）认证、
// shell/exec 会话、sftp 子系统和 lanmate-clipboard 通道。
//
// Android 端（Kotlin + MINA SSHD）的实现必须与这里的行为保持一致。
package clienttest

import (
	"bufio"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"time"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"

	"github.com/MelodyLucien/lanmate/internal/client"
	"github.com/MelodyLucien/lanmate/internal/pairing"
)

// Server 是运行在本机回环地址上的参考手机端。
type Server struct {
	Addr       string // host:port
	HostKey    ssh.PublicKey
	DeviceName string
	Root       string // sftp 的文件系统根目录（临时目录）

	ln          net.Listener
	mu          sync.Mutex
	conns       map[*ssh.ServerConn]struct{} // 已建立的连接，Close 时一并断开
	trusted     map[string]bool              // authorized key 行 → 已信任
	pending     map[string]string            // sessionID → 待配对的公钥
	code        string
	failures    int
	lockedUntil time.Time
	prompts     int
	clipCh      ssh.Channel
	clipMsgs    []client.Message
	acks        []string
	// OnClipboard 返回给电脑的回执状态（auto / notify / error）；为空时返回 notify。
	OnClipboard func(m client.Message) string
}

// Code 返回当前的配对码。
func (s *Server) Code() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.code
}

// Trust 把一条 authorized key 行标记为已信任（模拟手机端已有的配对）。
func (s *Server) Trust(line string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.trusted[line] = true
}

// IsTrusted 报告公钥是否已被信任。
func (s *Server) IsTrusted(key ssh.PublicKey) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.trusted[pairing.AuthorizeKey(key)]
}

// Prompts 返回手机端一共弹出过多少次配对码。
func (s *Server) Prompts() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.prompts
}

// ClipboardMessages 返回手机端在剪贴板通道上收到的全部消息。
func (s *Server) ClipboardMessages() []client.Message {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]client.Message(nil), s.clipMsgs...)
}

// PushClipboard 模拟“手机剪贴板变化”：向电脑推送一条 clipboard 消息。
func (s *Server) PushClipboard(text string) error {
	s.mu.Lock()
	ch := s.clipCh
	s.mu.Unlock()
	if ch == nil {
		return errors.New("剪贴板通道尚未打开")
	}
	m := client.Message{V: 1, Type: client.TypeClipboard, Origin: client.OriginPhone, Mime: client.MimeText, Data: text, Ts: time.Now().Unix()}
	data, _ := json.Marshal(m)
	_, err := ch.Write(append(data, '\n'))
	return err
}

// Start 在回环地址的随机端口上启动参考手机端。
func Start() (*Server, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	signer, err := ssh.NewSignerFromKey(key)
	if err != nil {
		return nil, err
	}
	root, err := os.MkdirTemp("", "lanmate-clienttest-*")
	if err != nil {
		return nil, err
	}
	s := &Server{
		HostKey:    signer.PublicKey(),
		DeviceName: "参考手机",
		Root:       root,
		trusted:    map[string]bool{},
		pending:    map[string]string{},
		conns:      map[*ssh.ServerConn]struct{}{},
	}

	config := &ssh.ServerConfig{
		ServerVersion: "SSH-2.0-LanMateClientTest",
		PublicKeyCallback: func(c ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
			line := pairing.AuthorizeKey(key)
			s.mu.Lock()
			defer s.mu.Unlock()
			if s.trusted[line] {
				return nil, nil
			}
			// 记下这把未知密钥：随后的配对码认证成功后就信任它
			s.pending[string(c.SessionID())] = line
			return nil, fmt.Errorf("unknown key")
		},
		KeyboardInteractiveCallback: func(c ssh.ConnMetadata, challenger ssh.KeyboardInteractiveChallenge) (*ssh.Permissions, error) {
			s.mu.Lock()
			if time.Now().Before(s.lockedUntil) {
				s.mu.Unlock()
				return nil, fmt.Errorf("locked")
			}
			s.prompts++
			n, _ := rand.Int(rand.Reader, big.NewInt(1000000))
			s.code = fmt.Sprintf("%06d", n.Int64())
			code := s.code
			s.mu.Unlock()

			answers, err := challenger("LanMate 配对", fmt.Sprintf("输入手机「%s」上显示的配对码", s.DeviceName), []string{"配对码: "}, []bool{false})
			s.mu.Lock()
			defer s.mu.Unlock()
			if err != nil {
				return nil, err
			}
			if len(answers) == 0 || answers[0] != code {
				s.failures++
				if s.failures >= 3 {
					s.lockedUntil = time.Now().Add(5 * time.Minute)
				}
				return nil, fmt.Errorf("wrong code")
			}
			if line, ok := s.pending[string(c.SessionID())]; ok {
				s.trusted[line] = true
			}
			return nil, nil
		},
	}
	config.AddHostKey(signer)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	s.Addr = ln.Addr().String()
	s.ln = ln
	go s.serve(ln, config)
	return s, nil
}

// Close 关闭监听并清理临时目录。
func (s *Server) Close() {
	if s.ln != nil {
		s.ln.Close()
	}
	s.mu.Lock()
	if s.clipCh != nil {
		s.clipCh.Close()
	}
	// 断开所有已建立的连接：只关监听端口的话，客户端不会感知
	for c := range s.conns {
		c.Close()
	}
	s.mu.Unlock()
	_ = os.RemoveAll(s.Root)
}

// sshSignalName 把 Unix 信号编号转成 RFC 4254 规定的信号名。
func sshSignalName(sig syscall.Signal) string {
	names := map[syscall.Signal]string{
		syscall.SIGHUP: "HUP", syscall.SIGINT: "INT", syscall.SIGQUIT: "QUIT", syscall.SIGILL: "ILL",
		syscall.SIGTRAP: "TRAP", syscall.SIGABRT: "ABRT", syscall.SIGBUS: "BUS", syscall.SIGFPE: "FPE",
		syscall.SIGKILL: "KILL", syscall.SIGUSR1: "USR1", syscall.SIGSEGV: "SEGV", syscall.SIGUSR2: "USR2",
		syscall.SIGPIPE: "PIPE", syscall.SIGALRM: "ALRM", syscall.SIGTERM: "TERM", syscall.SIGXCPU: "XCPU",
		syscall.SIGXFSZ: "XFSZ", syscall.SIGVTALRM: "VTALRM", syscall.SIGSYS: "SYS",
	}
	if n, ok := names[sig]; ok {
		return n
	}
	return "TERM"
}

func (s *Server) serve(ln net.Listener, config *ssh.ServerConfig) {
	for {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		go s.handleConn(conn, config)
	}
}

func (s *Server) handleConn(conn net.Conn, config *ssh.ServerConfig) {
	sconn, chans, reqs, err := ssh.NewServerConn(conn, config)
	if err != nil {
		conn.Close()
		return
	}
	defer sconn.Close()
	s.mu.Lock()
	s.conns[sconn] = struct{}{}
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.conns, sconn)
		s.mu.Unlock()
	}()
	go func() {
		for req := range reqs {
			if req.WantReply {
				req.Reply(true, nil)
			}
		}
	}()
	for nc := range chans {
		switch nc.ChannelType() {
		case "session":
			ch, creqs, err := nc.Accept()
			if err != nil {
				continue
			}
			go s.handleSession(ch, creqs)
		case client.ClipboardChannelType:
			ch, creqs, err := nc.Accept()
			if err != nil {
				continue
			}
			go ssh.DiscardRequests(creqs)
			go s.handleClipboard(ch)
		default:
			nc.Reject(ssh.UnknownChannelType, "unsupported channel type")
		}
	}
}

// handleSession 用管道（不分配真 pty）响应 pty-req / shell / exec / subsystem。
func (s *Server) handleSession(ch ssh.Channel, reqs <-chan *ssh.Request) {
	var cmd *exec.Cmd
	done := make(chan struct{})
	start := func(c *exec.Cmd) error {
		c.Stdin, c.Stdout, c.Stderr = ch, ch, ch.Stderr()
		if err := c.Start(); err != nil {
			return err
		}
		go func() {
			payload, reqType := ssh.Marshal(struct{ Status uint32 }{uint32(0)}), "exit-status"
			if err := c.Wait(); err != nil {
				var ee *exec.ExitError
				if errors.As(err, &ee) {
					ws := ee.Sys().(syscall.WaitStatus)
					if ws.Signaled() {
						reqType = "exit-signal"
						payload = ssh.Marshal(struct {
							Signal     string
							CoreDumped bool
							ErrMsg     string
							Lang       string
						}{sshSignalName(ws.Signal()), false, "", ""})
					} else {
						payload = ssh.Marshal(struct{ Status uint32 }{uint32(ee.ExitCode())})
					}
				} else {
					payload = ssh.Marshal(struct{ Status uint32 }{uint32(255)})
				}
			}
			_, _ = ch.SendRequest(reqType, false, payload)
			ch.Close()
			close(done)
		}()
		return nil
	}
	for req := range reqs {
		switch req.Type {
		case "pty-req":
			// 测试里客户端的 stdin 不是终端，正常不会走到这里；同意即可。
			req.Reply(true, nil)
		case "env":
			req.Reply(true, nil)
		case "shell":
			cmd = exec.Command("sh", "-c", "cd '"+s.Root+"' && exec sh")
			req.Reply(start(cmd) == nil, nil)
		case "exec":
			n := binary.BigEndian.Uint32(req.Payload)
			command := string(req.Payload[4 : 4+n])
			cmd = exec.Command("sh", "-c", "cd '"+s.Root+"' && "+command)
			req.Reply(start(cmd) == nil, nil)
		case "subsystem":
			if string(req.Payload[4:]) == "sftp" {
				req.Reply(true, nil)
				go func() {
					srv, err := sftp.NewServer(ch, sftp.WithServerWorkingDirectory(s.Root))
					if err != nil {
						ch.Close()
						return
					}
					_ = srv.Serve()
					ch.Close() // 子系统结束后关闭通道，客户端才能结束读取
				}()
				continue
			}
			req.Reply(false, nil)
		case "window-change":
			if req.WantReply {
				req.Reply(true, nil)
			}
		default:
			if req.WantReply {
				req.Reply(false, nil)
			}
		}
	}
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		if cmd != nil && cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
	}
}

func (s *Server) handleClipboard(ch ssh.Channel) {
	defer ch.Close()
	hello := client.Message{V: 1, Type: client.TypeHello, Origin: client.OriginPhone, Device: s.DeviceName, Ts: time.Now().Unix()}
	if data, err := json.Marshal(hello); err == nil {
		ch.Write(append(data, '\n'))
	}
	s.mu.Lock()
	s.clipCh = ch
	s.mu.Unlock()
	sc := bufio.NewScanner(ch)
	for sc.Scan() {
		if len(sc.Bytes()) == 0 {
			continue
		}
		var m client.Message
		if err := json.Unmarshal(sc.Bytes(), &m); err != nil {
			return
		}
		s.mu.Lock()
		s.clipMsgs = append(s.clipMsgs, m)
		hook := s.OnClipboard
		s.mu.Unlock()
		if m.Type == client.TypeClipboard {
			status := "notify"
			if hook != nil {
				status = hook(m)
			}
			s.mu.Lock()
			s.acks = append(s.acks, status)
			s.mu.Unlock()
			ack := client.Message{V: 1, Type: client.TypeAck, Origin: client.OriginPhone, Status: status, Ts: time.Now().Unix()}
			if data, err := json.Marshal(ack); err == nil {
				ch.Write(append(data, '\n'))
			}
		}
	}
}
