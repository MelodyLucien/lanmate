package dev.lanmate.app.platform

import android.app.Notification
import android.app.NotificationChannel
import android.app.NotificationManager
import android.app.PendingIntent
import android.content.Context
import android.content.Intent
import androidx.core.app.NotificationCompat
import dev.lanmate.app.service.LanMateBroadcastReceiver
import dev.lanmate.app.service.LanMateService
import dev.lanmate.app.ui.MainActivity

/** 三个通知渠道：常驻服务（静默）、配对码（高优先级）、剪贴板（高优先级、锁屏不露内容）。 */
object Notifications {
    const val CHANNEL_SERVICE = "lanmate.service"
    const val CHANNEL_PAIRING = "lanmate.pairing"
    const val CHANNEL_CLIPBOARD = "lanmate.clipboard"

    const val ID_SERVICE = 1
    const val ID_PAIRING = 2
    const val ID_CLIPBOARD = 3

    fun ensureChannels(context: Context) {
        val manager = context.getSystemService(Context.NOTIFICATION_SERVICE) as NotificationManager
        val service = NotificationChannel(
            CHANNEL_SERVICE,
            "LanMate 服务",
            NotificationManager.IMPORTANCE_LOW, // 静默，不打扰
        ).apply {
            description = "后台常驻服务的通知"
            setShowBadge(false)
        }
        val pairing = NotificationChannel(
            CHANNEL_PAIRING,
            "配对请求",
            NotificationManager.IMPORTANCE_HIGH,
        ).apply {
            description = "有电脑请求配对时显示 6 位配对码"
        }
        val clipboard = NotificationChannel(
            CHANNEL_CLIPBOARD,
            "剪贴板",
            NotificationManager.IMPORTANCE_HIGH,
        ).apply {
            description = "收到电脑发来的剪贴板内容时提醒"
            lockscreenVisibility = Notification.VISIBILITY_SECRET // 锁屏上不显示内容
        }
        manager.createNotificationChannels(listOf(service, pairing, clipboard))
    }

    fun service(context: Context, text: String): Notification {
        val content = PendingIntent.getActivity(
            context, 0,
            Intent(context, MainActivity::class.java)
                .addFlags(Intent.FLAG_ACTIVITY_NEW_TASK or Intent.FLAG_ACTIVITY_SINGLE_TOP),
            PendingIntent.FLAG_IMMUTABLE or PendingIntent.FLAG_UPDATE_CURRENT,
        )
        return NotificationCompat.Builder(context, CHANNEL_SERVICE)
            .setSmallIcon(dev.lanmate.app.R.drawable.ic_stat)
            .setContentTitle("LanMate 运行中")
            .setContentText(text)
            .setStyle(NotificationCompat.BigTextStyle().bigText(text))
            .setOngoing(true)
            .setPriority(NotificationCompat.PRIORITY_MIN)
            .setContentIntent(content)
            .setCategory(NotificationCompat.CATEGORY_SERVICE)
            .build()
    }

    /** 配对码通知：文字内容只有配对码本身（规格 NFR-5 允许）。 */
    fun pairing(context: Context, code: String, computerName: String): Notification {
        val cancel = PendingIntent.getService(
            context, 1,
            Intent(context, LanMateService::class.java).setAction(LanMateService.ACTION_CANCEL_PAIRING),
            PendingIntent.FLAG_IMMUTABLE or PendingIntent.FLAG_UPDATE_CURRENT,
        )
        return NotificationCompat.Builder(context, CHANNEL_PAIRING)
            .setSmallIcon(dev.lanmate.app.R.drawable.ic_stat)
            .setContentTitle("「$computerName」请求配对")
            .setContentText("配对码 $code（60 秒内有效）")
            .setStyle(NotificationCompat.BigTextStyle()
                .bigText("电脑「$computerName」正在请求配对。\n在电脑端输入配对码：$code"))
            .setPriority(NotificationCompat.PRIORITY_MAX)
            .setCategory(NotificationCompat.CATEGORY_STOPWATCH) // 会显示数字样式的紧急提示
            .setAutoCancel(true)
            .setContentIntent(openApp(context))
            .setDeleteIntent(deleteBroadcast(context, LanMateBroadcastReceiver.ACTION_CANCEL_PAIRING))
            .build()
    }

    /** 收到电脑剪贴板：点击后由前台 Activity 写入（通知本体不显示完整内容）。 */
    fun clipboard(context: Context, preview: String): Notification {
        val write = PendingIntent.getActivity(
            context, 2,
            Intent(context, MainActivity::class.java)
                .addFlags(Intent.FLAG_ACTIVITY_NEW_TASK or Intent.FLAG_ACTIVITY_SINGLE_TOP)
                .putExtra(MainActivity.EXTRA_WRITE_CLIPBOARD, true),
            PendingIntent.FLAG_IMMUTABLE or PendingIntent.FLAG_UPDATE_CURRENT,
        )
        return NotificationCompat.Builder(context, CHANNEL_CLIPBOARD)
            .setSmallIcon(dev.lanmate.app.R.drawable.ic_stat)
            .setContentTitle("收到剪贴板内容")
            .setContentText(preview)
            .setStyle(NotificationCompat.BigTextStyle().bigText("来自电脑：\n$preview"))
            .setPriority(NotificationCompat.PRIORITY_HIGH)
            .setVisibility(NotificationCompat.VISIBILITY_SECRET)
            .setAutoCancel(true)
            .setContentIntent(write)
            .setDeleteIntent(deleteBroadcast(context, LanMateBroadcastReceiver.ACTION_DISMISS_CLIPBOARD))
            .build()
    }

    fun cancel(context: Context, id: Int) {
        val manager = context.getSystemService(Context.NOTIFICATION_SERVICE) as NotificationManager
        manager.cancel(id)
    }

    private fun openApp(context: Context): PendingIntent = PendingIntent.getActivity(
        context, 0,
        Intent(context, MainActivity::class.java)
            .addFlags(Intent.FLAG_ACTIVITY_NEW_TASK or Intent.FLAG_ACTIVITY_SINGLE_TOP),
        PendingIntent.FLAG_IMMUTABLE or PendingIntent.FLAG_UPDATE_CURRENT,
    )

    private fun deleteBroadcast(context: Context, action: String): PendingIntent =
        PendingIntent.getBroadcast(
            context, action.hashCode(),
            Intent(context, LanMateBroadcastReceiver::class.java).setAction(action),
            PendingIntent.FLAG_IMMUTABLE or PendingIntent.FLAG_UPDATE_CURRENT,
        )
}
