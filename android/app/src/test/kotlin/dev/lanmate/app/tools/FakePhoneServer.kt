package dev.lanmate.app.tools

import dev.lanmate.app.core.ClipboardHub
import dev.lanmate.app.core.ClipboardMessage
import dev.lanmate.app.core.ClipboardPeer
import dev.lanmate.app.core.FdStreamOpener
import dev.lanmate.app.core.FdStreams
import dev.lanmate.app.core.HostKeys
import dev.lanmate.app.core.LanMateServer
import dev.lanmate.app.core.PairingAuthenticator
import dev.lanmate.app.core.PairingManager
import dev.lanmate.app.core.ProcessShellSpawner
import dev.lanmate.app.core.ShellCommand
import dev.lanmate.app.core.TrustStore
import java.io.File
import java.io.FileInputStream
import java.io.FileOutputStream
import java.io.InputStream
import java.io.OutputStream
import java.util.concurrent.atomic.AtomicReference

/**
 * 在桌面 JVM 上跑一个「伪手机」：完整的 LanMateServer（认证/配对/shell/sftp/剪贴板通道），
 * 不需要 Android 设备或模拟器，用于与 Go 桌面端做端到端联调。
 *
 * 启动：./gradlew :app:runFakePhone --args="14422"   （数据目录默认 build/fake-phone）
 * 输出约定：PAIRING-CODE:xxxxxx（配对码）、CLIP: ...（剪贴板事件）、SERVER-STARTED（就绪）。
 */
fun main(args: Array<String>) {
    val port = args.firstOrNull()?.toIntOrNull() ?: 14422
    val dir = File(System.getProperty("fake.phone.dir") ?: "build/fake-phone").apply { mkdirs() }

    FdStreams.opener = ReflectionPtyStreams

    val hostKey = HostKeys(File(dir, "host.key")).loadOrCreate()
    val store = TrustStore(File(dir, "devices.json"))
    store.listener = { println("STORE: ${store.list().joinToString("、") { it.name }}") }

    val pairing = PairingManager(notifier = object : PairingManager.Notifier {
        override fun pairingStarted(code: String, deviceName: String, expiresAt: Long) {
            println("PAIRING-CODE:$code（来自「$deviceName」，60 秒内有效）")
        }

        override fun pairingEnded() {
            println("PAIRING-ENDED")
        }
    })

    val authenticator = PairingAuthenticator(store, pairing) { "Kotlin-Test-Phone" }

    val latestPeer = AtomicReference<ClipboardPeer?>(null)
    val hub = object : ClipboardHub {
        override fun onChannelOpened(peer: ClipboardPeer) {
            latestPeer.set(peer)
            peer.send(ClipboardMessage.hello("FakePhone"))
            println("CLIP: 通道已打开")
        }

        override fun onChannelClosed(peer: ClipboardPeer) {
            if (latestPeer.compareAndSet(peer, null)) {
                println("CLIP: 通道已关闭")
            }
        }

        override fun onMessage(peer: ClipboardPeer, message: ClipboardMessage) {
            when (message.type) {
                ClipboardMessage.TYPE_HELLO -> println("CLIP: hello from ${message.device}")
                ClipboardMessage.TYPE_CLIPBOARD -> {
                    println("CLIP: 电脑发来 [${message.data?.take(50)}]")
                    peer.send(ClipboardMessage.ack(ClipboardMessage.STATUS_OK))
                }
                ClipboardMessage.TYPE_ACK -> println("CLIP: ack ${message.status}")
            }
        }
    }

    val spawner = ProcessShellSpawner("/bin/sh")
    val server = LanMateServer(
        hostKey = hostKey.keyPair,
        authenticator = authenticator,
        commandFactory = { session, command ->
            ShellCommand(session, spawner, command, {
                mapOf("PATH" to "/usr/bin:/bin:/usr/sbin:/sbin", "HOME" to dir.path)
            }, dir.path)
        },
        clipboardHub = hub,
        sftpHome = dir.toPath(),
        requestedPort = port,
    )
    server.start()
    println("SERVER-STARTED port=${server.port}")
    println("SERVER-ID ${hostKey.id}")
    println("SERVER-FINGERPRINT ${hostKey.fingerprint}")
    println("（Ctrl+C 停止；已配对数据在 $dir）")

    // 每 30 秒把一条“手机剪贴板”推给电脑（模拟无障碍服务推送）
    var n = 0
    while (true) {
        Thread.sleep(30_000)
        val peer = latestPeer.get() ?: continue
        n++
        val text = "手机侧自动推送 #${System.currentTimeMillis()}"
        peer.send(ClipboardMessage.clipboard(text))
        println("CLIP: 已发送手机剪贴板 [$text]")
    }
}

/** 桌面 JVM 用反射把 fd 塞进 FileDescriptor（与 LanMateServerTest 里的实现一致）。 */
private object ReflectionPtyStreams : FdStreamOpener {
    override fun open(fd: Int): Pair<InputStream, OutputStream> {
        val descriptor = java.io.FileDescriptor()
        var done = false
        for (name in listOf("fd", "descriptor", "handle")) {
            try {
                val field = java.io.FileDescriptor::class.java.getDeclaredField(name)
                field.isAccessible = true
                field.setInt(descriptor, fd)
                done = true
                break
            } catch (ignored: Exception) {
            }
        }
        check(done) { "找不到 FileDescriptor 的 fd 字段" }
        return FileInputStream(descriptor) to FileOutputStream(descriptor)
    }
}
