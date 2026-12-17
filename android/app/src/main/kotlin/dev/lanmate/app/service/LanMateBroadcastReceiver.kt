package dev.lanmate.app.service

import android.content.BroadcastReceiver
import android.content.Context
import android.content.Intent

/**
 * 通知上的手势动作（划掉配对通知 = 取消配对）。转发给前台服务处理；
 * 用显式 intent，接收器不导出。
 */
class LanMateBroadcastReceiver : BroadcastReceiver() {
    override fun onReceive(context: Context, intent: Intent) {
        when (intent.action) {
            ACTION_CANCEL_PAIRING -> context.startService(
                Intent(context, LanMateService::class.java)
                    .setAction(LanMateService.ACTION_CANCEL_PAIRING),
            )
            // 划掉剪贴板通知即视为忽略，清除待写入内容
            ACTION_DISMISS_CLIPBOARD -> ServiceState.hub?.discardPending()
        }
    }

    companion object {
        const val ACTION_CANCEL_PAIRING = "dev.lanmate.app.action.CANCEL_PAIRING"
        const val ACTION_DISMISS_CLIPBOARD = "dev.lanmate.app.action.DISMISS_CLIPBOARD"
    }
}
