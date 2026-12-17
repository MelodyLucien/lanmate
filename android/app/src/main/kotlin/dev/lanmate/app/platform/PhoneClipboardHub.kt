package dev.lanmate.app.platform

import android.content.ClipData
import android.content.ClipboardManager
import android.content.Context
import android.util.Log
import dev.lanmate.app.core.ClipboardHub
import dev.lanmate.app.core.ClipboardMessage
import dev.lanmate.app.core.ClipboardPeer

/**
 * 手机侧的剪贴板桥：
 *
 *  - 电脑 → 手机：先尝试直接写入手机剪贴板，随后读回校验（无障碍开启时才读得到）；
 *    写不进或无法确认时改发高优先级通知，用户点击后由前台 Activity 写入。
 *  - 手机 → 电脑：无障碍服务或 App 内按钮调用 [sendClipboard]。
 *  - 回声抑制：本机刚从电脑写入、或刚发往电脑的内容，不再重复发送。
 */
class PhoneClipboardHub(
    private val context: Context,
    private val deviceName: () -> String,
    private val onEvent: (String) -> Unit = {},
) : ClipboardHub {

    private val lock = Any()
    private val peers = ArrayList<ClipboardPeer>()

    /** 通知点击后待写入的内容。 */
    @Volatile
    var pendingFromPc: String? = null
        private set

    @Volatile
    private var lastPushedFromPc: String? = null

    @Volatile
    private var lastSentToPc: String? = null

    val hasPeer: Boolean get() = synchronized(lock) { peers.isNotEmpty() }

    override fun onChannelOpened(peer: ClipboardPeer) {
        synchronized(lock) { peers += peer }
        peer.send(ClipboardMessage.hello(deviceName()))
        onEvent("剪贴板通道已连接（${peer.deviceName ?: peer.hashCode()}）")
    }

    override fun onChannelClosed(peer: ClipboardPeer) {
        synchronized(lock) { peers.remove(peer) }
        onEvent("剪贴板通道已断开（${peer.deviceName ?: peer.hashCode()}）")
    }

    override fun onMessage(peer: ClipboardPeer, message: ClipboardMessage) {
        when (message.type) {
            ClipboardMessage.TYPE_HELLO -> onEvent("电脑「${message.device ?: peer.deviceName ?: "?"}」已连接剪贴板")
            ClipboardMessage.TYPE_CLIPBOARD -> handleClipboard(peer, message)
            ClipboardMessage.TYPE_ACK -> {
                when (message.status) {
                    ClipboardMessage.STATUS_OK -> onEvent("电脑已写入手机发来的剪贴板")
                    ClipboardMessage.STATUS_AUTO -> onEvent("电脑已自动写入剪贴板")
                    ClipboardMessage.STATUS_ERROR -> onEvent("电脑未能应用这条剪贴板内容")
                }
            }
        }
    }

    private fun handleClipboard(peer: ClipboardPeer, message: ClipboardMessage) {
        if (!message.isText) {
            onEvent("电脑发来了暂不支持的内容类型 ${message.mime ?: "?"}")
            peer.send(ClipboardMessage.ack(ClipboardMessage.STATUS_ERROR))
            return
        }
        val text = message.data ?: ""
        lastPushedFromPc = text
        pendingFromPc = text
        if (tryDirectWrite(text)) {
            peer.send(ClipboardMessage.ack(ClipboardMessage.STATUS_AUTO))
            onEvent("已自动写入手机剪贴板：${preview(text)}")
        } else {
            val manager = context.getSystemService(Context.NOTIFICATION_SERVICE) as android.app.NotificationManager
            manager.notify(Notifications.ID_CLIPBOARD, Notifications.clipboard(context, preview(text)))
            peer.send(ClipboardMessage.ack(ClipboardMessage.STATUS_NOTIFY))
            onEvent("已发通知：点击通知写入手机剪贴板（${preview(text)}）")
        }
    }

    /** 尝试直接写入；写完读回校验，读不回或对不上都视为失败。 */
    private fun tryDirectWrite(text: String): Boolean {
        val manager = context.getSystemService(Context.CLIPBOARD_SERVICE) as ClipboardManager
        return try {
            manager.setPrimaryClip(ClipData.newPlainText("lanmate", text))
            // Android 10+ 只有获得焦点或带无障碍权限的应用读得到；读不到就无法确认，走通知兜底
            val clip = runCatching { manager.primaryClip }.getOrNull() ?: return false
            val readBack = clip.takeIf { it.itemCount > 0 }
                ?.getItemAt(0)?.coerceToText(context)?.toString()
            readBack == text
        } catch (e: Exception) {
            Log.d("LM.Clip", "直接写入剪贴板失败: $e")
            false
        }
    }

    /** 用户点击通知 / 界面按钮后，由前台 Activity 调用（此时有焦点，写入一定生效）。 */
    fun writeFromForeground(text: String): Boolean {
        val manager = context.getSystemService(Context.CLIPBOARD_SERVICE) as ClipboardManager
        return try {
            manager.setPrimaryClip(ClipData.newPlainText("lanmate", text))
            lastPushedFromPc = text
            pendingFromPc = null
            Notifications.cancel(context, Notifications.ID_CLIPBOARD)
            // 给电脑补一个最终回执
            synchronized(lock) { peers.toList() }.forEach { it.send(ClipboardMessage.ack(ClipboardMessage.STATUS_AUTO)) }
            true
        } catch (e: Exception) {
            false
        }
    }

    /** 用户划掉通知、放弃写入时调用。 */
    fun discardPending() {
        pendingFromPc = null
    }

    /** 手机剪贴板变化（无障碍服务或手动按钮）→ 推送给电脑。 */
    fun sendClipboard(text: String): Boolean {
        val peer = synchronized(lock) { peers.lastOrNull() } ?: return false
        lastSentToPc = text
        return peer.send(ClipboardMessage.clipboard(text))
    }

    /** 本机剪贴板变化是否该忽略（是我们刚写入/刚发送的内容）。 */
    fun shouldSuppressEcho(text: String): Boolean = text == lastPushedFromPc || text == lastSentToPc

    private fun preview(text: String): String {
        val oneLine = text.replace('\n', ' ').replace('\r', ' ').trim()
        return if (oneLine.length > 60) oneLine.take(60) + "…" else oneLine.ifEmpty { "(空)" }
    }
}
