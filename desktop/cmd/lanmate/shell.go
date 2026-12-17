package main

import (
	"fmt"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/MelodyLucien/lanmate/internal/client"
)

func newShellCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "shell [设备名 | IP[:端口]] [-- 命令...]",
		Short: "打开手机的交互式 shell（不指定设备时自动选择）",
		Long: `在手机上启动 /system/bin/sh（Android 自带的 mksh），电脑端得到一个完整的
交互式终端：窗口大小变化会同步到手机，Ctrl+C 等控制键原样透传。

不指定设备时自动发现并选择唯一的已配对设备。要在手机上执行单条命令并
返回其退出码，把命令写在 -- 之后，例如：

  lanmate shell -- getprop ro.product.model
  echo 'ls /sdcard' | lanmate shell Pixel`,
		Args:          cobra.ArbitraryArgs,
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		a, err := openApp(cmd)
		if err != nil {
			return err
		}
		var name string
		var rest []string
		if d := cmd.ArgsLenAtDash(); d >= 0 {
			if d > 0 {
				name = args[0]
			}
			rest = args[d:]
		} else if len(args) > 1 {
			return fmt.Errorf("参数有歧义：第一个参数是设备，要执行的命令请写在 -- 之后，例如\n  lanmate shell %s -- %s", args[0], strings.Join(args[1:], " "))
		} else if len(args) == 1 {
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

		status, err := client.RunShell(a.ctx, c, os.Stdin, os.Stdout, os.Stderr, strings.Join(rest, " "))
		if err != nil {
			return fmt.Errorf("shell: %w", err)
		}
		if status.Code != 0 {
			fmt.Fprintf(os.Stderr, "\r\n[lanmate] 手机上的 shell %s\r\n", status)
			return &exitError{code: status.Code}
		}
		return nil
	}
	return cmd
}
