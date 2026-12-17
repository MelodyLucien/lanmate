package dev.lanmate.app.platform

import android.content.ComponentName
import android.content.Context
import android.net.nsd.NsdManager
import android.net.nsd.NsdServiceInfo
import android.util.Log
import java.util.Locale

/**
 * 通过系统的 NsdManager 把本机注册到 mDNS（_lanmate._tcp）。
 *
 * TXT 记录：id = 主机公钥 SHA-256 的十六进制（与电脑端 discovery.deviceID 一致），v = 协议版本。
 * 服务名冲突（同网段已有同名设备）时自动追加序号重试。
 */
class NsdAdvertiser(private val context: Context) {
    private var listener: NsdManager.RegistrationListener? = null
    private var attempts = 0

    fun start(name: String, port: Int, deviceId: String, onStatus: (String) -> Unit = {}) {
        stop()
        register(name, port, deviceId, 0, onStatus)
    }

    private fun register(baseName: String, port: Int, deviceId: String, suffix: Int, onStatus: (String) -> Unit) {
        val display = if (suffix == 0) baseName else "$baseName (${suffix + 1})"
        val info = NsdServiceInfo().apply {
            serviceName = display
            serviceType = SERVICE_TYPE
            setPort(port)
            // NsdManager 只接受可打印 ASCII
            setAttribute("id", deviceId.lowercase(Locale.US))
            setAttribute("v", "1")
        }
        val nsd = context.getSystemService(Context.NSD_SERVICE) as NsdManager
        val l = object : NsdManager.RegistrationListener {
            override fun onServiceRegistered(serviceInfo: NsdServiceInfo) {
                Log.i(TAG, "mDNS 已注册: ${serviceInfo.serviceName}:$port")
                onStatus("已在局域网广播（${serviceInfo.serviceName}）")
            }

            override fun onRegistrationFailed(serviceInfo: NsdServiceInfo, errorCode: Int) {
                if (attempts++ < 3) {
                    register(baseName, port, deviceId, attempts, onStatus)
                } else {
                    Log.w(TAG, "mDNS 注册失败 code=$errorCode（设备发现将不可用，可用 lanmate connect <IP> 兜底）")
                    onStatus("mDNS 注册失败，电脑端可用 lanmate connect <IP> 手动连接")
                }
            }

            override fun onServiceUnregistered(serviceInfo: NsdServiceInfo) {}
            override fun onUnregistrationFailed(serviceInfo: NsdServiceInfo, errorCode: Int) {}
        }
        listener = l
        attempts = suffix
        nsd.registerService(info, NsdManager.PROTOCOL_DNS_SD, l)
    }

    fun stop() {
        val l = listener ?: return
        listener = null
        runCatching {
            val nsd = context.getSystemService(Context.NSD_SERVICE) as NsdManager
            nsd.unregisterService(l)
        }.onFailure { Log.d(TAG, "unregisterService: ${it.message}") }
    }

    companion object {
        private const val TAG = "LM.Nsd"
        /** 与电脑端 internal/discovery 的 ServiceType 一致。 */
        const val SERVICE_TYPE = "_lanmate._tcp."
    }
}
