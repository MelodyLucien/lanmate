package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/MelodyLucien/lanmate/internal/client"
	"github.com/MelodyLucien/lanmate/internal/discovery"
)

func newCpCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "cp <源> <目标>",
		Short: "与手机互传文件 / 目录（scp 风格，递归目录，带进度）",
		Long: `在电脑和手机之间复制文件或目录，用法与 scp 类似，远程路径写成「设备:路径」：

  lanmate cp ./报告.pdf "Pixel 8:/sdcard/Download/"        上传
  lanmate cp "Pixel 8:/sdcard/DCIM/IMG_0001.jpg" ./照片/     下载
  lanmate cp ./photos 192.168.1.23:4422:/sdcard/Pictures/    按 IP 上传整个目录

目标端写已存在的目录时放入其中；目录会递归传输。单个文件失败不影响其余文件，
结束后汇总失败项并以非 0 退出。`,
		Args:          cobra.ExactArgs(2),
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		a, err := openApp(cmd)
		if err != nil {
			return err
		}
		spec, err := parseCpArgs(args)
		if err != nil {
			return err
		}
		if spec.device.ID == "" && !isIPTarget(spec.deviceArg) {
			// 远程部分是设备名：按名称解析（已配对的用保存的地址）
			spec.device, err = a.resolve(spec.deviceArg)
			if err != nil {
				return err
			}
		}
		c, err := a.dial(spec.device, false, nil)
		if err != nil {
			return err
		}
		defer c.Close()
		fs, err := c.SFTP()
		if err != nil {
			return err
		}
		prog := &cpProgress{w: cmd.ErrOrStderr(), enabled: a.stderrIsTTY, width: 100}
		if w, _, err := term.GetSize(int(os.Stderr.Fd())); err == nil && w > 1 {
			prog.width = w - 1
		}
		var res *client.Result
		if spec.upload {
			res, err = fs.Upload(a.ctx, spec.local, spec.remote, prog.update)
		} else {
			res, err = fs.Download(a.ctx, spec.remote, spec.local, prog.update)
		}
		prog.finish()
		return reportCp(cmd.OutOrStdout(), cmd.ErrOrStderr(), a, c.Device().Name, spec, res, err)
	}
	return cmd
}

type cpSpec struct {
	deviceArg string
	device    discovery.Device
	remote    string
	local     string
	upload    bool
}

// splitRemote 把「设备:路径」拆开。优先在后面紧跟绝对路径（/ 或 ~ 开头）的
// 冒号处切分，这样 "192.168.1.5:4422:/sdcard/x"、"Pixel 8:/sdcard" 都能正确解析；
// 否则退回到第一个冒号（相对路径）。
func splitRemote(arg string) (device, rpath string, ok bool) {
	for i := 0; i < len(arg); i++ {
		if arg[i] != ':' {
			continue
		}
		rest := arg[i+1:]
		if rest == "" || rest[0] == '/' || rest[0] == '~' {
			return arg[:i], rest, true
		}
	}
	if i := strings.Index(arg, ":"); i >= 0 {
		return arg[:i], arg[i+1:], true
	}
	return "", "", false
}

// parseCpArgs 判断两个参数里哪一个是远程路径。
func parseCpArgs(args []string) (*cpSpec, error) {
	type side struct {
		arg    string
		device string
		rpath  string
		local  bool
	}
	sides := make([]side, 2)
	for i, arg := range args {
		if _, err := os.Stat(arg); err == nil {
			sides[i] = side{arg: arg, local: true}
			continue
		}
		if dev, rpath, ok := splitRemote(arg); ok && dev != "" {
			sides[i] = side{arg: arg, device: dev, rpath: rpath}
			continue
		}
		sides[i] = side{arg: arg, local: true}
	}
	switch {
	case !sides[0].local && !sides[1].local:
		return nil, errors.New("源和目标不能都是手机上的路径")
	case sides[0].local && sides[1].local:
		return nil, errors.New("需要至少一个「设备:路径」形式的远程路径，例如\n  lanmate cp ./a.txt \"Pixel 8:/sdcard/Download/\"\n  lanmate cp \"Pixel 8:/sdcard/Download/a.txt\" ./")
	}
	spec := &cpSpec{}
	if sides[0].local {
		// 本地 → 手机：上传
		spec.local, spec.upload = sides[0].arg, true
		spec.deviceArg, spec.remote = sides[1].device, sides[1].rpath
	} else {
		// 手机 → 本地：下载
		spec.local, spec.upload = sides[1].arg, false
		spec.deviceArg, spec.remote = sides[0].device, sides[0].rpath
	}
	if spec.remote == "" {
		spec.remote = "."
	}
	// 下载数据时本地目标如果是目录，交给 FS 处理；这里只补齐父目录便于报错定位
	if !spec.upload {
		spec.local = filepath.Clean(spec.local)
	}
	if isIPTarget(spec.deviceArg) {
		dev, err := discovery.ParseTarget(spec.deviceArg)
		if err != nil {
			return nil, err
		}
		spec.device = dev
	}
	return spec, nil
}

func reportCp(out, errW io.Writer, a *app, name string, spec *cpSpec, res *client.Result, err error) error {
	if res == nil {
		if a.ctx.Err() != nil {
			return a.ctx.Err()
		}
		return fmt.Errorf("传输失败: %w", err)
	}
	verb := "上传到"
	if !spec.upload {
		verb = "下载自"
	}
	fmt.Fprintf(out, "已%s「%s」%s\n", verb, name, summarizeResult(res))
	for _, f := range res.Failed {
		fmt.Fprintf(errW, "失败  %s: %v\n", f.Path, f.Err)
	}
	if a.ctx.Err() != nil {
		fmt.Fprintln(errW, "传输被中断。")
		return a.ctx.Err()
	}
	if len(res.Failed) > 0 {
		return &exitError{code: 1}
	}
	return nil
}

func summarizeResult(r *client.Result) string {
	s := fmt.Sprintf("：%d 个文件", r.Files)
	if r.Dirs > 0 {
		s += fmt.Sprintf("、%d 个目录", r.Dirs)
	}
	if r.Bytes > 0 {
		s += fmt.Sprintf("，共 %s", client.HumanSize(r.Bytes))
	}
	if n := len(r.Failed); n > 0 {
		s += fmt.Sprintf("；%d 项失败", n)
	}
	return s
}

// cpProgress 在 stderr 上绘制单行进度条（仅在 stderr 是终端时）。
type cpProgress struct {
	w         io.Writer
	enabled   bool
	width     int
	lastDraw  time.Time
	file      string
	fileStart time.Time
	fileBase  int64
	drawn     bool
}

func (p *cpProgress) update(pr client.Progress) {
	if !p.enabled {
		return
	}
	if pr.File != p.file {
		p.file, p.fileStart, p.fileBase = pr.File, time.Now(), pr.Done
	}
	now := time.Now()
	if now.Sub(p.lastDraw) < 80*time.Millisecond && pr.Done < pr.Total {
		return
	}
	p.lastDraw = now
	var b strings.Builder
	if pr.Files > 1 {
		fmt.Fprintf(&b, "[%d/%d] ", pr.FileIndex, pr.Files)
	}
	b.WriteString(pr.File)
	if pr.Total > 0 {
		const barW = 24
		filled := int(float64(barW) * float64(pr.Done) / float64(pr.Total))
		if filled > barW {
			filled = barW
		}
		bar := strings.Repeat("█", filled) + strings.Repeat("░", barW-filled)
		fmt.Fprintf(&b, "  %s %3.0f%%  %s/%s", bar, 100*float64(pr.Done)/float64(pr.Total), client.HumanSize(pr.Done), client.HumanSize(pr.Total))
		if sec := now.Sub(p.fileStart).Seconds(); sec > 0.3 && pr.Done > p.fileBase {
			fmt.Fprintf(&b, "  %s/s", client.HumanSize(int64(float64(pr.Done-p.fileBase)/sec)))
		}
	}
	fmt.Fprintf(p.w, "\r\x1b[K%s", clipLine(b.String(), p.width))
	p.drawn = true
}

func (p *cpProgress) finish() {
	if p.drawn {
		fmt.Fprint(p.w, "\r\x1b[K")
	}
}

func clipLine(s string, w int) string {
	r := []rune(s)
	if len(r) <= w {
		return s
	}
	return string(r[:w-1]) + "…"
}
