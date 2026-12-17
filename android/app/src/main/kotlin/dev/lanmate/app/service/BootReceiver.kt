package dev.lanmate.app.service

import android.content.BroadcastReceiver
import android.content.Context
import android.content.Intent
import android.util.Log

/** 开机自启：把前台服务拉起来（connectedDevice 类型的前台服务允许从 BOOT_COMPLETED 启动）。 */
class BootReceiver : BroadcastReceiver() {
    override fun onReceive(context: Context, intent: Intent) {
        if (intent.action == Intent.ACTION_BOOT_COMPLETED) {
            Log.i("LM.Boot", "开机自启 LanMate 服务")
            context.startForegroundService(LanMateService.startIntent(context))
        }
    }
}
