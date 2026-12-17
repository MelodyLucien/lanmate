package dev.lanmate.app.core

import java.io.IOException

/**
 * 通过 JNI 调用 forkpty，给 shell 一个真实的终端。实现见 src/main/cpp/lanmate_pty.cpp。
 *
 * Android 上用 [ensureLoaded] 加载 APK 里的 liblanmatepty.so；
 * 桌面 JVM 单测用 [loadFrom] 加载为本机编译的同一份源码。
 */
object JniPty {
    @Volatile
    private var loaded = false

    fun ensureLoaded() {
        if (loaded) {
            return
        }
        synchronized(this) {
            if (!loaded) {
                System.loadLibrary("lanmatepty")
                loaded = true
            }
        }
    }

    fun loadFrom(path: String) {
        synchronized(this) {
            if (!loaded) {
                System.load(path)
                loaded = true
            }
        }
    }

    /**
     * 启动子进程，返回 [masterFd, pid]；exec 失败时抛 [IOException]。
     * [cwd] 是子进程的工作目录，null 表示沿用当前目录。
     */
    external fun spawn(
        cmd: ByteArray,
        args: Array<ByteArray>,
        env: Array<ByteArray>,
        cols: Int,
        rows: Int,
        cwd: ByteArray?,
    ): IntArray

    /** 设置终端窗口大小（内核随之向子进程前台进程组投递 SIGWINCH）。 */
    external fun resize(masterFd: Int, cols: Int, rows: Int)

    /** 阻塞到子进程结束；返回退出码，被信号终止时为 128 + 信号编号。 */
    external fun waitFor(pid: Int): Int

    /** 向进程（processGroup 时为整个进程组）发送信号。 */
    external fun kill(pid: Int, signal: Int, processGroup: Boolean)
}
