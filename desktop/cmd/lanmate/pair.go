package main

import (
	"errors"
	"fmt"
	"os"

	"github.com/spf13/cobra"

	"github.com/MelodyLucien/lanmate/internal/client"
	"github.com/MelodyLucien/lanmate/internal/discovery"
)

func newPairCmd() *cobra.Command {
	var forget bool
	cmd := &cobra.Command{
		Use:   "pair [设备名 | IP[:端口]]",
		Short: "与手机配对：输入手机上显示的 6 位配对码",
		Long: `与手机建立信任。不带参数时会扫描局域网并列出设备供选择；
也可以指定已发现的设备名，或直接给手机 IP。

配对时手机会弹出通知显示 6 位配对码（60 秒内有效），在这里输入即可。
配对成功后，本机会出现在手机端「已配对设备」列表里，之后连接免密。
连续输错 3 次配对码，手机端会锁定配对 5 分钟。`,
		Args:          cobra.MaximumNArgs(1),
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	cmd.Flags().BoolVar(&forget, "forget", false, "删除本机的配对记录（不改变手机端的信任）")
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		a, err := openApp(cmd)
		if err != nil {
			return err
		}
		var arg string
		if len(args) == 1 {
			arg = args[0]
		}
		if forget {
			return forgetDevice(a, arg)
		}
		dev, err := a.resolve(arg)
		if err != nil {
			return err
		}
		return pairWith(a, dev)
	}
	return cmd
}

func forgetDevice(a *app, arg string) error {
	if arg == "" {
		return errors.New("请指定要忘记的设备：lanmate pair --forget <设备名>")
	}
	var target string
	switch {
	case isIPTarget(arg):
		host, _ := hostOf(arg)
		d, ok := a.store.FindByHost(host)
		if !ok {
			return fmt.Errorf("没有与 %s 配对过的设备", arg)
		}
		target = d.ID
	default:
		d, ok := a.store.FindByName(arg)
		if !ok {
			return fmt.Errorf("没有名为 %q 的已配对设备", arg)
		}
		target = d.ID
	}
	d, _ := a.store.Get(target)
	if err := a.store.Forget(target); err != nil {
		return err
	}
	fmt.Fprintf(os.Stdout, "已忘记「%s」。注意：手机端仍信任本机，如需彻底解除请在手机 App 的已配对设备中撤销。\n", d.Name)
	return nil
}

// pairWith 连接手机并完成配对码认证。配对码输错时手机会拒绝认证，
// 这里允许再试一次（第 3 次失败手机端会锁定 5 分钟）。
func pairWith(a *app, dev discovery.Device) error {
	for attempt := 1; attempt <= 2; attempt++ {
		fmt.Fprintf(os.Stderr, "正在连接 %s …\n", dev.DisplayAddr())
		c, err := a.dial(dev, true, a.promptCode(dev))
		if err == nil {
			defer c.Close()
			d := c.Device()
			fmt.Fprintf(os.Stdout, "已配对：%s（%s）\n", d.Name, d.Addr)
			fmt.Fprintf(os.Stdout, "本机在手机的「已配对设备」列表里显示为「%s」。\n", a.store.LocalName())
			fmt.Fprintln(os.Stdout, "现在可以直接使用：lanmate shell / lanmate cp / lanmate clip，或运行 lanmate 进入界面。")
			return nil
		}
		if errors.Is(err, client.ErrAuthFailed) {
			if attempt == 1 {
				fmt.Fprintln(os.Stderr, "配对码不正确，或手机端已锁定。请重新向手机发起配对后再试一次。")
				continue
			}
			fmt.Fprintln(os.Stderr, "再次失败。注意：连续 3 次失败手机端会锁定配对 5 分钟。")
		}
		return err
	}
	return errors.New("配对失败")
}
