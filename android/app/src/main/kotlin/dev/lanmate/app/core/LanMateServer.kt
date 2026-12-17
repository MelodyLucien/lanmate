package dev.lanmate.app.core

import org.apache.sshd.common.AttributeRepository
import org.apache.sshd.common.config.keys.PublicKeyEntry
import org.apache.sshd.common.keyprovider.KeyPairProvider
import org.apache.sshd.common.session.Session
import org.apache.sshd.common.session.SessionListener
import org.apache.sshd.server.SshServer
import org.apache.sshd.server.Signal
import org.apache.sshd.server.SignalListener
import org.apache.sshd.server.auth.keyboard.InteractiveChallenge
import org.apache.sshd.server.auth.keyboard.KeyboardInteractiveAuthenticator
import org.apache.sshd.server.auth.keyboard.UserAuthKeyboardInteractiveFactory
import org.apache.sshd.server.auth.pubkey.PublickeyAuthenticator
import org.apache.sshd.server.auth.pubkey.UserAuthPublicKeyFactory
import org.apache.sshd.server.channel.ChannelSession
import org.apache.sshd.server.channel.ChannelSessionFactory
import org.apache.sshd.server.command.Command
import org.apache.sshd.server.command.CommandFactory
import org.apache.sshd.server.global.NoMoreSessionsHandler
import org.apache.sshd.server.global.OpenSshHostKeysHandler
import org.apache.sshd.server.session.ServerSession
import org.apache.sshd.server.shell.ShellFactory
import java.io.IOException
import java.security.KeyPair
import java.security.PublicKey

/**
 * SSH 认证：已配对的电脑用公钥直接登录；陌生的电脑走 keyboard-interactive 配对码流程。
 *
 * SSH 用户名被用作电脑的自报名称（显示在手机的配对通知和已配对列表里）。
 */
class PairingAuthenticator(
    private val store: TrustStore,
    private val pairing: PairingManager,
    private val deviceName: () -> String,
) : PublickeyAuthenticator, KeyboardInteractiveAuthenticator {

    /** 公钥认证：信任列表里有这把公钥就放行；否则记下它，交给随后的配对码流程。 */
    override fun authenticate(username: String, key: PublicKey, session: ServerSession): Boolean {
        val line = runCatching { PublicKeyEntry.toString(key) }.getOrNull() ?: return false
        val device = store.find(line)
        if (device != null) {
            session.setAttribute(AUTHED_DEVICE, device)
            return true
        }
        session.setAttribute(PENDING_KEY, line)
        session.setAttribute(PENDING_NAME, TrustStore.sanitizeName(username))
        return false
    }

    /** 电脑开始配对：生成配对码并在手机上展示。 */
    override fun generateChallenge(session: ServerSession, username: String, lang: String?, subMethods: String?): InteractiveChallenge? {
        val name = session.getAttribute(PENDING_NAME) ?: TrustStore.sanitizeName(username)
        return when (val challenge = pairing.beginChallenge(session, name)) {
            is PairingManager.Challenge.Issued -> InteractiveChallenge().apply {
                interactionName = "LanMate 配对"
                // 电脑端从「」里解析出手机名；改这里要同步改电脑端的解析
                interactionInstruction = "输入手机「${deviceName()}」上显示的 6 位配对码"
                addPrompt("配对码: ", false)
            }
            else -> null
        }
    }

    /** 校验配对码。正确时把这台电脑请求配对时用的公钥登记进信任列表。 */
    override fun authenticate(session: ServerSession, username: String, responses: List<String>): Boolean {
        val pendingKey = session.getAttribute(PENDING_KEY)
        val name = session.getAttribute(PENDING_NAME) ?: TrustStore.sanitizeName(username)
        val verdict = pairing.verify(session, responses.firstOrNull() ?: "") {
            val device = if (pendingKey != null) {
                store.add(name, pendingKey)
            } else {
                // 没有提供公钥的客户端（例如不带密钥的标准 ssh）：只信任这一次连接
                store.temporary(name)
            }
            session.setAttribute(AUTHED_DEVICE, device)
        }
        return verdict is PairingManager.Verdict.Accepted
    }

    /** 连接断开：若它正占着配对流程则释放。 */
    fun sessionClosed(session: Session) {
        pairing.abandon(session)
    }

    companion object {
        /** 已认证的设备（[TrustStore.PairedDevice]）。 */
        val AUTHED_DEVICE = AttributeRepository.AttributeKey<TrustStore.PairedDevice>()
        private val PENDING_KEY = AttributeRepository.AttributeKey<String>()
        private val PENDING_NAME = AttributeRepository.AttributeKey<String>()

        /** 电脑端识别手机名用的标记。 */
        const val NAME_OPEN = "「"
        const val NAME_CLOSE = "」"
    }
}

/**
 * 把各部分装配成一个 SSH 服务端。
 *
 * 只开电脑 → 手机方向需要的能力：公钥/配对码认证、shell 与 exec、sftp 子系统、
 * lanmate-clipboard 通道。端口转发一律不提供。
 */
class LanMateServer(
    /** 主机密钥（见 [HostKeys]）。 */
    private val hostKey: KeyPair,
    private val authenticator: PairingAuthenticator,
    /** 创建 shell / exec 命令；第二个参数为 null 表示交互式 shell。 */
    private val commandFactory: (ChannelSessionLike, String?) -> Command,
    private val clipboardHub: ClipboardHub,
    /** sftp 里 "~" 指向的目录。 */
    private val sftpHome: java.nio.file.Path,
    private val requestedPort: Int = DEFAULT_PORT,
) {
    private var server: SshServer? = null

    /** 实际监听的端口（构造时传 0 可由系统分配）。 */
    val port: Int get() = server?.port ?: -1

    @Throws(IOException::class)
    fun start() {
        check(server == null) { "服务已经在运行" }
        val sshd = SshServer.setUpDefaultServer()
        // 监听所有网卡：手机同时有 Wi-Fi、热点、USB 网络共享时都能连上
        sshd.port = requestedPort
        sshd.keyPairProvider = KeyPairProvider.wrap(hostKey)
        // 默认的 NIO2（AsynchronousChannelGroup）在 Android 上会随机秒级断连，
        // 换成 MINA 的 selector 实现（Android SSH 服务端长期验证过的方案）
        sshd.ioServiceFactoryFactory = org.apache.sshd.mina.MinaServiceFactoryFactory()

        sshd.passwordAuthenticator = null
        sshd.publickeyAuthenticator = authenticator
        sshd.keyboardInteractiveAuthenticator = authenticator
        sshd.userAuthFactories = listOf(UserAuthPublicKeyFactory.INSTANCE, UserAuthKeyboardInteractiveFactory.INSTANCE)

        sshd.shellFactory = ShellFactory { commandFactory(ChannelSessionLike.from(it), null) }
        sshd.commandFactory = CommandFactory { channel, command -> commandFactory(ChannelSessionLike.from(channel), command) }
        sshd.subsystemFactories = listOf(
            org.apache.sshd.sftp.server.SftpSubsystemFactory.Builder()
                .withFileSystemAccessor(HomeSftpAccessor(sftpHome))
                .build(),
        )
        sshd.channelFactories = listOf(
            ChannelSessionFactory.INSTANCE,
            ClipboardChannelFactory(clipboardHub),
        )
        // 不提供端口转发；只保留连接保活与 no-more-sessions、hostkeys-00@openssh.com 两个全局请求
        sshd.globalRequestHandlers = listOf(NoMoreSessionsHandler.INSTANCE, OpenSshHostKeysHandler.INSTANCE)
        // 认证超时用 MINA 默认的 2 分钟：配对码 60 秒有效，用户要留出看到通知并输入的时间
        sshd.addSessionListener(object : SessionListener {
            override fun sessionClosed(session: Session) {
                authenticator.sessionClosed(session)
            }
        })
        sshd.start()
        server = sshd
    }

    @Throws(IOException::class)
    fun stop() {
        val sshd = server ?: return
        server = null
        sshd.stop(true)
    }

    /** sftp 里 "~" 与 "~/" 指向 HOME 目录，其余路径按原样解析（手机的真实文件系统）。 */
    class HomeSftpAccessor(private val home: java.nio.file.Path) :
        org.apache.sshd.sftp.server.SftpFileSystemAccessor by org.apache.sshd.sftp.server.SftpFileSystemAccessor.DEFAULT {

        override fun resolveLocalFilePath(
            subsystem: org.apache.sshd.sftp.server.SftpSubsystemProxy,
            rootDir: java.nio.file.Path,
            remotePath: String,
        ): java.nio.file.Path {
            val path = when {
                remotePath == "~" -> home.toString()
                remotePath.startsWith("~/") -> home.toString() + remotePath.substring(1)
                else -> remotePath
            }
            return org.apache.sshd.sftp.server.SftpFileSystemAccessor.DEFAULT.resolveLocalFilePath(subsystem, rootDir, path)
        }
    }

    companion object {
        const val DEFAULT_PORT = 4422
    }
}

/**
 * [ChannelSession] 的最小包装，让 shell 命令的实现不直接依赖 MINA 的具体类，
 * 桌面 JVM 单测里更容易构造。
 */
class ChannelSessionLike internal constructor(
    /** 客户端通过 env / pty-req 传来的环境变量。 */
    val env: Map<String, String>,
    val hasPty: Boolean,
    /** 注册终端尺寸变化回调 (cols, rows)。 */
    val onResize: ((Int, Int) -> Unit) -> Unit,
) {
    companion object {
        fun from(channel: ChannelSession): ChannelSessionLike {
            val environment = channel.environment
            return ChannelSessionLike(
                env = environment.env,
                hasPty = environment.env.containsKey(org.apache.sshd.server.Environment.ENV_TERM),
                onResize = { callback ->
                    // MINA 收到 window-change 后更新 env 并发出 WINCH 信号
                    environment.addSignalListener(SignalListener { _, signal ->
                        if (signal == Signal.WINCH) {
                            val e = environment.env
                            callback(
                                e[org.apache.sshd.server.Environment.ENV_COLUMNS]?.toIntOrNull() ?: 0,
                                e[org.apache.sshd.server.Environment.ENV_LINES]?.toIntOrNull() ?: 0,
                            )
                        }
                    }, Signal.WINCH)
                },
            )
        }
    }
}
