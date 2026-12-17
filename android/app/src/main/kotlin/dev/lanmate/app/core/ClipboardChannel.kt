package dev.lanmate.app.core

import org.apache.sshd.client.future.OpenFuture
import org.apache.sshd.common.Closeable
import org.apache.sshd.common.SshConstants
import org.apache.sshd.common.channel.Channel
import org.apache.sshd.common.channel.ChannelFactory
import org.apache.sshd.common.channel.ChannelOutputStream
import org.apache.sshd.common.session.Session
import org.apache.sshd.common.util.buffer.Buffer
import org.apache.sshd.common.util.io.IoUtils
import org.apache.sshd.server.channel.AbstractServerChannel
import org.apache.sshd.server.session.ServerSession
import java.io.IOException

/** 创建 lanmate-clipboard 通道；只允许已认证的连接打开。 */
class ClipboardChannelFactory(private val hub: ClipboardHub) : ChannelFactory {
    override fun getName() = CHANNEL_TYPE

    override fun createChannel(session: Session): Channel {
        val device = (session as? ServerSession)?.getAttribute(PairingAuthenticator.AUTHED_DEVICE)
            ?: throw IOException("剪贴板通道只能在认证之后打开")
        return ClipboardChannel(hub, device)
    }

    companion object {
        /** 与电脑端 internal/client/conn.go 的 ClipboardChannelType 一致。 */
        const val CHANNEL_TYPE = "lanmate-clipboard"
    }
}

/**
 * 服务端的 lanmate-clipboard 通道：把收到的每行 JSON 交给 [ClipboardHub]，并把手机侧的消息写回电脑。
 */
class ClipboardChannel(
    private val hub: ClipboardHub,
    /** 打开这条通道的电脑（配对信息）。 */
    val device: TrustStore.PairedDevice,
) : AbstractServerChannel(null), ClipboardPeer {

    @Volatile
    private var output: ChannelOutputStream? = null
    private var hubNotified = false

    // MINA 在连接的 I/O 线程上串行投递数据，所以分行器不需要加锁
    private val splitter = ClipboardLineSplitter(
        onMessage = { message ->
            if (message.type == ClipboardMessage.TYPE_HELLO && !message.device.isNullOrEmpty()) {
                deviceName = message.device
            }
            hub.onMessage(this, message)
        },
        onOversized = {
            log.warn("lanmate-clipboard: 电脑发来的单条消息超过 {} 字节，关闭通道", ClipboardMessage.MAX_BYTES)
            close(true)
        },
    )

    /** 电脑在 hello 里报的名字。 */
    @Volatile
    override var deviceName: String? = null

    override fun open(recipient: Long, rwSize: Long, packetSize: Long, buffer: Buffer): OpenFuture {
        // super.open() 返回之前 MINA 已经把 open confirmation 发了，之后写的数据不会抢在它前面
        val future = super.open(recipient, rwSize, packetSize, buffer)
        output = ChannelOutputStream(this, remoteWindow, log, SshConstants.SSH_MSG_CHANNEL_DATA, false)
        hub.onChannelOpened(this)
        return future
    }

    override fun doWriteData(data: ByteArray, off: Int, len: Long) {
        splitter.feed(data, off, len.toInt())
        localWindow.consume(len)
    }

    override fun doWriteExtendedData(data: ByteArray, off: Int, len: Long) {
        // 电脑不该往扩展通道（stderr）写数据；收下并丢弃即可
        localWindow.consume(len)
    }

    override fun getInnerCloseable(): Closeable = builder()
        .close(super.getInnerCloseable())
        .run(this, Runnable { notifyClosed() })
        .build()

    private fun notifyClosed() {
        if (hubNotified) {
            return
        }
        hubNotified = true
        hub.onChannelClosed(this)
        IoUtils.closeQuietly(output)
    }

    /** 发送一条消息；通道已关闭时返回 false。回执（ack）也由 hub 用这个方法发。 */
    override fun send(message: ClipboardMessage): Boolean {
        val stream = output ?: return false
        if (isClosing || isClosed) {
            return false
        }
        val bytes = (message.encode() + "\n").toByteArray(Charsets.UTF_8)
        return try {
            synchronized(stream) {
                stream.write(bytes)
                stream.flush()
            }
            true
        } catch (e: IOException) {
            false
        }
    }
}
