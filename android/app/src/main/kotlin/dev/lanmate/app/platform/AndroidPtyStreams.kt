package dev.lanmate.app.platform

import android.os.ParcelFileDescriptor
import android.system.ErrnoException
import android.system.Os
import android.system.OsConstants
import dev.lanmate.app.core.FdStreamOpener
import java.io.IOException
import java.io.InterruptedIOException
import java.io.InputStream
import java.io.OutputStream
import java.util.concurrent.atomic.AtomicBoolean

/**
 * 用 ParcelFileDescriptor.adoptFd 收养 pty 主设备 fd，读写走 android.system.Os 的裸系统调用。
 *
 * 关键点：fd 的所有权只在 PFD 一处——两个流都不自己关 fd，都只调一次 [ParcelFileDescriptor.close]，
 * 由 [AtomicBoolean] 保证只发生一次。这样不会出现“两个流各自 adoptFd、先关的那个释放 fd 后
 * 另一个误关被复用的 fd”的问题。
 */
class AndroidPtyStreams : FdStreamOpener {

    override fun open(fd: Int): Pair<InputStream, OutputStream> {
        val pfd = ParcelFileDescriptor.adoptFd(fd)
        val jfd = pfd.fileDescriptor
        val closed = AtomicBoolean(false)
        fun closeOnce() {
            if (closed.compareAndSet(false, true)) {
                runCatching { pfd.close() }
            }
        }

        val input = object : InputStream() {
            override fun read(): Int {
                val one = ByteArray(1)
                val n = read(one, 0, 1)
                return if (n <= 0) -1 else one[0].toInt() and 0xFF
            }

            override fun read(buffer: ByteArray, byteOffset: Int, byteCount: Int): Int {
                while (true) {
                    try {
                        return Os.read(jfd, buffer, byteOffset, byteCount)
                    } catch (e: ErrnoException) {
                        // pty 从端全部关闭后主端 read 返回 EIO——这是正常的 EOF
                        if (e.errno == OsConstants.EIO) {
                            return -1
                        }
                        if (e.errno == OsConstants.EINTR) {
                            continue
                        }
                        throw IOException("读取 pty 失败: ${e.message}", e)
                    } catch (e: InterruptedIOException) {
                        if (e.bytesTransferred > 0) {
                            return e.bytesTransferred
                        }
                        // 没读到任何字节就被打断：重试
                    }
                }
            }

            override fun available(): Int = 0

            override fun close() = closeOnce()
        }

        val output = object : OutputStream() {
            override fun write(one: Int) {
                val buf = byteArrayOf(one.toByte())
                write(buf, 0, 1)
            }

            override fun write(buffer: ByteArray, byteOffset: Int, byteCount: Int) {
                var off = byteOffset
                var remaining = byteCount
                while (remaining > 0) {
                    try {
                        val n = Os.write(jfd, buffer, off, remaining)
                        off += n
                        remaining -= n
                    } catch (e: ErrnoException) {
                        if (e.errno == OsConstants.EINTR) {
                            continue
                        }
                        throw IOException("写入 pty 失败: ${e.message}", e)
                    } catch (e: InterruptedIOException) {
                        // 部分写入：继续写剩余部分
                        off += e.bytesTransferred
                        remaining -= e.bytesTransferred
                    }
                }
            }

            override fun close() = closeOnce()
        }

        return input to output
    }
}
