package dev.lanmate.app.core

import org.apache.commons.net.ftp.FTPClient
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotEquals
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.rules.TemporaryFolder
import java.io.ByteArrayInputStream
import java.io.ByteArrayOutputStream
import java.io.File

/**
 * FTP 共享的端到端测试：真实启动 FTPServer，用 commons-net 客户端走一遍
 * 鉴权、列目录、上传、下载，并验证错误访问码被拒绝。
 */
class FtpShareManagerTest {

    companion object {
        init {
            // 测试里强制用 simple provider，让 FTPServer 的错误输出可见
            // （默认可能选中 LogcatServiceProvider，其输出进了 android.util.Log 的桩）
            System.setProperty("slf4j.provider", "org.slf4j.simple.SimpleServiceProvider")
        }
    }

    @get:Rule
    val tmp = TemporaryFolder()

    private fun connect(port: Int, password: String): FTPClient {
        val client = FTPClient()
        client.controlEncoding = "UTF-8" // 中文文件名；真实客户端（资源管理器）都用 UTF-8
        client.addProtocolCommandListener(
            org.apache.commons.net.PrintCommandListener(System.out, true),
        )
        client.connect("127.0.0.1", port)
        assertTrue("连接失败: ${client.replyString}", client.replyCode == 220)
        assertTrue("登录失败: ${client.replyString}", client.login(FtpShareManager.USERNAME, password))
        client.enterLocalPassiveMode()
        client.setFileType(FTPClient.BINARY_FILE_TYPE)
        return client
    }

    @Test
    fun `开启后可以用访问码上传下载`() {
        val root = tmp.newFolder("sdcard")
        File(root, "existing.txt").writeText("already here")
        val manager = FtpShareManager(rootDir = root, port = 22121)
        assertFalse(manager.isRunning)
        val code = manager.start()
        assertTrue("访问码应是 6 位数字", code.length == 6 && code.all { it.isDigit() })
        assertTrue(manager.isRunning)

        try {
            val client = connect(22121, code)
            try {
                // 列目录
                val names = client.listFiles().map { it.name }
                assertTrue("应能看到已有文件: $names", names.contains("existing.txt"))
                // 上传
                assertTrue(
                    client.storeFile("uploaded.txt", ByteArrayInputStream("ftp 内容 ✓".toByteArray(Charsets.UTF_8))),
                )
                assertTrue(File(root, "uploaded.txt").readText(Charsets.UTF_8).contains("ftp 内容"))
                // 下载
                val out = ByteArrayOutputStream()
                assertTrue(client.retrieveFile("existing.txt", out))
                assertEquals("already here", out.toString("UTF-8"))
                // 子目录
                assertTrue(client.makeDirectory("新建目录"))
                assertTrue(File(root, "新建目录").isDirectory)
            } finally {
                client.logout()
                client.disconnect()
            }
        } finally {
            manager.stop()
        }
        assertFalse(manager.isRunning)
    }

    @Test
    fun `错误访问码被拒绝`() {
        val manager = FtpShareManager(rootDir = tmp.newFolder("sdcard"), port = 22122)
        manager.start()
        try {
            val client = FTPClient()
            client.connect("127.0.0.1", 22122)
            assertFalse("错误访问码不应通过", client.login(FtpShareManager.USERNAME, "000000"))
            client.disconnect()
        } finally {
            manager.stop()
        }
    }

    @Test
    fun `非空目录整棵递归删除`() {
        val root = tmp.newFolder("sdcard")
        val tree = File(root, "tree").apply { mkdirs() }
        File(tree, "sub").apply { mkdirs() }
        File(tree, "sub/deep.txt").writeText("deep")
        File(tree, "file.txt").writeText("f")
        // 软链接：只应断链，不跟随删除目标内容
        val target = File(root, "outside.txt").apply { writeText("do not follow") }
        runCatching {
            java.nio.file.Files.createSymbolicLink(File(tree, "link.txt").toPath(), target.toPath())
        }

        val manager = FtpShareManager(rootDir = root, port = 22125)
        manager.start()
        try {
            val client = connect(22125, manager.accessCode!!)
            try {
                // RMD 一个非空目录：Nautilus 删除文件夹走的就是这条
                assertTrue("RMD 非空目录应成功", client.removeDirectory("tree"))
                assertFalse("整棵树应被删除", tree.exists())
                assertFalse("子目录应被删除", File(root, "tree/sub").exists())
                assertTrue("软链接目标不应被跟随删除", target.exists())
            } finally {
                client.logout()
                client.disconnect()
            }
        } finally {
            manager.stop()
        }
    }

    @Test
    fun `目录穿越被拒绝`() {
        val root = tmp.newFolder("sdcard")
        val outside = tmp.newFolder("outside")
        File(outside, "secret.txt").writeText("should survive")

        val manager = FtpShareManager(rootDir = root, port = 22126)
        manager.start()
        try {
            val client = connect(22126, manager.accessCode!!)
            try {
                // RMD /../outside 试图越界：应被拒
                assertFalse("目录穿越不应成功", client.removeDirectory("/../outside"))
                assertTrue("chroot 外的文件不应受影响", File(outside, "secret.txt").exists())
            } finally {
                client.logout()
                client.disconnect()
            }
        } finally {
            manager.stop()
        }
    }

    @Test
    fun `每次开启访问码都刷新`() {
        val manager = FtpShareManager(rootDir = tmp.newFolder("sdcard"), port = 22123)
        val first = manager.start()
        manager.stop()
        val second = manager.start()
        assertNotEquals("两次开启的访问码应不同", first, second)
        manager.stop()
    }

    @Test
    fun `停止后端口不再接受连接`() {
        val manager = FtpShareManager(rootDir = tmp.newFolder("sdcard"), port = 22124)
        manager.start()
        manager.stop()
        val client = FTPClient()
        var refused = false
        try {
            client.connect("127.0.0.1", 22124)
            refused = !client.isConnected || client.login(FtpShareManager.USERNAME, "123456")
        } catch (e: Exception) {
            refused = true
        } finally {
            runCatching { client.disconnect() }
        }
        assertTrue("停止后不应能登录", refused)
    }
}
