# LanMate

手机-电脑局域网互联工具：在电脑上操作手机的终端、互传文件、同步剪贴板。

当前版本 **v0.1.0**（tag 已打，推送到 GitHub 即触发自动发布）。

```
┌─ 手机 (Android, 服务端) ─────────┐        ┌─ 电脑 (Linux, 客户端) ─────────┐
│  LanMate App 前台服务常驻        │        │  lanmate 单个静态二进制         │
│  ├─ 内嵌 SSH 服务端 (端口 4422)  │◄─ SSH ─►│  ├─ mDNS 自动发现 (_lanmate._tcp)│
│  ├─ shell 通道 (真实 pty)        │  TCP    │  ├─ 内嵌终端 / 文件浏览器 TUI    │
│  ├─ SFTP 子系统                  │        │  ├─ SFTP 文件传输               │
│  ├─ 剪贴板同步通道               │        │  └─ 剪贴板同步                  │
│  └─ FTP 共享 (端口 2122，可选)   │        │    资源管理器 ftp:// 直连        │
└─────────────────────────────────┘        └────────────────────────────────┘
```

首次连接用 **6 位配对码** 认证（60 秒有效，连续 3 次输错锁定 5 分钟）；配对成功后进入
双端的信任列表，之后免密直连。所有流量走标准 SSH（公钥认证），没有自造协议。

## 功能

- **终端**：`lanmate shell` 在电脑上操作手机的 `/system/bin/sh`，真实 pty——Ctrl+C、
  窗口尺寸同步（SIGWINCH）、退出码回传都正确。
- **文件传输**：`lanmate cp`（scp 风格，支持目录递归、进度条、失败不打断整批），
  TUI 里还有双面板文件浏览器。
- **剪贴板同步**：`lanmate clip` 或 TUI 里按 `b`，双向同步，防回环。
  Android 10+ 后台不能读写剪贴板，手机端的做法：
  - 电脑 → 手机：能直接写就自动写（写后读回校验），写不了发高优先级通知，点击由前台写入；
  - 手机 → 电脑：开启无障碍服务后自动推送（KDE Connect 同款方案），或用 App 内「发送剪贴板」按钮。
- **FTP 共享**（可选开关）：手机上点一下，电脑资源管理器输 `ftp://手机IP:2122` 就能图形化
  管理手机文件与互传，电脑端零安装（详见下文）。

## 快速开始

### 1. 手机端

安装 [Release 里的 APK](https://github.com/MelodyLucien/lanmate/releases)（universal，Android 8.0+），
打开 App 点「启动服务」，按界面引导授予：**所有文件访问**、**无障碍服务**、**忽略电池优化**。
需要图形化文件管理时，再点「开启 FTP 共享」（见下文）。

### 2. 电脑端

```sh
curl -fsSL https://raw.githubusercontent.com/MelodyLucien/lanmate/main/scripts/install.sh | sh
```

或从 [Releases](https://github.com/MelodyLucien/lanmate/releases) 下载
`lanmate_linux_amd64.tar.gz`（或 arm64），解压放到 PATH 里。

### 3. 连接

```sh
lanmate scan             # 发现局域网里的手机（找不到多半是路由器开了 AP 隔离）
lanmate pair             # 选择设备，输入手机上显示的 6 位配对码
lanmate shell            # 进入手机的终端
lanmate cp ./报表.pdf "手机名:/sdcard/Download/"   # 上传；反向同理
lanmate clip             # 剪贴板同步
lanmate                  # 不带参数进入交互式 TUI
lanmate connect 192.168.1.23   # mDNS 不通时按 IP 直连兜底
```

## FTP 共享（图形化文件管理，无需安装任何东西）

手机端 LanMate 界面点「开启 FTP 共享」后，屏幕会显示地址和 6 位访问码（每次开启都会更换）。
在电脑的文件管理器地址栏输入：

```
ftp://手机IP:2122
```

用户名 `lanmate`，密码就是手机上显示的访问码。之后像本地文件夹一样浏览、拖拽上传下载。
删除文件夹时会整棵递归删除（FTP 本身只能删空目录，LanMate 服务端做了兼容），请确认后再删。
- Linux（Nautilus）：地址栏直接输入 `ftp://192.168.1.x:2122`；或 `curl -T 文件 --ftp-skip-pasv-ip ftp://lanmate:访问码@IP:2122/路径/`
- Windows：资源管理器地址栏输入 ftp 地址
- FTP 是明文协议，适合局域网便利场景；**敏感文件请用 `lanmate cp`（SSH 加密）**
- 前提：手机已授予「所有文件访问」；共享只暴露 `/sdcard`，关闭开关立即失效

## 命令参考

| 命令 | 说明 |
|---|---|
| `lanmate` | 交互式 TUI：设备列表、连接终端、文件浏览器（`f`）、剪贴板（`b`） |
| `lanmate scan [--watch]` | 扫描 `_lanmate._tcp`；`--watch` 持续监视 |
| `lanmate pair [设备名\|IP]` | 配对；`--forget` 忘记本机侧记录 |
| `lanmate shell [设备] [-- 命令]` | 交互式 shell 或执行单条命令 |
| `lanmate cp <本地> <设备:路径>` | 双向传输（`设备:端口:路径` 可指定端口） |
| `lanmate clip [设备] [--interval 1s]` | 独立剪贴板同步进程 |
| `lanmate connect <ip[:port]>` | 手动直连（mDNS 被过滤时的兜底） |

桌面端数据（客户端密钥、known_hosts、设备列表）在 `~/.config/lanmate/`；
手机端数据（主机密钥、信任列表）在应用私有目录，卸载即清空。

## 从源码构建

桌面端（需要 Go 1.23+）：

```sh
cd desktop
go build -o lanmate ./cmd/lanmate     # CGO_ENABLED=0，纯静态
go test -race ./...                   # 全部测试（含 Go 参考手机端）
```

Android 端（需要 JDK 17、Android SDK 34、NDK 27.3、CMake 3.22.1）：

```sh
cd android
./gradlew :app:assembleDebug          # 产物在 app/build/outputs/apk/debug/
./gradlew :app:testDebugUnitTest      # 39 个 JVM 测试（配对状态机 / 信任列表 / 协议 / SSH 集成 / FTP）
./gradlew :app:runFakePhone --args="14422"   # 桌面 JVM 上跑一个完整「伪手机」做联调
```

联调（伪手机在桌面 JVM 上提供全套 SSH 服务，不需要 Android 设备）：

```sh
LANMATE_FAKE_PHONE=127.0.0.1:14422 LANMATE_E2E_DIR=/tmp/lanmate-e2e \
  go test ./internal/client/ -run TestKotlinFakePhoneClipboard   # 剪贴板 e2e
lanmate --dir /tmp/lanmate-e2e shell 127.0.0.1:14422 -- echo hi   # shell / cp 同理
```

## 发布

推送 `v*` tag 即全自动发布（GitHub Actions）：goreleaser 产出 amd64/arm64 的
tar.gz / deb / rpm + SHA256，Gradle 产出签名 APK，全部附到同一个 Release。
签名密钥通过 secrets（`LANMATE_KEYSTORE_BASE64` 等）提供，缺省时退回 debug 签名。

## 安全模型

- 手机端只开 publickey + keyboard-interactive（配对码）两种认证，无密码登录；
- 陌生的电脑连入时手机屏幕出现配对码，没人输入就 60 秒自动作废；
- 配对码 3 次失败锁定 5 分钟，锁定状态重启 App 也不会重置；
- 主机密钥与设备 ID（公钥指纹）公告在 mDNS TXT 里，电脑端会校验一致性；
- FTP 共享必须带随机访问码（每次开启更换），只暴露 `/sdcard`，关闭立即失效；
  FTP 为明文协议，敏感文件请走 `lanmate cp`（SSH 加密）；
- 端口转发、代理转发一律不提供；日志与通知不打印配对码以外的敏感信息。

## 许可

MIT
