// Command lanmate 是 LanMate 的桌面端：发现并连接同一局域网内的 Android 手机，
// 提供终端（电脑 → 手机 shell）、双向文件传输和双向剪贴板同步。
//
// 不带参数直接运行进入 TUI；子命令适合脚本和非交互场景。
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"runtime"
	"syscall"
	"time"

	"github.com/spf13/cobra"
)

// version 由构建时通过 -ldflags "-X main.version=..." 注入。
var version = "dev"

// exitError 让子命令指定进程退出码而不额外打印信息。
type exitError struct{ code int }

func (e *exitError) Error() string { return fmt.Sprintf("退出码 %d", e.code) }

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	err := newRootCmd().ExecuteContext(ctx)
	if err == nil {
		return
	}
	var ee *exitError
	switch {
	case errors.As(err, &ee):
		os.Exit(ee.code)
	case errors.Is(err, context.Canceled):
		fmt.Fprintln(os.Stderr, "已中断")
		os.Exit(130)
	default:
		fmt.Fprintln(os.Stderr, "lanmate:", err)
		os.Exit(1)
	}
}

func newRootCmd() *cobra.Command {
	root := &cobra.Command{
		Use:   "lanmate",
		Short: "手机-电脑局域网互联：终端、文件传输、剪贴板同步",
		Long: `LanMate：让电脑通过局域网使用同一网络里的 Android 手机。

  · 终端    在电脑上直接打开手机的交互式 shell（lanmate shell）
  · 文件    双向传输文件和目录，带进度（lanmate cp）
  · 剪贴板  双向同步剪贴板（lanmate clip）

手机端安装 LanMate Android App 并保持运行后，电脑端即可自动发现并连接。
首次连接需要输入手机上显示的 6 位配对码，之后免密。

不带参数运行进入交互界面（TUI）。`,
		SilenceUsage:  true,
		SilenceErrors: true,
		Args:          cobra.NoArgs,
		RunE:          runTUI,
	}
	root.PersistentFlags().String("dir", "", "数据目录（默认 ~/.config/lanmate）")
	root.PersistentFlags().DurationP("scan", "s", 2*time.Second, "未指定设备时，自动发现设备的扫描时长")
	root.AddCommand(
		newVersionCmd(),
		newScanCmd(),
		newPairCmd(),
		newShellCmd(),
		newCpCmd(),
		newClipCmd(),
		newConnectCmd(),
	)
	return root
}

func newVersionCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "打印版本信息",
		Args:  cobra.NoArgs,
		Run: func(cmd *cobra.Command, _ []string) {
			fmt.Printf("lanmate %s (%s/%s, %s)\n", version, runtime.GOOS, runtime.GOARCH, runtime.Version())
		},
	}
}
