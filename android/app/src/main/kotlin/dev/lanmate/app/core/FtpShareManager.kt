package dev.lanmate.app.core

import org.apache.ftpserver.ftplet.Authentication
import org.apache.ftpserver.ftplet.AuthenticationFailedException
import org.apache.ftpserver.ftplet.FtpException
import org.apache.ftpserver.ftplet.User
import org.apache.ftpserver.ftplet.UserManager
import org.apache.ftpserver.usermanager.UsernamePasswordAuthentication
import org.apache.ftpserver.usermanager.impl.BaseUser
import org.slf4j.LoggerFactory
import java.io.File
import java.security.SecureRandom

/**
 * FTP 文件共享：电脑资源管理器直接访问 ftp://<手机IP>:2122，图形化浏览与互传。
 *
 * 安全模型（局域网便利性优先，但绝不匿名裸奔）：
 *  - 每次开启生成随机 6 位访问码（界面实时显示，电脑端当密码输一次）；
 *  - 用户名固定 "lanmate"，密码不对一律拒绝；
 *  - 文件系统 chroot 到 /sdcard（用户可见存储），应用私有目录不暴露。
 *
 * 注意 FTP 协议本身不加密（数据与口令明文），敏感文件请走 lanmate cp（SSH 加密）。
 */
class FtpShareManager(
    /** chroot 暴露给电脑的根目录（Android 上即 /sdcard）。 */
    private val rootDir: File,
    /** 随机码生成器（与配对码同源）。 */
    private val codeGenerator: () -> String = TrustStore::generateCode,
    private val port: Int = DEFAULT_PORT,
) {
    private val log = LoggerFactory.getLogger(FtpShareManager::class.java)

    private var server: org.apache.ftpserver.FtpServer? = null

    /** 当前访问码；未运行时为 null。每次 start 重新生成。 */
    @Volatile
    var accessCode: String? = null
        private set

    val isRunning: Boolean get() = server != null

    /** 开启共享。返回本次的访问码（界面显示给用户）。 */
    @Throws(FtpException::class)
    fun start(): String {
        check(server == null) { "FTP 共享已在运行" }
        val code = codeGenerator()
        val userManager = SingleUserManager(rootDir, code)
        val dataConnection = org.apache.ftpserver.DataConnectionConfigurationFactory().apply {
            // 被动模式数据端口限定一个小范围，方便排查；Android 无防火墙默认拦截
            setPassivePorts(PASSIVE_PORTS)
        }.createDataConnectionConfiguration()
        val listenerFactory = org.apache.ftpserver.listener.ListenerFactory().apply {
            port = this@FtpShareManager.port
            setDataConnectionConfiguration(dataConnection)
        }
        val serverFactory = org.apache.ftpserver.FtpServerFactory().apply {
            addListener("default", listenerFactory.createListener())
            this.userManager = userManager
            // 非空目录的删除：拦截 RMD 递归删除（Nautilus 对 FTP 不会递归）
            ftplets = mapOf("recursiveDelete" to RecursiveDeleteFtplet())
            // FTPServer 默认 maxLogins=0（禁止一切登录），必须显式放开
            connectionConfig = org.apache.ftpserver.ConnectionConfigFactory().apply {
                maxLogins = 50
                loginFailureDelay = 0 // 密码错立即拒绝，不延迟
            }.createConnectionConfig()
        }
        val started = serverFactory.createServer()
        started.start()
        server = started
        accessCode = code
        log.info("FTP 共享已开启：端口 {}，chroot {}", port, rootDir)
        return code
    }

    /** 关闭共享（立刻断开所有连接）。 */
    fun stop() {
        val s = server ?: return
        server = null
        accessCode = null
        runCatching { s.stop() }
        log.info("FTP 共享已关闭")
    }

    companion object {
        const val DEFAULT_PORT = 2122
        const val USERNAME = "lanmate"
        const val PASSIVE_PORTS = "21230-21239"
    }

    /** 只有一个用户（lanmate + 当次访问码）的 UserManager。 */
    private class SingleUserManager(
        private val rootDir: File,
        private val code: String,
    ) : UserManager {
        private val user = BaseUser().apply {
            name = USERNAME
            homeDirectory = rootDir.absolutePath
            // 写权限（上传/删除）与并发登录数都必须显式授权；
            // 缺 ConcurrentLoginPermission 时 USER 命令会直接 421 断开
            authorities = listOf(
                org.apache.ftpserver.usermanager.impl.WritePermission(),
                org.apache.ftpserver.usermanager.impl.ConcurrentLoginPermission(Int.MAX_VALUE, Int.MAX_VALUE),
            )
            maxIdleTime = 0 // 不踢空闲
        }

        override fun getUserByName(username: String): User? =
            if (username == USERNAME) user else null

        override fun doesExist(username: String) = username == USERNAME

        override fun authenticate(authentication: Authentication): User {
            if (authentication is UsernamePasswordAuthentication &&
                authentication.username == USERNAME &&
                authentication.password == code
            ) {
                return user
            }
            throw AuthenticationFailedException("访问码不正确")
        }

        override fun getAdminName(): String = "admin"

        @Deprecated("Deprecated in Java")
        @Suppress("DEPRECATION")
        override fun delete(username: String) {}

        @Deprecated("Deprecated in Java")
        @Suppress("DEPRECATION")
        override fun save(user: User) {}

        override fun getAllUserNames(): Array<String> = arrayOf(USERNAME)

        override fun isAdmin(username: String) = false
    }
}
