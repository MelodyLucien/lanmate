package dev.lanmate.app.core

import org.json.JSONArray
import org.json.JSONObject
import java.io.File
import java.io.IOException
import java.security.SecureRandom
import java.util.UUID

/**
 * 已配对设备（信任列表），持久化为应用私有目录里的 JSON。
 *
 * 记录的是电脑端客户端公钥的规范形式（"ecdsa-sha2-nistp256 AAAA..."，与 authorized_keys 一致）。
 */
class TrustStore(private val file: File) {

    data class PairedDevice(
        val id: String,
        /** 电脑自报的名字（SSH 用户名），只用于展示。 */
        val name: String,
        /** authorized_keys 形式的公钥。 */
        val publicKey: String,
        val pairedAt: Long,
        /** true 表示没有公钥、只对当次连接有效（例如没带密钥的标准 ssh 客户端输对了配对码）。 */
        val temporary: Boolean = false,
    )

    private val lock = Any()
    private var devices: MutableList<PairedDevice> = load()

    /** 列表变化时（主线程之外）被调用。 */
    var listener: (() -> Unit)? = null

    fun list(): List<PairedDevice> = synchronized(lock) { devices.toList() }

    fun find(publicKey: String): PairedDevice? = synchronized(lock) {
        devices.firstOrNull { !it.temporary && it.publicKey == publicKey }
    }

    fun get(id: String): PairedDevice? = synchronized(lock) { devices.firstOrNull { it.id == id } }

    /** 登记一台设备；同一把公钥只保留一条（更新名字）。返回记录。 */
    fun add(name: String, publicKey: String): PairedDevice {
        val cleanName = sanitizeName(name)
        val device: PairedDevice
        var saved = false
        synchronized(lock) {
            val existing = devices.indexOfFirst { !it.temporary && it.publicKey == publicKey }
            if (existing >= 0) {
                val old = devices[existing]
                device = old.copy(name = cleanName)
                devices[existing] = device
            } else {
                device = PairedDevice(UUID.randomUUID().toString(), cleanName, publicKey, System.currentTimeMillis())
                devices.add(device)
            }
            saved = saveLocked()
        }
        if (saved) {
            listener?.invoke()
        }
        return device
    }

    /** 构造一条只在当次连接有效的“临时配对”记录（不落盘）。 */
    fun temporary(name: String): PairedDevice =
        PairedDevice("", sanitizeName(name), "", System.currentTimeMillis(), temporary = true)

    /** 按 ID 撤销信任。返回是否确实删除了记录。 */
    fun remove(id: String): Boolean {
        val removed = synchronized(lock) {
            if (devices.removeAll { it.id == id && !it.temporary }) {
                saveLocked()
            } else {
                false
            }
        }
        if (removed) {
            listener?.invoke()
        }
        return removed
    }

    private fun load(): MutableList<PairedDevice> {
        if (!file.isFile) {
            return mutableListOf()
        }
        return try {
            val root = JSONObject(file.readText(Charsets.UTF_8))
            val array = root.optJSONArray("devices") ?: JSONArray()
            val result = ArrayList<PairedDevice>(array.length())
            for (i in 0 until array.length()) {
                val item = array.getJSONObject(i)
                val key = item.optString("publicKey")
                val id = item.optString("id")
                // 没有公钥的临时记录不入库；数据不完整的条目直接忽略
                if (key.isNotEmpty() && id.isNotEmpty()) {
                    result.add(
                        PairedDevice(
                            id = id,
                            name = item.optString("name", "电脑"),
                            publicKey = key,
                            pairedAt = item.optLong("pairedAt", 0L),
                        ),
                    )
                }
            }
            result
        } catch (e: Exception) {
            // 文件损坏时从空列表开始，避免整个服务起不来
            mutableListOf()
        }
    }

    /** 须持锁调用；返回是否写入成功。 */
    private fun saveLocked(): Boolean {
        return try {
            val array = JSONArray()
            for (device in devices) {
                if (device.temporary) {
                    continue
                }
                array.put(
                    JSONObject()
                        .put("id", device.id)
                        .put("name", device.name)
                        .put("publicKey", device.publicKey)
                        .put("pairedAt", device.pairedAt),
                )
            }
            val text = JSONObject().put("version", 1).put("devices", array).toString(2)
            file.parentFile?.mkdirs()
            val tmp = File(file.parentFile, file.name + ".tmp")
            tmp.writeText(text, Charsets.UTF_8)
            if (!tmp.renameTo(file)) {
                throw IOException("无法写入 ${file.absolutePath}")
            }
            true
        } catch (e: Exception) {
            false
        }
    }

    companion object {
        private val random = SecureRandom()

        /** 设备名只保留可打印字符并限长，避免把控制字符带进通知和界面。 */
        fun sanitizeName(name: String?): String {
            val cleaned = StringBuilder()
            for (ch in (name ?: "").trim()) {
                if (ch.code in 0x20..0x7E || ch.code >= 0xA0) {
                    cleaned.append(ch)
                }
                if (cleaned.length >= 64) {
                    break
                }
            }
            val result = cleaned.toString().trim()
            return if (result.isEmpty()) "电脑" else result
        }

        /** 生成 6 位数字配对码（保留前导零）。 */
        fun generateCode(): String = String.format("%06d", random.nextInt(1_000_000))
    }
}
