package dev.lanmate.app.core

import org.apache.sshd.common.util.io.IoUtils
import org.apache.sshd.server.Environment
import org.apache.sshd.server.ExitCallback
import org.apache.sshd.server.channel.ChannelSession
import org.apache.sshd.server.command.Command
import org.slf4j.LoggerFactory
import java.io.InputStream
import java.io.OutputStream
import java.util.concurrent.CountDownLatch
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicBoolean

/**
 * SSH 会话通道后面的 shell（或 exec 命令）。
 *
 * 电脑申请了 pty 时，子进程跑在真实终端里：窗口尺寸变化通过 SIGWINCH 同步，
 * Ctrl+C 等控制键由终端线路规程处理。没有 pty 时走管道。
 */
class ShellCommand(
    /** 会话信息（终端类型、尺寸、尺寸变化回调）。 */
    private val session: ChannelSessionLike,
    private val spawner: ShellSpawner,
    /** 要执行的命令；null 表示交互式 shell。 */
    private val command: String?,
    /** shell 的基础环境变量（HOME、PATH 等）。 */
    private val baseEnvironment: () -> Map<String, String>,
    /** shell 的初始工作目录；null 表示沿用应用进程的当前目录。 */
    private val workingDirectory: String? = null,
) : Command {
    private val log = LoggerFactory.getLogger(ShellCommand::class.java)

    private var stdin: InputStream? = null
    private var stdout: OutputStream? = null
    private var stderr: OutputStream? = null
    private var exitCallback: ExitCallback? = null

    @Volatile
    private var child: ChildProcess? = null
    private val finished = AtomicBoolean(false)
    private var pumps = CountDownLatch(1)

    override fun setInputStream(inputStream: InputStream) {
        stdin = inputStream
    }

    override fun setOutputStream(outputStream: OutputStream) {
        stdout = outputStream
    }

    override fun setErrorStream(errorStream: OutputStream) {
        stderr = errorStream
    }

    override fun setExitCallback(callback: ExitCallback) {
        exitCallback = callback
    }

    override fun start(channel: ChannelSession, env: Environment) {
        val environment = HashMap(baseEnvironment())
        var cols = DEFAULT_COLS
        var rows = DEFAULT_ROWS
        if (session.hasPty) {
            session.env[Environment.ENV_TERM]?.let { environment["TERM"] = it }
            cols = session.env[Environment.ENV_COLUMNS]?.toIntOrNull() ?: cols
            rows = session.env[Environment.ENV_LINES]?.toIntOrNull() ?: rows
            environment["COLUMNS"] = cols.toString()
            environment["LINES"] = rows.toString()
        } else {
            // 没有终端：别让子进程以为自己在终端里
            environment["TERM"] = "dumb"
        }

        val process = try {
            spawner.spawn(command, environment, cols, rows, session.hasPty, workingDirectory)
        } catch (e: Exception) {
            // 启动不了子进程：把原因告诉电脑，并沿用 shell 的惯例返回 127（命令无法执行）
            log.warn("无法启动 shell: {}", e.toString())
            runCatching { stdout?.write("lanmate: 无法启动 shell: ${e.message}\n".toByteArray()) }
            finished.set(true)
            exitCallback?.onExit(127, e.message, true)
            return
        }
        child = process

        if (process.hasPty) {
            session.onResize { c, r -> process.resize(c, r) }
        }

        // 子进程输出 → 电脑
        pumps = CountDownLatch(1 + (if (process.error != null) 1 else 0))
        startThread("lanmate-shell-out") {
            runCatching {
                process.output.use { source -> stdout?.let { source.copyTo(it) } }
            }.onFailure { e ->
                if (!finished.get()) {
                    log.debug("shell 输出中断: {}", e.toString())
                }
            }
            pumps.countDown()
        }
        // 子进程 stderr → 电脑（pty 模式下已合并进终端，没有独立的 stderr）
        process.error?.let { source ->
            startThread("lanmate-shell-err") {
                runCatching {
                    source.use { s ->
                        val target = stderr ?: return@use
                        val buffer = ByteArray(8192)
                        while (true) {
                            val r = s.read(buffer)
                            if (r < 0) break
                            target.write(buffer, 0, r)
                            target.flush()
                        }
                    }
                }
                pumps.countDown()
            }
        }
        // 电脑输入 → 子进程
        startThread("lanmate-shell-in") {
            runCatching {
                val source = stdin ?: return@startThread
                val target = process.input
                val buffer = ByteArray(IO_BUFFER)
                while (true) {
                    val n = source.read(buffer)
                    if (n < 0) break
                    target.write(buffer, 0, n)
                    target.flush()
                }
            }
            // 电脑关闭了输入：管道模式让子进程读到 EOF；pty 没有“半关闭”，等 shell 自己退出
            if (!process.hasPty) {
                IoUtils.closeQuietly(process.input)
            }
        }
        // 等子进程结束
        startThread("lanmate-shell-wait") {
            val code = runCatching { process.waitFor() }.getOrElse { e ->
                log.warn("等待 shell 退出失败: {}", e.toString())
                1
            }
            finish(code)
        }
    }

    private fun finish(code: Int) {
        if (!finished.compareAndSet(false, true)) {
            return
        }
        // 给输出泵一点时间把最后的输出送出去
        runCatching { pumps.await(OUTPUT_DRAIN_SECONDS, TimeUnit.SECONDS) }
        runCatching { child?.close() }
        exitCallback?.onExit(code)
    }

    /** MINA 在通道关闭时调用：把子进程及其进程组清理干净，避免留下孤儿 shell。 */
    override fun destroy(channel: ChannelSession) {
        val process = child
        if (process == null || finished.get()) {
            return
        }
        runCatching { process.hangup() }
        // 有些程序会忽略 SIGHUP，两秒后强杀
        Thread({
            runCatching {
                Thread.sleep(KILL_DELAY_MS)
                if (!finished.get()) {
                    process.kill()
                }
            }
        }, "lanmate-shell-kill").apply {
            isDaemon = true
            start()
        }
        // 关掉与子进程之间的流：阻塞中的读写线程得以退出
        runCatching { process.close() }
    }

    private fun startThread(name: String, body: () -> Unit) {
        Thread(body, name).apply {
            isDaemon = true
            start()
        }
    }

    companion object {
        private const val IO_BUFFER = 32 * 1024
        private const val OUTPUT_DRAIN_SECONDS = 2L
        private const val KILL_DELAY_MS = 2000L
        const val DEFAULT_COLS = 80
        const val DEFAULT_ROWS = 24
    }
}
