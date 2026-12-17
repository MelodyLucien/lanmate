package dev.lanmate.app

import android.app.Application
import dev.lanmate.app.core.FdStreams
import dev.lanmate.app.platform.AndroidPtyStreams
import dev.lanmate.app.platform.Notifications

class LanMateApp : Application() {
    override fun onCreate() {
        super.onCreate()
        // slf4j 兜底：万一 META-INF/services 未被打包，用系统属性显式指定实现
        System.setProperty("slf4j.provider", "dev.lanmate.app.log.LogcatServiceProvider")
        Notifications.ensureChannels(this)
        FdStreams.opener = AndroidPtyStreams()
    }
}
