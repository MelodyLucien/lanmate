package dev.lanmate.app.core

import org.apache.ftpserver.ftplet.DefaultFtpReply
import org.apache.ftpserver.ftplet.FtpException
import org.apache.ftpserver.ftplet.FtpRequest
import org.apache.ftpserver.ftplet.FtpSession
import org.apache.ftpserver.ftplet.Ftplet
import org.apache.ftpserver.ftplet.FtpletResult
import org.slf4j.LoggerFactory
import java.io.File
import java.nio.file.Files

/**
 * 让「删除非空目录」像图形用户期望的那样工作。
 *
 * FTP 的 RMD 只能删空目录，而 Nautilus（gvfs）对 FTP 不会递归删除——
 * 直接 RMD 一个非空目录会被 550 拒绝，界面上表现为「没有足够的删除权限」。
 * 这个 Ftplet 拦截 RMD：目标是非空目录时整棵树递归删除（软链接只断链不跟随）。
 */
class RecursiveDeleteFtplet : Ftplet {

    private val log = LoggerFactory.getLogger(RecursiveDeleteFtplet::class.java)

    override fun init(fletContext: org.apache.ftpserver.ftplet.FtpletContext) {}

    override fun destroy() {}

    override fun beforeCommand(session: FtpSession, request: FtpRequest): FtpletResult {
        if (!request.command.equals("RMD", ignoreCase = true)) {
            return FtpletResult.DEFAULT
        }
        val argument = request.argument ?: return FtpletResult.DEFAULT
        val home = File(session.user.homeDirectory).canonicalFile
        // FTP 视图路径：绝对路径直接用；相对路径拼上客户端当前目录
        val viewPath = if (argument.startsWith("/")) {
            argument
        } else {
            val cwd = runCatching { session.fileSystemView.workingDirectory.absolutePath }.getOrNull() ?: "/"
            cwd.trimEnd('/') + "/" + argument
        }
        val target = runCatching { File(home, viewPath).canonicalFile }.getOrNull()
            ?: return FtpletResult.DEFAULT
        // 防目录穿越：必须落在 chroot 内
        if (!target.path.startsWith(home.path)) {
            session.write(DefaultFtpReply(550, "Not allowed."))
            return FtpletResult.SKIP
        }
        if (!target.isDirectory) {
            // 文件或不存在：交给默认 RMD 流程给出标准错误
            return FtpletResult.DEFAULT
        }

        val ok = deleteRecursively(target)
        if (ok) {
            log.info("FTP 递归删除目录：{}", target)
            session.write(DefaultFtpReply(250, "\"$argument\" removed."))
            return FtpletResult.SKIP
        }
        session.write(DefaultFtpReply(450, "Could not delete \"$argument\"."))
        return FtpletResult.SKIP
    }

    override fun afterCommand(session: FtpSession, request: FtpRequest, response: org.apache.ftpserver.ftplet.FtpReply): FtpletResult =
        FtpletResult.DEFAULT

    override fun onConnect(session: FtpSession): FtpletResult = FtpletResult.DEFAULT

    @Throws(FtpException::class)
    override fun onDisconnect(session: FtpSession): FtpletResult = FtpletResult.DEFAULT

    private fun deleteRecursively(file: File): Boolean {
        // 软链接不跟随，只断链本身
        val isSymlink = runCatching { Files.isSymbolicLink(file.toPath()) }.getOrDefault(false)
        if (file.isDirectory && !isSymlink) {
            file.listFiles()?.forEach { child ->
                if (!deleteRecursively(child)) {
                    return false
                }
            }
        }
        return runCatching {
            Files.deleteIfExists(file.toPath())
        }.getOrElse { e ->
            log.debug("删除失败 {}: {}", file, e.toString())
            false
        }
    }
}
