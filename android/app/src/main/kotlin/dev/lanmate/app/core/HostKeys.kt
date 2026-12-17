package dev.lanmate.app.core

import org.apache.sshd.common.config.keys.PublicKeyEntry
import java.io.ByteArrayInputStream
import java.io.ByteArrayOutputStream
import java.io.DataInputStream
import java.io.DataOutputStream
import java.io.File
import java.io.IOException
import java.security.KeyFactory
import java.security.KeyPair
import java.security.KeyPairGenerator
import java.security.MessageDigest
import java.security.spec.ECGenParameterSpec
import java.security.spec.PKCS8EncodedKeySpec
import java.security.spec.X509EncodedKeySpec
import java.util.Base64

/**
 * 手机端的 SSH 主机密钥。首次运行时生成一对 ECDSA P-256 密钥，保存在应用私有目录。
 *
 * 选 ECDSA 而不是 Ed25519 / RSA：Android 8+ 自带的加密提供者就能生成和签名，不需要捆绑
 * 额外的密码学库；电脑端（Go）和标准 ssh 客户端也都支持。
 *
 * 主机公钥的 SHA-256 同时作为本机的稳定设备 ID：公告在 mDNS TXT 记录的 id 字段里，
 * 电脑端据此识别设备，改名、换 IP 都不受影响。
 */
class HostKeys(private val file: File) {

    class HostKey(
        val keyPair: KeyPair,
        /** SSH 线上格式的公钥（RFC 5656 的 ecdsa-sha2-nistp256 公钥体）。 */
        val sshPublicKey: ByteArray,
        /** 设备 ID：SHA-256(sshPublicKey) 的十六进制，与电脑端 pairing.HostKeyID 一致。 */
        val id: String,
        /** OpenSSH 风格指纹，用于展示。 */
        val fingerprint: String,
    )

    fun loadOrCreate(): HostKey {
        val pair = load() ?: generate()
        return describe(pair)
    }

    private fun load(): KeyPair? {
        if (!file.isFile) {
            return null
        }
        return try {
            val input = DataInputStream(ByteArrayInputStream(file.readBytes()))
            if (input.readInt() != MAGIC) {
                return null
            }
            val privateKey = ByteArray(input.readInt()).also(input::readFully)
            val publicKey = ByteArray(input.readInt()).also(input::readFully)
            val factory = KeyFactory.getInstance("EC")
            KeyPair(
                factory.generatePublic(X509EncodedKeySpec(publicKey)),
                factory.generatePrivate(PKCS8EncodedKeySpec(privateKey)),
            )
        } catch (e: Exception) {
            // 文件损坏：当作没有，重新生成（电脑端会提示主机密钥变化并要求重新配对）
            null
        }
    }

    private fun generate(): KeyPair {
        val generator = KeyPairGenerator.getInstance("EC")
        generator.initialize(ECGenParameterSpec("secp256r1"))
        val pair = generator.generateKeyPair()

        val buffer = ByteArrayOutputStream()
        val output = DataOutputStream(buffer)
        output.writeInt(MAGIC)
        output.writeBlob(pair.private.encoded)
        output.writeBlob(pair.public.encoded)
        output.flush()

        file.parentFile?.mkdirs()
        // 先写临时文件再改名，避免中断留下半截密钥
        val tmp = File(file.parentFile, file.name + ".tmp")
        try {
            tmp.writeBytes(buffer.toByteArray())
            if (!tmp.renameTo(file)) {
                throw IOException("无法保存主机密钥到 ${file.absolutePath}")
            }
        } finally {
            tmp.delete()
        }
        // 应用私有目录本身已有沙箱保护，这里再把权限收紧到仅本应用可读
        file.setReadable(false, false)
        file.setReadable(true, true)
        file.setWritable(false, false)
        file.setWritable(true, true)
        return pair
    }

    companion object {
        private const val MAGIC = 0x4C4D4B31 // "LMK1"

        private fun DataOutputStream.writeBlob(bytes: ByteArray) {
            writeInt(bytes.size)
            write(bytes)
        }

        /** 从密钥对推导公钥体、设备 ID 和指纹。 */
        fun describe(pair: KeyPair): HostKey {
            val entry = PublicKeyEntry.toString(pair.public)
                ?: throw IOException("无法编码主机公钥")
            val blob = Base64.getDecoder().decode(entry.substringAfter(' ').trim())
            val digest = MessageDigest.getInstance("SHA-256").digest(blob)
            val hex = StringBuilder(digest.size * 2)
            for (b in digest) {
                hex.append(String.format("%02x", b))
            }
            val fingerprint = "SHA256:" + Base64.getEncoder().withoutPadding().encodeToString(digest)
            return HostKey(pair, blob, hex.toString(), fingerprint)
        }
    }
}
