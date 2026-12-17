package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/MelodyLucien/lanmate/internal/client"
	"github.com/MelodyLucien/lanmate/internal/discovery"
	"github.com/MelodyLucien/lanmate/internal/tui"
)

func isTTY(f *os.File) bool { return term.IsTerminal(int(f.Fd())) }

func newClipCmd() *cobra.Command {
	var interval time.Duration
	cmd := &cobra.Command{
		Use:   "clip [设备名 | IP[:端口]]",
		Short: "与手机双向同步剪贴板（独立前台进程，Ctrl+C 退出）",
		Long: `通过 SSH 自定义通道 lanmate-clipboard 与手机双向同步剪贴板文本：

  · 电脑剪贴板变化 → 自动推送到手机（手机以通知提示，点击即写入）
  · 手机剪贴板变化 → 自动推送到电脑并写入本机剪贴板
    （手机端需要开启 LanMate 的无障碍服务，或使用 App 里的「发送剪贴板」）

电脑端需要 xclip / xsel（X11）或 wl-clipboard（Wayland）之一。
退出 TUI 后可以用本命令单独运行一个纯剪贴板同步进程。`,
		Args:          cobra.MaximumNArgs(1),
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	cmd.Flags().DurationVar(&interval, "interval", time.Second, "检查本机剪贴板变化的间隔")
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		a, err := openApp(cmd)
		if err != nil {
			return err
		}
		local, err := client.DetectClipboard()
		if err != nil {
			return err
		}
		var name string
		if len(args) == 1 {
			name = args[0]
		}
		dev, err := a.resolve(name)
		if err != nil {
			return err
		}
		c, err := a.dial(dev, false, nil)
		if err != nil {
			return err
		}
		defer c.Close()
		cc, err := c.OpenClipboard()
		if err != nil {
			return err
		}
		sync := client.NewSync(cc, local, client.SyncOptions{
			Interval: interval,
			Name:     a.store.LocalName(),
			Events: func(e client.Event) {
				fmt.Fprintf(os.Stdout, "%s  %s\n", e.At.Format("15:04:05"), e.Text)
			},
		})
		fmt.Fprintf(os.Stdout, "剪贴板同步：%s（%s）↔ %s（%s）。Ctrl+C 退出。\n",
			a.store.LocalName(), local.Kind(), c.Device().Name, c.Addr())
		if err := sync.Run(a.ctx); err != nil && !errors.Is(err, context.Canceled) {
			return err
		}
		return nil
	}
	return cmd
}

func newConnectCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "connect <IP[:端口]>",
		Short: "跳过 mDNS 发现，直接按 IP 连接手机并进入交互界面",
		Long: `当路由器开启了 AP 隔离、mDNS 多播被过滤导致 scan 发现不了手机时，
可以直接指定手机 IP（手机端 LanMate 界面上会显示）。进入交互界面后，
这台设备会出现在列表里，可以直接配对、打开终端、传文件。`,
		Args:          cobra.ExactArgs(1),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			dev, err := discovery.ParseTarget(args[0])
			if err != nil {
				return err
			}
			if !isTTY(os.Stdin) || !isTTY(os.Stdout) {
				return errors.New("交互界面需要在终端中运行")
			}
			a, err := openApp(cmd)
			if err != nil {
				return err
			}
			return tui.Run(context.Background(), tui.Options{Store: a.store, Manual: []discovery.Device{dev}})
		},
	}
}
