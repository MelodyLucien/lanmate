package dev.lanmate.app.platform

import android.content.ClipboardManager
import android.content.Context
import android.view.accessibility.AccessibilityEvent
import android.view.accessibility.AccessibilityManager
import android.accessibilityservice.AccessibilityService
import android.content.ComponentName
import android.provider.Settings
import android.util.Log
import dev.lanmate.app.service.ServiceState

/**
 * 无障碍服务：注册剪贴板监听（Android 10+ 后台读剪贴板的绕行方案，KDE Connect 同款）。
 *
 * 服务被系统启用后，本应用（同一 uid）就获得读取剪贴板的资格；PhoneClipboardHub
 * 的“读回校验”与“手机剪贴板变化推送”都依赖它。
 */
class ClipboardAccessibilityService : AccessibilityService() {

    private var listener: ClipboardManager.OnPrimaryClipChangedListener? = null

    override fun onServiceConnected() {
        super.onServiceConnected()
        ServiceState.accessibilityConnected = true
        registerListener()
    }

    private fun registerListener() {
        if (listener != null) {
            return
        }
        val manager = getSystemService(Context.CLIPBOARD_SERVICE) as ClipboardManager
        val l = ClipboardManager.OnPrimaryClipChangedListener {
            onClipboardChanged(manager)
        }
        manager.addPrimaryClipChangedListener(l)
        listener = l
        Log.i(TAG, "剪贴板监听已启用")
        ServiceState.log("无障碍剪贴板同步已启用")
    }

    private fun onClipboardChanged(manager: ClipboardManager) {
        val hub = ServiceState.hub ?: return
        val clip = try {
            manager.primaryClip
        } catch (e: Exception) {
            Log.d(TAG, "读取剪贴板被拒: $e")
            return
        } ?: return
        if (clip.itemCount == 0) {
            return
        }
        val text = clip.getItemAt(0).coerceToText(this)?.toString() ?: return
        if (text.isEmpty() || hub.shouldSuppressEcho(text)) {
            return
        }
        hub.sendClipboard(text)
        ServiceState.log("已把手机剪贴板推送给电脑：${preview(text)}")
    }

    override fun onUnbind(intent: android.content.Intent?): Boolean {
        listener?.let { l ->
            val manager = getSystemService(Context.CLIPBOARD_SERVICE) as ClipboardManager
            manager.removePrimaryClipChangedListener(l)
        }
        listener = null
        ServiceState.accessibilityConnected = false
        return super.onUnbind(intent)
    }

    override fun onAccessibilityEvent(event: AccessibilityEvent?) {}
    override fun onInterrupt() {}

    companion object {
        private const val TAG = "LM.ClipA11y"

        private fun preview(text: String): String {
            val oneLine = text.replace('\n', ' ').trim()
            return if (oneLine.length > 40) oneLine.take(40) + "…" else oneLine
        }

        /** 本应用的无障碍服务是否已被用户启用。 */
        fun isEnabled(context: Context): Boolean {
            val expected = ComponentName(context, ClipboardAccessibilityService::class.java).flattenToString()
            val enabled = Settings.Secure.getString(
                context.contentResolver,
                Settings.Secure.ENABLED_ACCESSIBILITY_SERVICES,
            ) ?: return false
            return enabled.split(':').any { it.equals(expected, ignoreCase = true) }
        }
    }
}
