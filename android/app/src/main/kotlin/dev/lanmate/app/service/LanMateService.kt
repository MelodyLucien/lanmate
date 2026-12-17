package dev.lanmate.app.service

import android.app.Service
import android.content.Intent
import android.content.pm.ServiceInfo
import android.net.wifi.WifiManager
import android.os.Build
import android.os.IBinder
import android.provider.Settings
import android.util.Log
import dev.lanmate.app.core.LanMateServer
import dev.lanmate.app.core.PairingManager
import dev.lanmate.app.core.PairingAuthenticator
import dev.lanmate.app.core.ProcessShellSpawner
import dev.lanmate.app.core.ShellCommand
import dev.lanmate.app.core.TrustStore
import dev.lanmate.app.core.HostKeys
import dev.lanmate.app.platform.AndroidPtyStreams
import dev.lanmate.app.platform.Notifications
import dev.lanmate.app.platform.NsdAdvertiser
import dev.lanmate.app.platform.PhoneClipboardHub
import java.io.File
import java.net.BindException

/**
 * 前台常驻服务：启动 SSH 服务端（4422）、注册 mDNS、管理配对通知与剪贴板桥。
 * 通知类型 connectedDevice（需要 CHANGE_WIFI_MULTICAST_STATE 权限之一，已声明）。
 */
class LanMateService : Service() {

    private var server: LanMateServer? = null
    private var nsd: NsdAdvertiser? = null
    private var multicastLock: WifiManager.MulticastLock? = null
    private var trustStore: TrustStore? = null
    private var pairing: PairingManager? = null
    private var ftp: dev.lanmate.app.core.FtpShareManager? = null

    override fun onBind(intent: Intent?): IBinder? = null

    override fun onCreate() {
        super.onCreate()
        Notifications.ensureChannels(this)
        // pty 的 fd → 流 封装只在 Android 上可用（桌面 JVM 单测装反射实现）
        dev.lanmate.app.core.FdStreams.opener = AndroidPtyStreams()
    }

    override fun onStartCommand(intent: Intent?, flags: Int, startId: Int): Int {
        when (intent?.action) {
            ACTION_STOP -> {
                stopLanMate()
                return START_NOT_STICKY
            }
            ACTION_CANCEL_PAIRING -> {
                pairing?.cancel()
                return START_STICKY
            }
            ACTION_FTP_START -> {
                startFtpShare()
                return START_STICKY
            }
            ACTION_FTP_STOP -> {
                stopFtpShare()
                return START_STICKY
            }
            else -> startLanMate()
        }
        return START_STICKY
    }

    /** FTP 共享开关：把 /sdcard 以 ftp://<IP>:2122 暴露给局域网，访问码随机生成。 */
    private fun startFtpShare() {
        val root = File("/sdcard")
        if (!root.isDirectory || !root.canRead()) {
            ServiceState.log("FTP 需要先授予「所有文件访问」权限")
            return
        }
        if (ftp?.isRunning == true) {
            return
        }
        val manager = dev.lanmate.app.core.FtpShareManager(rootDir = root)
        val code = try {
            manager.start()
        } catch (e: Exception) {
            Log.w(TAG, "FTP 共享启动失败", e)
            ServiceState.log("FTP 共享启动失败：${e.message}")
            return
        }
        ftp = manager
        val ip = localLanAddress() ?: "127.0.0.1"
        ServiceState.ftp.value = ServiceState.FtpShare(
            address = "ftp://$ip:${dev.lanmate.app.core.FtpShareManager.DEFAULT_PORT}",
            accessCode = code,
            rootPath = root.path,
        )
        ServiceState.log("FTP 共享已开启：ftp://$ip（访问码已刷新）")
    }

    private fun stopFtpShare() {
        ftp?.stop()
        ftp = null
        ServiceState.ftp.value = null
        ServiceState.log("FTP 共享已关闭")
    }

    /** 本机的局域网 IPv4（Wi-Fi / 热点），给界面显示连接地址用。 */
    private fun localLanAddress(): String? {
        return java.net.NetworkInterface.getNetworkInterfaces().asSequence()
            .filter { it.isUp && !it.isLoopback }
            .flatMap { it.inetAddresses.asSequence() }
            .firstOrNull { it is java.net.Inet4Address && !it.isLoopbackAddress }
            ?.hostAddress
    }

    private fun deviceName(): String =
        TrustStore.sanitizeName(Build.MODEL?.ifBlank { null } ?: "Android 设备")

    private fun startLanMate() {
        if (server != null) {
            updateForegroundNotification()
            return
        }
        val filesDir = filesDir.apply { mkdirs() }

        // Android 没有「用户主目录」，MINA 的 PathUtils 静态初始化会直接抛异常；
        // 把它指到应用私有目录，sftp 的 "~" 也就有了落点
        org.apache.sshd.common.util.io.PathUtils.setUserHomeFolderResolver {
            java.nio.file.Paths.get(filesDir.path)
        }

        val hostKeys = HostKeys(File(filesDir, "host.key"))
        val hostKey = hostKeys.loadOrCreate()

        val store = TrustStore(File(filesDir, "devices.json")).also { trustStore = it }
        store.listener = { ServiceState.devices.value = store.list() }
        ServiceState.devices.value = store.list()
        ServiceState.trustStore = store
        ServiceState.deviceId.value = hostKey.id
        ServiceState.fingerprint.value = hostKey.fingerprint

        val prefs = getSharedPreferences("lanmate", MODE_PRIVATE)
        ServiceState.lockUntil.value = prefs.getLong("pairing.lockUntil", 0L)
        val pairingManager = PairingManager(
            notifier = PairingNotifier(),
            initialLockUntil = prefs.getLong("pairing.lockUntil", 0L),
            onLockChanged = { lockUntil ->
                prefs.edit().putLong("pairing.lockUntil", lockUntil).apply()
                ServiceState.lockUntil.value = lockUntil
            },
        ).also { pairing = it }

        val authenticator = PairingAuthenticator(store, pairingManager) { deviceName() }

        val hub = PhoneClipboardHub(applicationContext, { deviceName() }) { ServiceState.log(it) }
        ServiceState.hub = hub

        val spawner = ProcessShellSpawner("/system/bin/sh")
        val workingDir = pickWorkingDirectory()

        val lanMate = LanMateServer(
            hostKey = hostKey.keyPair,
            authenticator = authenticator,
            commandFactory = { session, command ->
                ShellCommand(session, spawner, command, ::baseEnvironment, workingDir)
            },
            clipboardHub = hub,
            sftpHome = filesDir.toPath(),
        )
        try {
            lanMate.start()
        } catch (e: BindException) {
            // 4422 被别的应用占了：让系统分配端口，mDNS 会公告真实端口
            Log.w(TAG, "端口 4422 被占用，改用随机端口", e)
            ServiceState.log("端口 4422 被占用，改用随机端口")
            val fallback = LanMateServer(
                hostKey = hostKey.keyPair,
                authenticator = authenticator,
                commandFactory = { session, command ->
                    ShellCommand(session, spawner, command, ::baseEnvironment, workingDir)
                },
                clipboardHub = hub,
                sftpHome = filesDir.toPath(),
                requestedPort = 0,
            )
            fallback.start()
            server = fallback
        } catch (e: Exception) {
            Log.e(TAG, "SSH 服务启动失败", e)
            ServiceState.log("服务启动失败：${e.message}")
            stopSelf()
            return
        }
        if (server == null) {
            server = lanMate
        }
        val sshd = server!!

        // mDNS 在很多路由器上需要多播锁才能收到/响应
        val wifi = applicationContext.getSystemService(WIFI_SERVICE) as WifiManager
        val lock = wifi.createMulticastLock("lanmate-mdns").apply {
            setReferenceCounted(false)
            acquire()
        }
        multicastLock = lock

        val advertiser = NsdAdvertiser(applicationContext)
        advertiser.start(deviceName(), sshd.port, hostKey.id) { status -> ServiceState.log(status) }
        nsd = advertiser

        startForegroundCompat()
        ServiceState.running.value = true
        ServiceState.port.value = sshd.port
        ServiceState.log("服务已启动：端口 ${sshd.port}，设备 ID ${hostKey.id.take(12)}…")
    }

    private fun stopLanMate() {
        stopFtpShare()
        nsd?.stop()
        nsd = null
        multicastLock?.takeIf { it.isHeld }?.release()
        multicastLock = null
        pairing?.cancel()
        runCatching { server?.stop() }
        server = null
        trustStore?.listener = null
        Notifications.cancel(this, Notifications.ID_PAIRING)
        Notifications.cancel(this, Notifications.ID_SERVICE)
        ServiceState.reset()
        ServiceState.log("服务已停止")
        stopForeground(STOP_FOREGROUND_REMOVE)
        stopSelf()
    }

    private fun pickWorkingDirectory(): String? {
        // 优先落在用户可见的存储目录；不可读（未授权所有文件访问）时退回应用目录
        val sdcard = File("/sdcard")
        return if (sdcard.isDirectory && sdcard.canRead()) sdcard.path else filesDir.path
    }

    /** shell 的基础环境：Android 上没有系统默认环境变量，必须自带。 */
    private fun baseEnvironment(): Map<String, String> = mapOf(
        "PATH" to "/product/bin:/apex/com.android.runtime/bin:/apex/com.android.art/bin:/system/bin:/system/xbin:/odm/bin:/vendor/bin:/vendor/xbin",
        "HOME" to filesDir.path,
        "TMPDIR" to cacheDir.path,
        "ANDROID_DATA" to "/data",
        "ANDROID_ROOT" to "/system",
    )

    private fun startForegroundCompat() {
        val notification = Notifications.service(this, foregroundStatusText())
        if (Build.VERSION.SDK_INT >= 29) {
            startForeground(
                Notifications.ID_SERVICE,
                notification,
                ServiceInfo.FOREGROUND_SERVICE_TYPE_CONNECTED_DEVICE,
            )
        } else {
            startForeground(Notifications.ID_SERVICE, notification)
        }
    }

    private fun foregroundStatusText(): String {
        val server = server
        val port = server?.port ?: -1
        return if (port > 0) {
            "手机端已就绪（端口 $port）· 电脑可连接"
        } else {
            "手机端启动中…"
        }
    }

    private fun updateForegroundNotification() {
        val manager = getSystemService(NOTIFICATION_SERVICE) as android.app.NotificationManager
        manager.notify(Notifications.ID_SERVICE, Notifications.service(this, foregroundStatusText()))
    }

    /** 配对码展示：高优先级通知 + 界面状态。 */
    private inner class PairingNotifier : PairingManager.Notifier {
        override fun pairingStarted(code: String, deviceName: String, expiresAt: Long) {
            val manager = getSystemService(NOTIFICATION_SERVICE) as android.app.NotificationManager
            manager.notify(Notifications.ID_PAIRING, Notifications.pairing(this@LanMateService, code, deviceName))
            ServiceState.log("电脑「$deviceName」请求配对")
        }

        override fun pairingEnded() {
            Notifications.cancel(this@LanMateService, Notifications.ID_PAIRING)
            ServiceState.pairing.value = null
        }
    }

    override fun onDestroy() {
        nsd?.stop()
        multicastLock?.takeIf { it.isHeld }?.release()
        runCatching { server?.stop() }
        server = null
        ServiceState.reset()
        super.onDestroy()
    }

    companion object {
        private const val TAG = "LM.Service"
        const val ACTION_START = "dev.lanmate.app.START"
        const val ACTION_STOP = "dev.lanmate.app.STOP"
        const val ACTION_CANCEL_PAIRING = "dev.lanmate.app.CANCEL_PAIRING"
        const val ACTION_FTP_START = "dev.lanmate.app.FTP_START"
        const val ACTION_FTP_STOP = "dev.lanmate.app.FTP_STOP"

        fun startIntent(context: android.content.Context): Intent =
            Intent(context, LanMateService::class.java).setAction(ACTION_START)

        fun stopIntent(context: android.content.Context): Intent =
            Intent(context, LanMateService::class.java).setAction(ACTION_STOP)
    }
}
