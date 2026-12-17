# LanMate 需求与设计规格书

> 版本：v0.1（需求已与用户确认，可作为开发依据）
> 日期：2026-12-04
> 状态：**已实现并验证（v0.1.0）**。M0–M4 里程碑全部完成，桌面端与 Android 端均通过
> 端到端联调（桌面 JVM 伪手机 + API 34 模拟器 + 小米真机）。本文档的需求部分保持冻结，
> 仅状态、里程碑勾选与第 7 节的已实现扩展记录随进度更新。
> 本文档面向后续接手的开发 agent，请按此规格实现，不要擅自扩大或缩小范围。

---

## 1. 项目概述

**LanMate** 是一个手机-电脑局域网互联工具：

- 手机端安装 App 后在**后台常驻**，通过 mDNS 广播自己
- 电脑端运行单个 CLI/TUI 工具，**自动发现**同一局域网内的手机
- 连接后提供三大能力：
  1. **终端命令行**：电脑端操作手机的 shell（方向：电脑 → 手机）
  2. **文件传输**：电脑与手机之间双向传输文件
  3. **剪贴板同步**：电脑与手机之间双向同步剪贴板
- 首次连接通过 **6 位配对码**认证，之后进入信任列表免密连接

### 已确认的关键决策（用户拍板，勿更改）

| 决策点 | 结论 |
|---|---|
| 手机平台 | **仅 Android**（iOS 因系统不允许可靠的后台服务，明确不做） |
| 终端方向 | **电脑 → 手机**（电脑是客户端，手机是服务端；手机控制电脑不在 MVP 范围） |
| 桌面形态 | **TUI 终端界面**（不做 GUI；CLI 子命令 + TUI 交互） |
| 技术栈 | **Kotlin（Android）+ Go（桌面端）** |
| 配对方式 | **6 位配对码**（不做扫码，不做免配对） |
| MVP 功能边界 | shell + 文件传输 + **剪贴板同步**（通知同步不做，留给后续版本） |

### 名称约定

- 项目/仓库名：`lanmate`
- 桌面端 CLI 命令名：`lanmate`
- Android 包名建议：`dev.lanmate.app`
- mDNS 服务类型：`_lanmate._tcp`

---

## 2. 系统架构

### 2.1 总体拓扑

```
┌─ 手机 (Android, 服务端) ─────────┐        ┌─ 电脑 (Linux, 客户端) ─────────┐
│  App 前台 Service 常驻           │        │  lanmate 单静态二进制           │
│  ├─ 内嵌 SSH 服务端              │◄─ SSH ─►│  ├─ mDNS 扫描 (_lanmate._tcp)  │
│  │   ├─ shell 通道 (pty/exec)   │  TCP    │  ├─ SSH 客户端 → 内嵌终端 TUI   │
│  │   └─ SFTP 子系统 (文件传输)   │        │  ├─ SFTP 文件传输              │
│  ├─ 自定义剪贴板通道             │        │  ├─ 剪贴板同步通道              │
│  └─ mDNS 广播 (NsdManager)      │        │  └─ 配对码 UI                  │
└─────────────────────────────────┘        └───────────────────────────────┘
```

### 2.2 核心设计决策：复用 SSH 协议

**不自造协议。** 端口上跑标准 SSH（建议固定 `4422/tcp`，避免与系统 sshd 的 22 冲突）：

| 能力 | SSH 协议映射 | 说明 |
|---|---|---|
| 终端 shell | `session` 通道 + `pty-req`/`shell` | 电脑端获得完整交互式终端 |
| 文件传输 | `sftp` 子系统 | 目录浏览/上传/下载/删除一次搞定，兼容任何标准 SFTP 客户端 |
| 剪贴板同步 | **自定义通道** `lanmate-clipboard` | SSH 支持自定义 channel type：电脑端 `ssh.OpenChannel("lanmate-clipboard")`，MINA SSHD 注册同名 `ChannelFactory`。通道内跑简单 JSON 消息（见 3.4） |

这样做的收益：
- 加密、认证、完整性校验全部由 SSH 层保证
- 电脑端顺手兼容所有标准 ssh/scp/sftp 客户端（调试方便）
- Go 与 JVM 两侧的 SSH 库都极成熟

### 2.3 技术选型（已定）

| 端 | 组件 | 选型 | 备注 |
|---|---|---|---|
| Android | SSH 服务端 | **Apache MINA SSHD**（纯 JVM） | 支持 SFTP 子系统与自定义 Channel |
| Android | shell 来源 | `/system/bin/sh`（mksh） | Android 原生可执行，无需 root；后续可评估捆绑 busybox（以 `lib*.so` 形式放 jniLibs 规避 exec 限制） |
| Android | mDNS 广播 | `android.net.nsd.NsdManager` | 系统服务，注册 `_lanmate._tcp` |
| Android | 前台常驻 | Foreground Service + 常驻通知 | Android 8+ 必须前台服务 |
| 桌面 | mDNS 发现 | `grandcat/zeroconf`（纯 Go） | **不依赖 Avahi daemon**，保证 Ubuntu 最小安装/WSL/容器可用 |
| 桌面 | SSH 客户端 | `golang.org/x/crypto/ssh` | 纯 Go |
| 桌面 | SFTP | `pkg/sftp`（github.com/pkg/sftp） | 配合 x/crypto/ssh |
| 桌面 | TUI | `charmbracelet/bubbletea` + `lipgloss` | 纯 Go，不依赖 ncurses |
| 桌面 | CLI 框架 | `spf13/cobra` | 子命令：scan / pair / shell / cp / clip |
| 桌面 | 剪贴板读取 | X11: `xclip`/`xsel` 子进程或 Go 绑定；Wayland: `wl-clipboard` | Ubuntu 两者都可能出现，做探测降级 |

### 2.4 安全模型

1. **首次配对**：电脑发起连接 → 手机弹出 6 位数字配对码（60 秒有效）→ 电脑端输入 → 成功后电脑公钥/凭据写入手机信任列表，手机指纹写入电脑 `~/.config/lanmate/known_hosts`
2. **后续连接**：电脑端持有配对时交换的凭据直接认证（建议配对时交换一对随机 token 存两端，作为 SSH 密码认证；或生成客户端密钥对上传公钥）
3. **拒绝裸奔**：无配对的连接一律拒绝；配对码限速（3 次失败锁定 5 分钟）
4. **传输加密**：SSH 层天然加密，无需额外处理
5. 通知中不展示配对码明文之外的敏感信息

---

## 3. 功能需求（FR）

### FR-1 设备发现
- 电脑端 `lanmate scan`：扫描局域网内所有 `_lanmate._tcp` 服务，列出：设备名、IP、端口、是否已配对
- 手机端 App 打开即注册 mDNS 服务，服务名默认手机型号（可在 App 内改）
- TUI 主界面直接展示发现列表，选择即连接
- 发现与连接均支持 Ctrl+C 随时中断

### FR-2 配对
- `lanmate pair`：交互式选择设备 → 输入手机上显示的 6 位码 → 完成信任交换
- 手机端配对界面：显示配对码 + 已配对设备列表（可撤销单个设备）
- 已配对设备信息双端持久化（手机：App 私有存储；电脑：`~/.config/lanmate/`）

### FR-3 终端 shell（电脑 → 手机）
- `lanmate shell`（或 TUI 内选中设备回车）：打开手机 shell 的交互式终端
- 要求：pty 尺寸随终端窗口同步（SIGWINCH）、Ctrl+C 等控制键透传、退出码正确回传
- 手机的 shell 即 Android 的 `/system/bin/sh`（mksh），可用基础 Unix 工具集（toybox）

### FR-4 文件传输（双向）
- `lanmate cp <本地路径> <设备名:远程路径>` 与 `lanmate cp <设备名:远程路径> <本地路径>`（scp 风格）
- 递归目录传输必须支持
- TUI 内提供文件浏览器模式：浏览手机目录、上传/下载/删除
- 传输中显示进度条；单文件失败不影响整批

### FR-5 剪贴板同步（双向）
- 电脑剪贴板变化 → 自动推送到手机；手机剪贴板变化 → 自动推送到电脑
- **Android 10+ 系统限制**：后台应用不能读写系统剪贴板，绕行方案（已与用户说明）：
  - **电脑 → 手机**：收到新剪贴板内容 → 手机弹高优先级通知「收到剪贴板内容，点击写入」→ 用户点击后由前台交互写入（部分 ROM 允许服务直接写，做能力探测，能用则自动写）
  - **手机 → 电脑**：App 内提供「无障碍服务」引导开启（AccessibilityEvent 读剪贴板，KDE Connect 同款方案）；未开启时提供 App 内手动「发送剪贴板」按钮
- 自定义通道 `lanmate-clipboard` 内消息格式：
  ```json
  {"v":1, "type":"clipboard", "origin":"pc"|"phone", "mime":"text/plain", "data":"...", "ts":1733300000}
  ```
- 电脑端退出 TUI 后 `lanmate clip` 也可独立跑一个纯剪贴板同步进程

### FR-6 安装与分发（用户明确要求：Linux 好安装）
- 桌面端产物为 **CGO_ENABLED=0 完全静态二进制**，分 amd64/arm64
- 分发渠道（按优先级）：
  1. `install.sh` 一行脚本（rustup 式）：识别架构 → 从 GitHub Release 下载 → 装到 `~/.local/bin` → 提示 PATH 与补全
  2. goreleaser 产出 `deb`/`rpm`/`tar.gz` + SHA256
  3. 后期：自建 apt 仓库（PPA）、snap、AUR
- CI：GitHub Actions + goreleaser，打 tag 全自动发布，无手工步骤
- Android 端：Release 附 APK（universal）；目标后期上 F-Droid

---

## 4. 非功能需求（NFR）

| 项 | 要求 |
|---|---|
| NFR-1 零依赖安装 | 桌面端二进制在 Ubuntu 20.04+ 最小安装、WSL2、Docker 容器内均可直接运行（不依赖 Avahi/ncurses/libssl） |
| NFR-2 常驻功耗 | 手机端后台服务空闲时 CPU 占用≈0；通知常驻但不发声 |
| NFR-3 断连恢复 | SSH 断开后终端报错退出（MVP 不做自动重连）；文件传输支持手动重试，SFTP 单文件断点续传为加分项 |
| NFR-4 兼容性 | 手机端支持 Android 8.0+（minSdk 26），目标 SDK 按当前 Play 要求；电脑端支持 Linux amd64/arm64 |
| NFR-5 安全 | 见 2.4；日志中不打印配对码/token |
| NFR-6 体积 | 桌面端二进制目标 < 20 MB |

---

## 5. 里程碑规划

### M0 环境准备（未完成部分接手时先做）
- [x] Go 已下载但**尚未安装**：tarball 在 `~/code/downloads/go1.23.4.linux-amd64.tar.gz`（国内下载源 golang.google.cn，已验证可用）
      安装：解压到 `/usr/local/go`，PATH 加 `/usr/local/go/bin:~/go/bin`（写入 `~/.bashrc`）
- [x] GOPROXY 建议设为 `https://goproxy.cn,direct`（本机访问 go.dev 官方代理不稳定）
- [x] Android SDK **未安装**（约 2-3 GB）：安装 cmdline-tools → platform-tools → platforms;android-34 → build-tools；JDK 需 17（当前系统是 11，需 `apt install openjdk-17-jdk`）；adb 已可用，便于真机调试
- [ ] 用户手机需开启 USB 调试以安装调试版 APK

### M1 桌面端骨架（可独立验证）
- [x] `~/code/lanmate` 初始化 Go module（module 名建议 `github.com/<user>/lanmate`）
- [x] cobra 骨架：`lanmate version` / `scan` / `pair` / `shell` / `cp` / `clip`
- [x] zeroconf 扫描实现（先用 mac 上或其他机器 mock 一个 `_lanmate._tcp` 服务验证扫描）
- [x] bubbletea TUI 主界面：设备列表 + 状态栏

### M2 Android 端核心
- [x] Kotlin 工程骨架（前台 Service + MINA SSHD 跑通端口 4422）
- [x] shell 通道打通（电脑 `lanmate shell` 能进手机 shell）
- [x] SFTP 子系统打通（`lanmate cp` 单文件互传）
- [x] mDNS 注册 + 配对码流程

### M3 剪贴板 + TUI 完善
- [x] 自定义 `lanmate-clipboard` 通道
- [x] 电脑端剪贴板监听（X11/Wayland 探测）
- [x] 手机端通知写入 + 无障碍服务方案
- [x] TUI 文件浏览器

### M4 打磨与发布
- [x] install.sh + goreleaser + GitHub Actions
- [x] APK 签名、Release
- [x] README 与用户文档

---

## 6. 已知风险与坑（前人踩坑记录，务必阅读）

1. **Android 剪贴板后台限制**（Android 10+）：见 FR-5，不要尝试直接后台读写，会被静默拒绝
2. **Android 幽灵进程查杀**（Android 12+）：后台进程会被系统杀死。前台 Service 可缓解；若调试 Termux 类问题，需开发者选项中关闭 phantom process monitoring。LanMate 自身必须以前台服务运行并把通知做稳
3. **exec 限制**（Android 10+，targetSdk 29+）：app 数据目录下二进制不可执行。当前方案只用 `/system/bin/sh` 规避；若要捆绑 busybox，必须以 `jniLibs/<abi>/libbusybox.so` 形式打包
4. **mDNS 被路由器过滤**：部分路由器/AP 隔离会禁多播，发现失败时文档要引导用户检查 AP 隔离；预留 `lanmate connect <ip>` 手动直连兜底（实现成本低，建议 M1 就带上）
5. **端口 22 冲突**：手机端无系统 sshd，但为约定清晰仍用 4422，mDNS 公告中携带真实端口
6. **Wayland 剪贴板**：`wl-clipboard` 与 X11 工具不通用，必须运行时探测（`$WAYLAND_DISPLAY` / `$DISPLAY`）
7. **国内网络**：Go 官方源与 Go 模块代理可能不稳，统一用 `golang.google.cn` 下载源 + `goproxy.cn` 模块代理

---

## 7. 未来扩展（明确不在 MVP 内，勿顺手实现）

**v0.1.0 开发期间由用户追加并已实现的扩展**：
- **FTP 共享**（手机端开关）：电脑资源管理器直接访问 `ftp://手机IP:2122` 图形化管理
  手机文件与互传，电脑端零安装。带随机 6 位访问码（每次开启更换）、chroot `/sdcard`、
  非空目录递归删除；明文协议风险已在界面与 README 标注，敏感文件建议走 SSH 通道。

- iOS 端（受系统后台限制，需另行调研）
- 手机 → 电脑方向的终端控制
- 通知同步
- 自动重连、断点续传增强
- snap/AUR/F-Droid 官方渠道
- 多设备并行管理界面

---

## 8. 目录结构规划

```
~/code/lanmate/
├── docs/
│   └── SPEC.md            ← 本文档
├── desktop/               ← Go 桌面端（go.mod 放这里）
│   ├── cmd/lanmate/       ← cobra 入口
│   ├── internal/discovery/← mDNS 扫描
│   ├── internal/pairing/  ← 配对与信任存储
│   ├── internal/client/   ← SSH/SFTP/剪贴板通道封装
│   └── internal/tui/      ← bubbletea 界面
├── android/               ← Kotlin 工程（Gradle wrapper）
│   └── app/
├── scripts/
│   └── install.sh
└── .goreleaser.yml
```

（注：desktop 与 android 分开，各自独立构建，互不污染。）
