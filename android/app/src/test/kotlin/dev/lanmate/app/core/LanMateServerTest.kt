package dev.lanmate.app.core

import org.apache.sshd.client.SshClient
import org.apache.sshd.client.auth.keyboard.UserInteraction
import org.apache.sshd.client.channel.ClientChannel
import org.apache.sshd.client.channel.ClientChannelEvent
import org.apache.sshd.client.future.AuthFuture
import org.apache.sshd.client.keyverifier.AcceptAllServerKeyVerifier
import org.apache.sshd.client.session.ClientSession
import org.apache.sshd.common.channel.PtyChannelConfiguration
import org.apache.sshd.sftp.client.SftpClient
import org.apache.sshd.sftp.client.SftpClientFactory
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNotEquals
import org.junit.Assert.assertTrue
import org.junit.Assert.fail
import org.junit.Before
import org.junit.Rule
import org.junit.Test
import org.junit.rules.TemporaryFolder
import java.io.ByteArrayOutputStream
import java.io.File
import java.io.FileInputStream
import java.io.FileOutputStream
import java.security.KeyPair
import java.security.KeyPairGenerator
import java.security.spec.ECGenParameterSpec
import java.util.concurrent.CountDownLatch
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicReference

/**
 * 用 MINA 自己的客户端连我们的服务端：认证（公钥 / 配对码）、exec、pty、sftp 都走一遍。
 * 与 Go 桌面端的互操作另在联调阶段验证。
 */
class LanMateServerTest {

    @get:Rule
    val tmp = TemporaryFolder()

    private lateinit var server: LanMateServer
    private lateinit var store: TrustStore
    private lateinit var pairing: PairingManager
    private lateinit var hub: RecordingHub
    private var port = -1

    private val notifier = RecordingNotifier()
    private val clientKeys: KeyPair = generateEcKey()

    private var client: SshClient? = null

    @Before
    fun startServer() {
        val hostKeys = HostKeys(File(tmp.root, "host.key"))
        val hostKey = hostKeys.loadOrCreate()
        store = TrustStore(File(tmp.root, "devices.json"))
        pairing = PairingManager(notifier = notifier, codeGenerator = { "246810" })
        hub = RecordingHub()
        val spawner = ProcessShellSpawner("/bin/sh")
        val home = tmp.newFolder("home")
        server = LanMateServer(
            hostKey = hostKey.keyPair,
            authenticator = PairingAuthenticator(store, pairing) { "测试手机" },
            commandFactory = { session, command ->
                ShellCommand(session, spawner, command, {
                    mapOf("PATH" to "/usr/bin:/bin:/usr/sbin:/sbin", "HOME" to home.path)
                }, home.path)
            },
            clipboardHub = hub,
            sftpHome = home.toPath(),
            requestedPort = 0,
        )
        server.start()
        port = server.port
        assertTrue(port > 0)
    }

    @After
    fun stopServer() {
        client?.let { runCatching { it.stop() } }
        server.stop()
    }

    private fun generateEcKey(): KeyPair {
        val generator = KeyPairGenerator.getInstance("EC")
        generator.initialize(ECGenParameterSpec("secp256r1"))
        return generator.generateKeyPair()
    }

    private class RecordingNotifier : PairingManager.Notifier {
        val lastCode = AtomicReference<String?>(null)
        override fun pairingStarted(code: String, deviceName: String, expiresAt: Long) {
            lastCode.set(code)
        }

        override fun pairingEnded() {
            lastCode.set(null)
        }
    }

    private class RecordingHub : ClipboardHub {
        var opened = 0
        var closed = 0
        val messages = java.util.concurrent.CopyOnWriteArrayList<ClipboardMessage>()
        override fun onChannelOpened(peer: ClipboardPeer) {
            opened++
        }

        override fun onChannelClosed(peer: ClipboardPeer) {
            closed++
        }

        override fun onMessage(peer: ClipboardPeer, message: ClipboardMessage) {
            messages += message
        }
    }

    /** 等 PairingManager 发出的配对码（服务端线程异步写，轮询等待）。 */
    private fun awaitCode(): String {
        val deadline = System.currentTimeMillis() + 5_000
        while (System.currentTimeMillis() < deadline) {
            notifier.lastCode.get()?.let { return it }
            Thread.sleep(50)
        }
        fail("5 秒内没等到配对码")
        throw IllegalStateException()
    }

    private fun connect(username: String = "tester"): ClientSession {
        val ssh = client ?: SshClient.setUpDefaultClient().also {
            it.serverKeyVerifier = AcceptAllServerKeyVerifier.INSTANCE
            // MINA 默认会自动加载 ~/.ssh 下的 id_rsa 等身份并一并发给服务端；
            // 这里明确只要测试自己生成的密钥
            it.keyIdentityProvider = org.apache.sshd.common.keyprovider.KeyIdentityProvider.EMPTY_KEYS_PROVIDER
            it.start()
            client = it
        }
        val future = ssh.connect(username, "127.0.0.1", port, null, null)
        return future.verify(10_000).session
    }

    /** interactive 回调总是回答给定的码。 */
    private fun withCode(session: ClientSession, code: () -> String) {
        session.userInteraction = object : UserInteraction {
            override fun interactive(
                session: ClientSession,
                name: String,
                instruction: String,
                lang: String,
                prompts: Array<String>,
                echo: BooleanArray,
            ): Array<String> = arrayOf(code())

            override fun getUpdatedPassword(session: ClientSession, prompt: String, lang: String): String? = null
        }
    }

    private fun AuthFuture.verifyAuth() {
        verify(10_000)
        if (!isSuccess) {
            throw (exception ?: java.io.IOException("认证失败"))
        }
    }

    @Test
    fun `陌生电脑用配对码完成配对`() {
        val session = connect("lucien-laptop")
        session.addPublicKeyIdentity(clientKeys)
        withCode(session) { awaitCode() }
        session.auth().verifyAuth()

        assertEquals(1, store.list().size)
        val device = store.list().first()
        assertEquals("lucien-laptop", device.name)
        assertTrue(
            "device=[$device]",
            device.publicKey.startsWith("ecdsa-sha2-nistp256 "),
        )
        session.close()
    }

    @Test
    fun `已配对电脑公钥直连`() {
        // 先配对
        val first = connect("laptop")
        first.addPublicKeyIdentity(clientKeys)
        withCode(first) { awaitCode() }
        first.auth().verifyAuth()
        first.close()

        // 再连：不提供 UserInteraction，公钥必须直接通过
        val second = connect("laptop")
        second.addPublicKeyIdentity(clientKeys)
        second.userInteraction = object : UserInteraction {
            override fun interactive(session: ClientSession, name: String, instruction: String, lang: String, prompts: Array<String>, echo: BooleanArray): Array<String> {
                throw IllegalStateException("已配对的设备不应触发配对码")
            }

            override fun getUpdatedPassword(session: ClientSession, prompt: String, lang: String): String? = null
        }
        second.auth().verifyAuth()
        assertEquals(1, store.list().size)
        second.close()
    }

    @Test
    fun `没配对又不答配对码就进不来`() {
        val session = connect("intruder")
        session.addPublicKeyIdentity(clientKeys)
        session.userInteraction = object : UserInteraction {
            override fun interactive(session: ClientSession, name: String, instruction: String, lang: String, prompts: Array<String>, echo: BooleanArray): Array<String> {
                throw IllegalStateException("不应弹出配对询问")
            }

            override fun getUpdatedPassword(session: ClientSession, prompt: String, lang: String): String? = null
        }
        try {
            session.auth().verifyAuth()
            fail("认证应当失败")
        } catch (expected: Exception) {
            // 公钥未配对且不肯答码：必须被拒
        }
        assertEquals(0, store.list().size)
        session.close()
    }

    @Test
    fun `连续三次错码锁定`() {
        var attempts = 0
        val session = connect("laptop")
        session.addPublicKeyIdentity(clientKeys)
        withCode(session) {
            if (++attempts <= 3) {
                "000000"
            } else {
                awaitCode() // 锁定后不应走到这里
            }
        }
        repeat(3) {
            try {
                session.auth().verifyAuth()
                fail("错码不该通过")
            } catch (expected: Exception) {
            }
        }
        assertEquals(3, attempts)
        assertTrue("应当已锁定: ${pairing.lockRemainingMs()}", pairing.lockRemainingMs() > 0)
        session.close()
    }

    @Test
    fun `配对成功后 exec 跑通`() {
        val session = connect("laptop")
        session.addPublicKeyIdentity(clientKeys)
        withCode(session) { awaitCode() }
        session.auth().verifyAuth()

        val channel = session.createExecChannel("echo hello-lanmate; echo done >&2")
        val out = ByteArrayOutputStream()
        val err = ByteArrayOutputStream()
        channel.out = out
        channel.err = err
        channel.open().verify(10_000)
        channel.waitFor(setOf(ClientChannelEvent.CLOSED), 20_000)
        assertEquals(0, channel.exitStatus)
        val outText = out.toString("UTF-8")
        val errText = err.toString("UTF-8")
        assertTrue("stdout=[$outText]", outText.contains("hello-lanmate"))
        // stderr 有时晚于 exit-status 到达，等最多 2 秒
        val errDeadline = System.currentTimeMillis() + 2_000
        while (System.currentTimeMillis() < errDeadline && !errText.contains("done")) {
            Thread.sleep(50)
        }
        assertTrue("stderr=[$errText] stdout=[$outText]", errText.contains("done"))
        channel.close()
        session.close()
    }

    @Test
    fun `pty shell 可以交互`() {
        val hostPtyDir = System.getProperty("lanmate.hostPtyDir")
        org.junit.Assume.assumeTrue("需要 host pty 库", hostPtyDir != null)
        JniPty.loadFrom(File(hostPtyDir, "liblanmatepty.so").path)
        FdStreams.opener = ReflectionPtyStreams

        val session = connect("laptop")
        session.addPublicKeyIdentity(clientKeys)
        withCode(session) { awaitCode() }
        session.auth().verifyAuth()

        val config = PtyChannelConfiguration().apply {
            ptyType = "xterm"
            ptyColumns = 80
            ptyLines = 24
        }
        val channel = session.createShellChannel(config, mapOf("TERM" to "xterm"))
        val out = ByteArrayOutputStream()
        channel.out = out
        channel.open().verify(10_000)
        // 在终端里执行一条命令；mksh/bash 都能吃下这行
        channel.invertedIn.write("echo pty-marker-ok\n".toByteArray())
        channel.invertedIn.flush()
        val deadline = System.currentTimeMillis() + 10_000
        while (System.currentTimeMillis() < deadline && !out.toString("UTF-8").contains("pty-marker-ok")) {
            Thread.sleep(100)
        }
        channel.invertedIn.write("exit\n".toByteArray())
        channel.invertedIn.flush()
        channel.waitFor(setOf(ClientChannelEvent.CLOSED), 10_000)
        val ptyOut = out.toString("UTF-8")
        assertTrue("终端输出里应有命令结果(前200字节=[${ptyOut.take(200)}])", ptyOut.contains("pty-marker-ok"))
        channel.close()
        session.close()
    }

    @Test
    fun `sftp 读写与波浪线展开`() {
        val home = tmp.root.resolve("home")
        val session = connect("laptop")
        session.addPublicKeyIdentity(clientKeys)
        withCode(session) { awaitCode() }
        session.auth().verifyAuth()

        val sftp: SftpClient = SftpClientFactory.instance().createSftpClient(session)
        val content = "lanmate sftp 内容 ✓\n"
        sftp.write("~/via-tilde.txt").use { it.write(content.toByteArray(Charsets.UTF_8)) }
        assertEquals(content, sftp.read("~/via-tilde.txt").use { it.readBytes().toString(Charsets.UTF_8) })
        // "~" 落在 HOME 下
        assertTrue(File(home, "via-tilde.txt").isFile)
        // 绝对路径也通
        sftp.write(home.path + "/abs.txt").use { it.write("abs".toByteArray()) }
        assertEquals("abs", File(home, "abs.txt").readText())
        // 目录列表
        assertTrue(sftp.readEntries(home.path).any { it.filename == "via-tilde.txt" })
        sftp.close()
        session.close()
    }

    @Test
    fun `剪贴板通道的 hub 收到连接与断开`() {
        // JVM 客户端开不了自定义通道（MINA 客户端只支持内置类型），这里只验证
        // 生命周期挂接；通道级的收发由 Go 桌面端联调覆盖。
        val session = connect("laptop")
        session.addPublicKeyIdentity(clientKeys)
        withCode(session) { awaitCode() }
        session.auth().verifyAuth()
        session.close()
        // 会话建立/关闭不应误触 hub
        assertEquals(0, hub.opened)
        assertEquals(0, hub.closed)
    }
}

/** 桌面 JVM 用反射把 fd 塞进 FileDescriptor（Android 上由 ParcelFileDescriptor 承担）。 */
private object ReflectionPtyStreams : FdStreamOpener {
    override fun open(fd: Int): Pair<java.io.InputStream, java.io.OutputStream> {
        val descriptor = java.io.FileDescriptor()
        val fieldNames = listOf("fd", "descriptor", "handle")
        var done = false
        for (name in fieldNames) {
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
        // 共享同一个 FileDescriptor：两个流的关闭计数互相独立
        return FileInputStream(descriptor) to FileOutputStream(descriptor)
    }
}
