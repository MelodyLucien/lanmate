package main

import (
	"fmt"
	"io"
	"os"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/MelodyLucien/lanmate/internal/discovery"
	"github.com/MelodyLucien/lanmate/internal/pairing"
)

func newScanCmd() *cobra.Command {
	var (
		timeout time.Duration
		watch   bool
	)
	cmd := &cobra.Command{
		Use:           "scan",
		Short:         "扫描局域网内的 LanMate 手机",
		Long:          `浏览 mDNS 服务 _lanmate._tcp（不依赖 Avahi），列出发现的手机：设备名、地址、是否已配对。`,
		Args:          cobra.NoArgs,
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	cmd.Flags().DurationVar(&timeout, "timeout", 3*time.Second, "扫描时长")
	cmd.Flags().BoolVar(&watch, "watch", false, "持续扫描，列表变化时刷新（Ctrl+C 退出）")
	cmd.RunE = func(cmd *cobra.Command, _ []string) error {
		a, err := openApp(cmd)
		if err != nil {
			return err
		}
		out := cmd.OutOrStdout()
		if watch {
			return runScanWatch(a, out)
		}
		devs, scanErr := discovery.Scan(a.ctx, timeout)
		printDevices(out, devs, a.store)
		if scanErr != nil {
			return fmt.Errorf("mDNS 发现不可用: %w", scanErr)
		}
		return a.ctx.Err() // 被 Ctrl+C 提前结束时：已打印结果，按中断退出
	}
	return cmd
}

func printDevices(w io.Writer, devs []discovery.Device, store *pairing.Store) {
	if len(devs) == 0 {
		fmt.Fprintln(w, "未发现设备。")
		fmt.Fprintln(w, scanHints)
		return
	}
	tw := tabwriter.NewWriter(w, 2, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "设备\t地址\t已配对\t设备 ID")
	for _, d := range devs {
		paired := "否"
		if store.IsPaired(d.ID) {
			paired = "是"
		}
		id := d.ID
		if len(id) > 12 {
			id = id[:12] + "…"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", d.Name, d.DisplayAddr(), paired, id)
	}
	tw.Flush()
}

func runScanWatch(a *app, w io.Writer) error {
	s := discovery.NewScanner()
	s.Start(a.ctx)
	defer s.Stop()
	tty := a.stderrIsTTY && w == os.Stdout
	render := func() {
		if tty {
			fmt.Fprint(w, "\x1b[2J\x1b[H")
		}
		fmt.Fprintf(w, "正在扫描 _lanmate._tcp（%s）… Ctrl+C 退出\n\n", time.Now().Format("15:04:05"))
		printDevices(w, s.List(), a.store)
	}
	render()
	for {
		select {
		case <-a.ctx.Done():
			return a.ctx.Err()
		case <-s.Changes():
			render()
		}
	}
}
