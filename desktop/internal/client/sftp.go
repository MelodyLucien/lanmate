package client

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/pkg/sftp"
)

// tempSuffix 是传输中的临时文件后缀，成功后原子改名，失败则删除，不会留下半截目标文件。
const tempSuffix = ".lanmate-part"

const maxSymlinkDepth = 64

// FS 是手机端文件系统（经 sftp 子系统访问）。
type FS struct {
	c *sftp.Client
}

// FileInfo 是一个远端目录项。
type FileInfo struct {
	Name    string
	Size    int64
	Mode    os.FileMode
	ModTime time.Time
	Dir     bool
	Symlink bool // 本身是符号链接（Dir/Size 已按链接目标填充）
}

// SFTP 返回该连接上的文件系统句柄（连接内复用同一个 sftp 子系统通道）。
func (c *Conn) SFTP() (*FS, error) {
	c.sftpOnce.Do(func() {
		sc, err := sftp.NewClient(c.client)
		if err != nil {
			c.sftpErr = err
			return
		}
		c.sftp = &FS{c: sc}
	})
	if c.sftpErr != nil {
		return nil, fmt.Errorf("打开 sftp 子系统失败: %w", c.sftpErr)
	}
	return c.sftp, nil
}

// Close 关闭 sftp 通道。
func (f *FS) Close() error { return f.c.Close() }

func toInfo(name string, fi os.FileInfo) FileInfo {
	return FileInfo{
		Name:    name,
		Size:    fi.Size(),
		Mode:    fi.Mode(),
		ModTime: fi.ModTime(),
		Dir:     fi.IsDir(),
		Symlink: fi.Mode()&os.ModeSymlink != 0,
	}
}

// Stat 返回远端路径的属性（跟随符号链接）。
func (f *FS) Stat(p string) (FileInfo, error) {
	fi, err := f.c.Stat(p)
	if err != nil {
		return FileInfo{}, err
	}
	return toInfo(path.Base(p), fi), nil
}

// List 列出目录内容（不含 . 和 ..），目录在前。
func (f *FS) List(p string) ([]FileInfo, error) {
	entries, err := f.c.ReadDir(p)
	if err != nil {
		return nil, err
	}
	out := make([]FileInfo, 0, len(entries))
	for _, e := range entries {
		info := toInfo(e.Name(), e)
		if info.Symlink {
			// 目录里显示的是链接目标的大小和类型
			if st, err := f.c.Stat(path.Join(p, e.Name())); err == nil {
				info.Dir = st.IsDir()
				info.Size = st.Size()
				info.ModTime = st.ModTime()
				if st.IsDir() {
					info.Mode = st.Mode()
				}
			}
		}
		out = append(out, info)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Dir != out[j].Dir {
			return out[i].Dir
		}
		a, b := strings.ToLower(out[i].Name), strings.ToLower(out[j].Name)
		if a != b {
			return a < b
		}
		return out[i].Name < out[j].Name
	})
	return out, nil
}

// RealPath 把路径解析成绝对路径（含符号链接解析）。
func (f *FS) RealPath(p string) (string, error) { return f.c.RealPath(p) }

// StartDir 返回文件浏览器的起始目录：优先 /sdcard（用户可见的存储空间），
// 其次是 sftp 会话的当前目录。
func (f *FS) StartDir() string {
	if fi, err := f.c.Stat("/sdcard"); err == nil && fi.IsDir() {
		return "/sdcard"
	}
	if p, err := f.c.RealPath("."); err == nil && p != "" {
		return p
	}
	return "/"
}

// Mkdir 创建目录。
func (f *FS) Mkdir(p string) error { return f.c.Mkdir(p) }

// Rename 重命名/移动。
func (f *FS) Rename(oldName, newName string) error { return f.c.Rename(oldName, newName) }

// Remove 删除文件或空目录。
func (f *FS) Remove(p string) error { return f.c.Remove(p) }

// RemoveAll 递归删除文件或目录。
func (f *FS) RemoveAll(p string) error {
	fi, err := f.c.Lstat(p)
	if err != nil {
		return err
	}
	if !fi.IsDir() {
		return f.c.Remove(p)
	}
	entries, err := f.c.ReadDir(p)
	if err != nil {
		return err
	}
	var errs []error
	for _, e := range entries {
		if err := f.RemoveAll(path.Join(p, e.Name())); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", e.Name(), err))
		}
	}
	if err := f.c.RemoveDirectory(p); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// Progress 是传输过程中的进度快照。
type Progress struct {
	File      string // 当前文件
	FileIndex int    // 已开始（含当前）的文件序号，从 1 起
	Files     int    // 文件总数
	Done      int64  // 已传输字节（含当前文件已传部分）
	Total     int64  // 总字节
}

// ProgressFunc 在传输过程中被频繁调用（每块数据一次），实现方应自行节流。
type ProgressFunc func(p Progress)

// Failure 是一个传输失败的项目。
type Failure struct {
	Path string
	Err  error
}

// Result 是一次传输的汇总。单个文件失败不影响其余文件，失败项记录在 Failed 里。
type Result struct {
	Files  int // 成功的文件数
	Dirs   int // 创建的目录数
	Bytes  int64
	Failed []Failure
}

// Err 在有失败项时返回汇总错误。
func (r *Result) Err() error {
	if r == nil || len(r.Failed) == 0 {
		return nil
	}
	errs := make([]error, 0, len(r.Failed))
	for _, f := range r.Failed {
		errs = append(errs, fmt.Errorf("%s: %w", f.Path, f.Err))
	}
	return errors.Join(errs...)
}

type item struct {
	src, dst, display string
	size              int64
	mode              os.FileMode
	modTime           time.Time
}

type batch struct {
	dirs   []string
	files  []item
	Failed []Failure // 遍历阶段就跳过的项目
}

// Upload 把本地 local 上传到手机的 remote，语义与 cp 一致：remote 是已存在的
// 目录时放入其中，local 是目录时递归上传（remote 不存在时以其为根目录名）。
func (f *FS) Upload(ctx context.Context, local, remote string, prog ProgressFunc) (*Result, error) {
	li, err := os.Stat(local) // 跟随符号链接
	if err != nil {
		return nil, err
	}
	remote = path.Clean(remote)
	ri, rerr := f.c.Stat(remote)
	remoteIsDir := rerr == nil && ri.IsDir()

	b := &batch{}
	if li.IsDir() {
		root := remote
		if remoteIsDir {
			root = path.Join(remote, filepath.Base(local))
		}
		b.dirs = append(b.dirs, root)
		if err := collectLocal(ctx, local, root, b); err != nil {
			return nil, err
		}
	} else {
		dst := remote
		if remoteIsDir {
			dst = path.Join(remote, filepath.Base(local))
		}
		b.files = append(b.files, item{src: local, dst: dst, display: filepath.Base(local), size: li.Size(), mode: li.Mode(), modTime: li.ModTime()})
	}
	return f.run(ctx, b, true, prog)
}

// Download 把手机的 remote 下载到本地 local，语义与 cp 一致：local 是已存在的
// 目录时放入其中，remote 是目录时递归下载。
func (f *FS) Download(ctx context.Context, remote, local string, prog ProgressFunc) (*Result, error) {
	remote = path.Clean(remote)
	ri, err := f.c.Stat(remote)
	if err != nil {
		return nil, fmt.Errorf("手机上的 %s: %w", remote, err)
	}
	li, lerr := os.Stat(local)
	localIsDir := lerr == nil && li.IsDir()

	b := &batch{}
	if ri.IsDir() {
		root := local
		if localIsDir {
			root = filepath.Join(local, path.Base(remote))
		}
		b.dirs = append(b.dirs, root)
		if err := f.collectRemote(ctx, remote, root, b, 0); err != nil {
			b.Failed = append(b.Failed, Failure{Path: remote, Err: err})
		}
	} else {
		dst := local
		if localIsDir {
			dst = filepath.Join(local, path.Base(remote))
		}
		b.files = append(b.files, item{src: remote, dst: dst, display: path.Base(remote), size: ri.Size(), mode: ri.Mode(), modTime: ri.ModTime()})
	}
	return f.run(ctx, b, false, prog)
}

// collectLocal 遍历本地目录，收集待上传的目录和文件。不可读的子目录记为失败并跳过。
func collectLocal(ctx context.Context, lroot, rroot string, b *batch) error {
	return filepath.WalkDir(lroot, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if p == lroot {
				return err
			}
			b.Failed = append(b.Failed, Failure{Path: p, Err: err})
			if d != nil && d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		rel, _ := filepath.Rel(lroot, p)
		if d.IsDir() {
			if p != lroot {
				b.dirs = append(b.dirs, path.Join(rroot, filepath.ToSlash(rel)))
			}
			return nil
		}
		info, ierr := d.Info()
		if d.Type()&os.ModeSymlink != 0 {
			if info, ierr = os.Stat(p); ierr != nil || !info.Mode().IsRegular() {
				b.Failed = append(b.Failed, Failure{Path: p, Err: errors.New("符号链接不可用或指向特殊文件，已跳过")})
				return nil
			}
		}
		if ierr != nil {
			b.Failed = append(b.Failed, Failure{Path: p, Err: ierr})
			return nil
		}
		if !info.Mode().IsRegular() {
			b.Failed = append(b.Failed, Failure{Path: p, Err: errors.New("不是普通文件，已跳过")})
			return nil
		}
		b.files = append(b.files, item{src: p, dst: path.Join(rroot, filepath.ToSlash(rel)), display: filepath.ToSlash(rel), size: info.Size(), mode: info.Mode(), modTime: info.ModTime()})
		return nil
	})
}

// collectRemote 遍历远端目录，收集待下载的目录和文件。
func (f *FS) collectRemote(ctx context.Context, rroot, lroot string, b *batch, depth int) error {
	if depth > maxSymlinkDepth {
		return errors.New("目录层级过深（可能有符号链接环），已停止")
	}
	entries, err := f.c.ReadDir(rroot)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		rp := path.Join(rroot, e.Name())
		lp := filepath.Join(lroot, e.Name())
		if e.IsDir() {
			b.dirs = append(b.dirs, lp)
			if err := f.collectRemote(ctx, rp, lp, b, depth+1); err != nil {
				b.Failed = append(b.Failed, Failure{Path: rp, Err: err})
			}
			continue
		}
		info := e
		if e.Mode()&os.ModeSymlink != 0 {
			st, err := f.c.Stat(rp)
			if err != nil {
				b.Failed = append(b.Failed, Failure{Path: rp, Err: fmt.Errorf("无法解析符号链接: %w", err)})
				continue
			}
			info = st
			if st.IsDir() {
				b.dirs = append(b.dirs, lp)
				if err := f.collectRemote(ctx, rp, lp, b, depth+1); err != nil {
					b.Failed = append(b.Failed, Failure{Path: rp, Err: err})
				}
				continue
			}
		}
		if !info.Mode().IsRegular() {
			b.Failed = append(b.Failed, Failure{Path: rp, Err: errors.New("不是普通文件，已跳过")})
			continue
		}
		b.files = append(b.files, item{src: rp, dst: lp, display: e.Name(), size: info.Size(), mode: info.Mode(), modTime: info.ModTime()})
	}
	return nil
}

func (f *FS) run(ctx context.Context, b *batch, upload bool, prog ProgressFunc) (*Result, error) {
	res := &Result{Failed: append([]Failure(nil), b.Failed...)}
	var total int64
	for _, it := range b.files {
		total += it.size
	}
	m := &meter{prog: prog, files: len(b.files), total: total}
	for _, d := range b.dirs {
		if upload {
			err := f.c.MkdirAll(d)
			if err != nil {
				res.Failed = append(res.Failed, Failure{Path: d, Err: err})
				continue
			}
		} else if err := os.MkdirAll(d, 0o755); err != nil {
			res.Failed = append(res.Failed, Failure{Path: d, Err: err})
			continue
		}
		res.Dirs++
	}
	for _, it := range b.files {
		if err := ctx.Err(); err != nil {
			res.Failed = append(res.Failed, Failure{Path: it.display, Err: err})
			return res, err
		}
		var err error
		if upload {
			err = f.uploadFile(ctx, it, m)
		} else {
			err = f.downloadFile(ctx, it, m)
		}
		if err != nil {
			res.Failed = append(res.Failed, Failure{Path: it.display, Err: err})
			if ctx.Err() != nil {
				return res, ctx.Err()
			}
			continue
		}
		res.Files++
		res.Bytes += it.size
	}
	if prog != nil {
		prog(Progress{FileIndex: len(b.files), Files: len(b.files), Done: total, Total: total})
	}
	return res, nil
}

func (f *FS) uploadFile(ctx context.Context, it item, m *meter) error {
	src, err := os.Open(it.src)
	if err != nil {
		return err
	}
	defer src.Close()
	tmp := it.dst + tempSuffix
	dst, err := f.c.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC)
	if err != nil {
		return err
	}
	m.start(it.display)
	// sftp.File.ReadFrom 会并发发出多个写请求，比逐块 io.Copy 快得多。
	n, err := dst.ReadFrom(m.reader(ctx, src))
	dst.Close()
	if err != nil {
		f.c.Remove(tmp)
		return transferErr(ctx, n, err)
	}
	if err := f.commit(tmp, it.dst); err != nil {
		f.c.Remove(tmp)
		return err
	}
	perm := it.mode.Perm() | 0o400 // 手机上读回时至少要可读
	_ = f.c.Chmod(it.dst, perm)
	_ = f.c.Chtimes(it.dst, time.Now(), it.modTime)
	m.finish()
	return nil
}

// commit 把上传完的临时文件换成目标文件。
//
// SFTP v3 的 RENAME 规定“目标已存在则报错”，有的服务端（包括 MINA）严格执行。
// 所以目标已存在时先用 posix-rename@openssh.com 扩展（原子替换），
// 不支持就先删掉目标再改名。
func (f *FS) commit(tmp, dst string) error {
	if _, err := f.c.Stat(dst); err != nil {
		return f.c.Rename(tmp, dst)
	}
	if err := f.c.PosixRename(tmp, dst); err == nil {
		return nil
	}
	if err := f.c.Remove(dst); err != nil {
		return fmt.Errorf("目标 %s 已存在且无法替换: %w", dst, err)
	}
	return f.c.Rename(tmp, dst)
}

func (f *FS) downloadFile(ctx context.Context, it item, m *meter) error {
	src, err := f.c.Open(it.src)
	if err != nil {
		return err
	}
	defer src.Close()
	tmp := it.dst + tempSuffix
	perm := it.mode.Perm()
	if perm == 0 {
		perm = 0o644
	}
	dst, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, perm)
	if err != nil {
		return err
	}
	m.start(it.display)
	// sftp.File.WriteTo 会并发发出多个读请求。
	n, err := src.WriteTo(m.writer(ctx, dst))
	dst.Close()
	if err != nil {
		os.Remove(tmp)
		return transferErr(ctx, n, err)
	}
	if err := os.Rename(tmp, it.dst); err != nil {
		os.Remove(tmp)
		return err
	}
	_ = os.Chtimes(it.dst, time.Now(), it.modTime)
	m.finish()
	return nil
}

func transferErr(ctx context.Context, n int64, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return fmt.Errorf("传到 %s 时出错: %w", HumanSize(n), err)
}

// meter 维护一次传输的进度并把数据转发给 ProgressFunc。
type meter struct {
	prog   ProgressFunc
	files  int
	total  int64
	done   int64
	index  int
	cur    string
	curLen int64
}

func (m *meter) start(display string) {
	m.index++
	m.cur = display
	m.curLen = 0
	m.report()
}

func (m *meter) finish() {
	m.done += m.curLen
	m.curLen = 0
	m.report()
}

func (m *meter) report() {
	if m.prog == nil {
		return
	}
	m.prog(Progress{File: m.cur, FileIndex: m.index, Files: m.files, Done: m.done + m.curLen, Total: m.total})
}

func (m *meter) add(n int) {
	m.curLen += int64(n)
	m.report()
}

// writer 包装真正的写端（下载目标）：计数并在 ctx 结束时中止。
func (m *meter) writer(ctx context.Context, dst io.Writer) io.Writer {
	return &meterWriter{m: m, ctx: ctx, dst: dst}
}

type meterWriter struct {
	m   *meter
	ctx context.Context
	dst io.Writer
}

func (w *meterWriter) Write(p []byte) (int, error) {
	if err := w.ctx.Err(); err != nil {
		return 0, err
	}
	n, err := w.dst.Write(p)
	w.m.add(n)
	return n, err
}

// reader 包装真正的读端（上传来源）：计数并在 ctx 结束时中止。
func (m *meter) reader(ctx context.Context, src io.Reader) io.Reader {
	return &meterReader{m: m, ctx: ctx, src: src}
}

type meterReader struct {
	m   *meter
	ctx context.Context
	src io.Reader
}

func (r *meterReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	n, err := r.src.Read(p)
	r.m.add(n)
	return n, err
}

// HumanSize 把字节数格式化成人可读的大小。
func HumanSize(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for v := n / unit; v >= unit; v /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(n)/float64(div), "KMGTPE"[exp])
}
