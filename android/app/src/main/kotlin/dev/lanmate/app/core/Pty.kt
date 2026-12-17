package dev.lanmate.app.core

import java.io.Closeable
import java.io.File
import java.io.IOException
import java.io.InputStream
import java.io.OutputStream

/** Unix 信号编号（Linux）。 */
object Signals {
    const val SIGHUP = 1
    const val SIGINT = 2
    const val SIGKILL = 9
    const val SIGTERM = 15
}

/**
 * 把原生文件描述符包成一对输入/输出流。Android 上用 ParcelFileDescriptor.adoptFd（公开 API），
 * 桌面 JVM 单测用反射；由平台层在启动时安装。
 *
 * 必须只收养一次、两个流共用同一份所有权：先关的流负责关闭 fd，另一个流随后看到的是已关闭状态。
 */
interface FdStreamOpener {
    fun open(fd: Int): Pair<InputStream, OutputStream>
}

object FdStreams {
    @Volatile
    var opener: FdStreamOpener? = null
}

/** 一个正在运行的 shell 子进程。 */
interface ChildProcess : Closeable {
    /** 子进程输出；pty 模式下 stderr 已由终端合并进来。 */
    val output: InputStream

    /** 仅管道模式有独立的 stderr。 */
    val error: InputStream?

    /** 子进程输入。 */
    val input: OutputStream

    val hasPty: Boolean

    fun resize(cols: Int, rows: Int)

    /** 阻塞到子进程结束；返回退出码，被信号终止时为 128 + 信号编号。 */
    fun waitFor(): Int

    /** 挂断：向进程组发 SIGHUP，就像终端关闭一样。 */
    fun hangup()

    /** 强制结束。 */
    fun kill()
}

/** 创建 shell 子进程。有 pty 请求时用真实终端，否则用管道。 */
interface ShellSpawner {
    /**
     * @param command 非空时执行这条命令，否则启动交互式 shell
     * @param usePty 客户端是否申请了终端
     * @param cwd 子进程的初始工作目录，null 表示沿用当前目录
     */
    fun spawn(
        command: String?,
        env: Map<String, String>,
        cols: Int,
        rows: Int,
        usePty: Boolean,
        cwd: String?,
    ): ChildProcess
}

/** 用 [shell] 可执行文件（Android 上是 /system/bin/sh）启动子进程。 */
class ProcessShellSpawner(private val shell: String) : ShellSpawner {
    override fun spawn(
        command: String?,
        env: Map<String, String>,
        cols: Int,
        rows: Int,
        usePty: Boolean,
        cwd: String?,
    ): ChildProcess {
        val argv = if (command == null) listOf(shell) else listOf(shell, "-c", command)
        return if (usePty) {
            PtyChildProcess.spawn(argv, env, cols, rows, cwd)
        } else {
            PipeChildProcess.spawn(argv, env, cwd)
        }
    }
}

/** forkpty 启动的子进程：通过 pty 主设备读写。 */
class PtyChildProcess private constructor(
    private val masterFd: Int,
    private val pid: Int,
    private val masterInput: InputStream,
    private val masterOutput: OutputStream,
) : ChildProcess {
    override val output: InputStream get() = masterInput
    override val error: InputStream? = null
    override val input: OutputStream get() = masterOutput
    override val hasPty: Boolean = true

    override fun resize(cols: Int, rows: Int) {
        if (cols > 0 && rows > 0) {
            JniPty.resize(masterFd, cols, rows)
        }
    }

    override fun waitFor(): Int = JniPty.waitFor(pid)

    override fun hangup() {
        JniPty.kill(pid, Signals.SIGHUP, processGroup = true)
    }

    override fun kill() {
        JniPty.kill(pid, Signals.SIGKILL, processGroup = true)
    }

    override fun close() {
        try {
            masterOutput.close()
        } catch (_: IOException) {
        }
        try {
            masterInput.close()
        } catch (_: IOException) {
        }
    }

    companion object {
        fun spawn(argv: List<String>, env: Map<String, String>, cols: Int, rows: Int, cwd: String?): PtyChildProcess {
            JniPty.ensureLoaded()
            val opener = FdStreams.opener ?: throw IOException("未安装 FdStreamOpener，无法使用 pty")
            val result = JniPty.spawn(
                argv[0].toByteArray(Charsets.UTF_8),
                argv.map { it.toByteArray(Charsets.UTF_8) }.toTypedArray(),
                env.map { "${it.key}=${it.value}" }.toByteArrays(),
                cols,
                rows,
                cwd?.toByteArray(Charsets.UTF_8),
            )
            val masterFd = result[0]
            val pid = result[1]
            val streams = runCatching { opener.open(masterFd) }
            if (streams.isFailure) {
                // 流打不开就别留下孤儿进程
                JniPty.kill(pid, Signals.SIGKILL, processGroup = true)
                JniPty.waitFor(pid)
                throw IOException("无法使用 pty 主设备", streams.exceptionOrNull())
            }
            val opened = streams.getOrThrow()
            return PtyChildProcess(masterFd, pid, opened.first, opened.second)
        }
    }
}

/** ProcessBuilder 启动的子进程：标准输入输出都是管道，没有终端。 */
class PipeChildProcess private constructor(private val process: Process) : ChildProcess {
    override val output: InputStream = process.inputStream
    override val error: InputStream = process.errorStream
    override val input: OutputStream = process.outputStream
    override val hasPty: Boolean = false

    override fun resize(cols: Int, rows: Int) {} // 没有终端，尺寸无从谈起

    override fun waitFor(): Int = process.waitFor()

    override fun hangup() {
        process.destroy()
    }

    override fun kill() {
        process.destroy()
        if (process.isAlive) {
            process.destroyForcibly()
        }
    }

    override fun close() {
        try {
            input.close()
        } catch (_: IOException) {
        }
        try {
            output.close()
        } catch (_: IOException) {
        }
        try {
            error?.close()
        } catch (_: IOException) {
        }
    }

    companion object {
        fun spawn(argv: List<String>, env: Map<String, String>, cwd: String?): PipeChildProcess {
            val builder = ProcessBuilder(argv)
            builder.environment().apply {
                clear()
                putAll(env)
            }
            if (cwd != null) {
                // 目录不存在或进不去时沿用当前目录，不影响命令执行
                builder.directory(File(cwd).takeIf { it.isDirectory })
            }
            return PipeChildProcess(builder.start())
        }
    }
}

private fun List<String>.toByteArrays(): Array<ByteArray> = map { it.toByteArray(Charsets.UTF_8) }.toTypedArray()
