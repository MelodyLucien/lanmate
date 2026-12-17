package dev.lanmate.app.core

import org.json.JSONObject

/**
 * lanmate-clipboard 通道里的消息。通道上传输换行分隔的 JSON：
 *
 *     {"v":1,"type":"clipboard","origin":"pc","mime":"text/plain","data":"...","ts":1733300000}
 *
 * type=clipboard 携带剪贴板内容（text/ 开头的 MIME 的 data 是原文，其他 MIME 是 base64）；
 * hello 是通道建立时双方的自我介绍；ack 是回执。字段与电脑端 internal/client/clipboard.go 一致。
 */
data class ClipboardMessage(
    val type: String,
    val origin: String,
    val mime: String? = null,
    val data: String? = null,
    val device: String? = null,
    val status: String? = null,
    val ts: Long = System.currentTimeMillis() / 1000,
    val version: Int = VERSION,
) {
    val isText: Boolean
        get() = type == TYPE_CLIPBOARD && (mime == null || mime.startsWith("text/"))

    fun encode(): String {
        val json = JSONObject()
            .put("v", version)
            .put("type", type)
            .put("origin", origin)
            .put("ts", ts)
        mime?.let { json.put("mime", it) }
        data?.let { json.put("data", it) }
        device?.let { json.put("device", it) }
        status?.let { json.put("status", it) }
        return json.toString()
    }

    companion object {
        const val VERSION = 1
        const val TYPE_HELLO = "hello"
        const val TYPE_CLIPBOARD = "clipboard"
        const val TYPE_ACK = "ack"
        const val ORIGIN_PC = "pc"
        const val ORIGIN_PHONE = "phone"
        const val MIME_TEXT = "text/plain"

        /** 给电脑的回执状态。 */
        const val STATUS_AUTO = "auto" // 已直接写入手机剪贴板
        const val STATUS_NOTIFY = "notify" // 已发通知，等用户点击写入
        const val STATUS_OK = "ok" // 已收到
        const val STATUS_ERROR = "error"

        /** 单条消息上限，防止异常对端撑爆内存。 */
        const val MAX_BYTES = 16 shl 20

        fun decode(line: String): ClipboardMessage? {
            val text = line.trim()
            if (text.isEmpty()) {
                return null
            }
            return try {
                val json = JSONObject(text)
                if (json.optString("type").isEmpty()) {
                    return null
                }
                ClipboardMessage(
                    type = json.getString("type"),
                    origin = json.optString("origin"),
                    mime = json.optString("mime").ifEmpty { null },
                    data = json.optString("data").ifEmpty { null },
                    device = json.optString("device").ifEmpty { null },
                    status = json.optString("status").ifEmpty { null },
                    ts = json.optLong("ts"),
                    version = json.optInt("v", VERSION),
                )
            } catch (e: Exception) {
                null
            }
        }

        fun hello(deviceName: String) =
            ClipboardMessage(type = TYPE_HELLO, origin = ORIGIN_PHONE, device = deviceName)

        fun clipboard(text: String) =
            ClipboardMessage(type = TYPE_CLIPBOARD, origin = ORIGIN_PHONE, mime = MIME_TEXT, data = text)

        fun ack(status: String) =
            ClipboardMessage(type = TYPE_ACK, origin = ORIGIN_PHONE, status = status)
    }
}

/**
 * 把字节流按行切成消息（每行一条 JSON）。不是线程安全的，调用方串行喂数据。
 */
class ClipboardLineSplitter(
    private val onMessage: (ClipboardMessage) -> Unit,
    private val onOversized: () -> Unit,
) {
    // 按字节累积，整行收齐后再解码：多字节 UTF-8 字符可能被拆在两个数据包里
    private val buffer = java.io.ByteArrayOutputStream()

    private fun reset() = buffer.reset()

    fun feed(bytes: ByteArray, offset: Int, length: Int) {
        var start = offset
        val end = offset + length
        for (i in offset until end) {
            if (bytes[i] == '\n'.code.toByte()) {
                buffer.write(bytes, start, i - start)
                emitLine()
                start = i + 1
            }
        }
        if (start < end) {
            buffer.write(bytes, start, end - start)
            if (buffer.size() > ClipboardMessage.MAX_BYTES) {
                reset()
                onOversized()
            }
        }
    }

    private fun emitLine() {
        if (buffer.size() == 0) {
            reset()
            return
        }
        if (buffer.size() > ClipboardMessage.MAX_BYTES) {
            reset()
            onOversized()
            return
        }
        val line = buffer.toString("UTF-8")
        reset()
        val message = ClipboardMessage.decode(line) ?: return
        onMessage(message)
    }
}

/** 一条已打开的剪贴板通道所代表的电脑。 */
interface ClipboardPeer {
    /** 电脑在 hello 里报的名字；还没收到 hello 时为 null。 */
    val deviceName: String?

    /** 发送一条消息；通道已关闭时返回 false。 */
    fun send(message: ClipboardMessage): Boolean
}

/**
 * 剪贴板通道与手机系统剪贴板之间的桥。核心层只管协议，Android 实现负责通知、无障碍服务等。
 *
 * onChannelOpened / onMessage 在 SSH 连接的 I/O 线程上调用，实现里不要做耗时操作：
 * 需要时间的处理交给别的线程，事后再用 [ClipboardPeer.send] 发回执。
 */
interface ClipboardHub {
    fun onChannelOpened(peer: ClipboardPeer)

    fun onChannelClosed(peer: ClipboardPeer)

    /** 收到电脑发来的消息（hello / clipboard / ack）。 */
    fun onMessage(peer: ClipboardPeer, message: ClipboardMessage)
}
