package dev.lanmate.app.core

import org.json.JSONObject
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

class ClipboardProtocolTest {

    @Test
    fun `encode 与 decode 往返`() {
        val message = ClipboardMessage(
            type = ClipboardMessage.TYPE_CLIPBOARD,
            origin = ClipboardMessage.ORIGIN_PC,
            mime = ClipboardMessage.MIME_TEXT,
            data = "第一行\nsecond line ✓",
            device = null,
            ts = 1733300000L,
        )
        val decoded = ClipboardMessage.decode(message.encode())!!
        assertEquals(message.type, decoded.type)
        assertEquals(message.origin, decoded.origin)
        assertEquals(message.mime, decoded.mime)
        assertEquals(message.data, decoded.data)
        assertEquals(1733300000L, decoded.ts)
        assertTrue(decoded.isText)
    }

    @Test
    fun `字段一致 - 与电脑端 json 标签对齐`() {
        val json = JSONObject(ClipboardMessage.clipboard("hello").encode())
        assertEquals(ClipboardMessage.VERSION, json.getInt("v"))
        assertEquals("clipboard", json.getString("type"))
        assertEquals("phone", json.getString("origin"))
        assertEquals("text/plain", json.getString("mime"))
        assertEquals("hello", json.getString("data"))
        // 电脑端 Message struct 的 json tag：type/origin/mime/data/ts/device/status
        assertEquals(
            setOf("v", "type", "origin", "mime", "data", "ts"),
            json.keySet().toSet(),
        )
    }

    @Test
    fun `ack 带状态字段`() {
        val json = JSONObject(ClipboardMessage.ack(ClipboardMessage.STATUS_NOTIFY).encode())
        assertEquals("ack", json.getString("type"))
        assertEquals("notify", json.getString("status"))
        assertNull(ClipboardMessage.decode("not json"))
        assertNull(ClipboardMessage.decode("  "))
    }

    @Test
    fun `分线器把拆包的行拼回来`() {
        val lines = mutableListOf<ClipboardMessage>()
        val splitter = ClipboardLineSplitter({ lines += it }, {})
        val message = ClipboardMessage.clipboard("跨包的中文字符串 content")
        val bytes = (message.encode() + "\n").toByteArray(Charsets.UTF_8)
        // 从中间（多字节字符处）切开
        splitter.feed(bytes, 0, 20)
        assertEquals(0, lines.size)
        splitter.feed(bytes, 20, bytes.size - 20)
        assertEquals(1, lines.size)
        assertEquals("跨包的中文字符串 content", lines[0].data)
    }

    @Test
    fun `一次喂多行`() {
        val lines = mutableListOf<ClipboardMessage>()
        val splitter = ClipboardLineSplitter({ lines += it }, {})
        val payload = ClipboardMessage.hello("pc-1").encode() + "\n\n" + ClipboardMessage.ack("ok").encode() + "\n"
        splitter.feed(payload.toByteArray(Charsets.UTF_8), 0, payload.length)
        assertEquals(2, lines.size)
        assertEquals(ClipboardMessage.TYPE_HELLO, lines[0].type)
        assertEquals(ClipboardMessage.TYPE_ACK, lines[1].type)
    }

    @Test
    fun `超长行触发回调且不再累积`() {
        var oversized = 0
        val lines = mutableListOf<ClipboardMessage>()
        val splitter = ClipboardLineSplitter({ lines += it }, { oversized++ })
        val junk = ByteArray(300) { 'x'.code.toByte() } // 没有 \n
        splitter.feed(junk, 0, junk.size)
        // 超过上限才触发
        assertEquals(0, oversized)
        val more = ByteArray(ClipboardMessage.MAX_BYTES) { 'y'.code.toByte() }
        splitter.feed(more, 0, more.size)
        assertEquals(1, oversized)
        assertEquals(0, lines.size)
    }

    @Test
    fun `isText 判定`() {
        assertFalse(
            ClipboardMessage(
                type = ClipboardMessage.TYPE_CLIPBOARD,
                origin = "pc",
                mime = "image/png",
            ).isText,
        )
        assertTrue(
            ClipboardMessage(type = ClipboardMessage.TYPE_CLIPBOARD, origin = "pc").isText,
        )
        assertFalse(ClipboardMessage.hello("x").isText)
    }
}
