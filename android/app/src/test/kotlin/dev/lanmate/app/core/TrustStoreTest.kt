package dev.lanmate.app.core

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.rules.TemporaryFolder

class TrustStoreTest {

    @get:Rule
    val tmp = TemporaryFolder()

    private fun store(): TrustStore = TrustStore(java.io.File(tmp.root, "devices.json"))

    private val key1 = "ecdsa-sha2-nistp256 AAAAE2VjZHNhLXNoYTItbmlzdHAyNTYAAAAIbmlzdHAyNTYAAABBBK58lB2eZiNBDLPaMzsMl4G5OSfDEdwcILzvG7BmR7jT/0aEERd2uS0XKG8UGoDcYJxx+7Z8cXbPKTmNyLYz7Gg="
    private val key2 = "ecdsa-sha2-nistp256 AAAAE2VjZHNhLXNoYTItbmlzdHAyNTYAAAAIbmlzdHAyNTYAAABBBEOgH0JFFt5k1S4qw94gKz97FCXLP6T6taFIkFfV/OAjrozs0M9lNnuGap6TkkZGHtFPPWSMYgSQ0cOEYtUFXH4="

    @Test
    fun `登记与查找`() {
        val s = store()
        val device = s.add("lucien-laptop", key1)
        assertEquals("lucien-laptop", device.name)
        assertEquals(device.id, s.find(key1)?.id)
        assertNull(s.find(key2))
        assertEquals(1, s.list().size)
    }

    @Test
    fun `同一把公钥只保留一条记录`() {
        val s = store()
        val first = s.add("old-name", key1)
        val second = s.add("new-name", key1)
        assertEquals(first.id, second.id)
        assertEquals("new-name", s.get(first.id)?.name)
        assertEquals(1, s.list().size)
    }

    @Test
    fun `持久化到磁盘并可重载`() {
        val file = java.io.File(tmp.root, "devices.json")
        val s1 = TrustStore(file)
        val added = s1.add("laptop", key1)
        val s2 = TrustStore(file)
        val loaded = s2.get(added.id)
        assertEquals(added.name, loaded?.name)
        assertEquals(key1, loaded?.publicKey)
    }

    @Test
    fun `撤销之后找不到`() {
        val s = store()
        val device = s.add("laptop", key1)
        assertTrue(s.remove(device.id))
        assertNull(s.get(device.id))
        assertNull(s.find(key1))
        assertFalse(s.remove(device.id))
    }

    @Test
    fun `临时配对不落盘不参与查找`() {
        val file = java.io.File(tmp.root, "devices.json")
        val s = TrustStore(file)
        val temp = s.temporary("no-key-ssh")
        assertTrue(temp.temporary)
        assertNull(s.find(temp.publicKey))
        assertEquals(0, TrustStore(file).list().size)
    }

    @Test
    fun `损坏的文件从空列表开始`() {
        val file = java.io.File(tmp.root, "devices.json")
        file.writeText("这不是 JSON{{{")
        assertEquals(0, TrustStore(file).list().size)
    }

    @Test
    fun `设备名清理`() {
        assertEquals("laptop", TrustStore.sanitizeName("laptop\n"))
        assertEquals("ab", TrustStore.sanitizeName("\u0001ab"))
        assertEquals(64, TrustStore.sanitizeName("x".repeat(100)).length)
        assertEquals("电脑", TrustStore.sanitizeName("   "))
        assertEquals("手机支持中文", TrustStore.sanitizeName("手机支持中文"))
    }

    @Test
    fun `列表变化触发监听`() {
        val s = store()
        var fired = 0
        s.listener = { fired++ }
        s.add("a", key1)
        s.add("b", key2)
        s.remove(s.list()[0].id)
        assertEquals(3, fired)
    }
}
