package dev.lanmate.app.service

import android.util.Log
import dev.lanmate.app.core.PairingManager
import dev.lanmate.app.core.TrustStore
import dev.lanmate.app.platform.PhoneClipboardHub
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow

/** Service 与 Compose 界面之间共享的状态。 */
object ServiceState {
    val running = MutableStateFlow(false)
    val port = MutableStateFlow(-1)
    val deviceId = MutableStateFlow("")
    val fingerprint = MutableStateFlow("")
    val pairing = MutableStateFlow<PairingManager.State?>(null)
    val devices = MutableStateFlow<List<TrustStore.PairedDevice>>(emptyList())
    val events = MutableStateFlow<List<String>>(emptyList())

    /** 无障碍服务当前是否连接（决定剪贴板能否双向自动同步）。 */
    @Volatile
    var accessibilityConnected: Boolean = false

    /** 服务启动后由 LanMateService 安装，界面用它撤销设备。 */
    @Volatile
    var trustStore: TrustStore? = null

    /** 配对锁定截止时间（epoch ms），0 表示未锁定。 */
    val lockUntil = MutableStateFlow(0L)

    /** FTP 共享状态（null 表示未开启）。 */
    val ftp = MutableStateFlow<FtpShare?>(null)

    data class FtpShare(
        val address: String,
        val accessCode: String,
        val rootPath: String,
    )

    /** 服务启动后由 LanMateService 安装。 */
    @Volatile
    var hub: PhoneClipboardHub? = null

    /** 最近的事件日志（界面展示 + logcat），上限 80 条。 */
    fun log(message: String) {
        Log.i("LM.App", message)
        val stamped = java.text.SimpleDateFormat("HH:mm:ss", java.util.Locale.US)
            .format(java.util.Date()) + "  " + message
        events.value = (events.value + stamped).takeLast(80)
    }

    fun reset() {
        running.value = false
        port.value = -1
        pairing.value = null
        lockUntil.value = 0L
        ftp.value = null
        hub = null
        trustStore = null
    }
}
