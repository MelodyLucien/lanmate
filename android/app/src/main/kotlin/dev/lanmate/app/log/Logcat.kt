package dev.lanmate.app.log

import android.util.Log
import org.slf4j.ILoggerFactory
import org.slf4j.Logger
import org.slf4j.Marker
import org.slf4j.helpers.BasicMarkerFactory
import org.slf4j.helpers.MessageFormatter
import org.slf4j.spi.MDCAdapter
import org.slf4j.spi.SLF4JServiceProvider
import java.util.Deque
import java.util.concurrent.ConcurrentHashMap

/**
 * 把 MINA 使用的 slf4j 日志路由到 logcat（tag 前缀 LM.），省掉一个第三方日志实现。
 * 通过 META-INF/services 注册；JVM 单测环境里若本类被选中，android.util.Log 的桩
 * （unitTests.isReturnDefaultValues=true）会静默返回 0，不会崩溃。
 */
class LogcatServiceProvider : SLF4JServiceProvider {
    private val loggerFactory = LogcatLoggerFactory()
    private val markerFactory = BasicMarkerFactory()
    private val mdcAdapter = NopMdcAdapter()

    override fun getLoggerFactory(): ILoggerFactory = loggerFactory
    override fun getMarkerFactory() = markerFactory
    override fun getMDCAdapter(): MDCAdapter = mdcAdapter
    override fun getRequestedApiVersion() = "2.0.99"
    override fun initialize() {}
}

class LogcatLoggerFactory : ILoggerFactory {
    private val loggers = ConcurrentHashMap<String, LogcatLogger>()

    override fun getLogger(name: String): LogcatLogger =
        loggers.getOrPut(name) { LogcatLogger(name) }
}

/** logcat 的 tag 有长度限制，只留最后一段类名。 */
private fun shortTag(name: String): String {
    val tail = name.substringAfterLast('.')
    return if (tail.length > MAX_TAG) tail.take(MAX_TAG) else tail
}

private const val MAX_TAG = 40

class LogcatLogger(name: String) : Logger {
    private val tag = shortTag(name)

    private fun render(format: String, args: Array<out Any?>): String =
        MessageFormatter.arrayFormat(format, args).message

    private fun renderWith(t: Throwable?, format: String, args: Array<out Any?>): String {
        val text = render(format, args)
        return if (t == null) text else text + "\n" + Log.getStackTraceString(t)
    }

    // ---- 名称 ----
    override fun getName() = tag

    // ---- trace：logcat 没有对应级别，全部关掉 ----
    override fun isTraceEnabled() = false
    override fun trace(msg: String) {}
    override fun trace(format: String, arg: Any?) {}
    override fun trace(format: String, arg1: Any?, arg2: Any?) {}
    override fun trace(format: String, vararg args: Any?) {}
    override fun trace(msg: String, t: Throwable?) {}
    override fun isTraceEnabled(marker: Marker?) = false
    override fun trace(marker: Marker?, msg: String) {}
    override fun trace(marker: Marker?, format: String, arg: Any?) {}
    override fun trace(marker: Marker?, format: String, arg1: Any?, arg2: Any?) {}
    override fun trace(marker: Marker?, format: String, vararg args: Any?) {}
    override fun trace(marker: Marker?, msg: String, t: Throwable?) {}

    // ---- debug ----
    override fun isDebugEnabled() = true
    override fun debug(msg: String) {
        Log.d(tag, msg)
    }

    override fun debug(format: String, arg: Any?) {
        Log.d(tag, render(format, arrayOf(arg)))
    }

    override fun debug(format: String, arg1: Any?, arg2: Any?) {
        Log.d(tag, render(format, arrayOf(arg1, arg2)))
    }

    override fun debug(format: String, vararg args: Any?) {
        Log.d(tag, render(format, args))
    }

    override fun debug(msg: String, t: Throwable?) {
        Log.d(tag, msg, t)
    }

    override fun isDebugEnabled(marker: Marker?) = isDebugEnabled()
    override fun debug(marker: Marker?, msg: String) = debug(msg)
    override fun debug(marker: Marker?, format: String, arg: Any?) = debug(format, arg)
    override fun debug(marker: Marker?, format: String, arg1: Any?, arg2: Any?) = debug(format, arg1, arg2)
    override fun debug(marker: Marker?, format: String, vararg args: Any?) = debug(format, *args)
    override fun debug(marker: Marker?, msg: String, t: Throwable?) = debug(msg, t)

    // ---- info ----
    override fun isInfoEnabled() = true
    override fun info(msg: String) {
        Log.i(tag, msg)
    }

    override fun info(format: String, arg: Any?) {
        Log.i(tag, render(format, arrayOf(arg)))
    }

    override fun info(format: String, arg1: Any?, arg2: Any?) {
        Log.i(tag, render(format, arrayOf(arg1, arg2)))
    }

    override fun info(format: String, vararg args: Any?) {
        Log.i(tag, render(format, args))
    }

    override fun info(msg: String, t: Throwable?) {
        Log.i(tag, msg, t)
    }

    override fun isInfoEnabled(marker: Marker?) = isInfoEnabled()
    override fun info(marker: Marker?, msg: String) = info(msg)
    override fun info(marker: Marker?, format: String, arg: Any?) = info(format, arg)
    override fun info(marker: Marker?, format: String, arg1: Any?, arg2: Any?) = info(format, arg1, arg2)
    override fun info(marker: Marker?, format: String, vararg args: Any?) = info(format, *args)
    override fun info(marker: Marker?, msg: String, t: Throwable?) = info(msg, t)

    // ---- warn ----
    override fun isWarnEnabled() = true
    override fun warn(msg: String) {
        Log.w(tag, msg)
    }

    override fun warn(format: String, arg: Any?) {
        Log.w(tag, render(format, arrayOf(arg)))
    }

    override fun warn(format: String, arg1: Any?, arg2: Any?) {
        Log.w(tag, render(format, arrayOf(arg1, arg2)))
    }

    override fun warn(format: String, vararg args: Any?) {
        Log.w(tag, render(format, args))
    }

    override fun warn(msg: String, t: Throwable?) {
        Log.w(tag, msg, t)
    }

    override fun isWarnEnabled(marker: Marker?) = isWarnEnabled()
    override fun warn(marker: Marker?, msg: String) = warn(msg)
    override fun warn(marker: Marker?, format: String, arg: Any?) = warn(format, arg)
    override fun warn(marker: Marker?, format: String, arg1: Any?, arg2: Any?) = warn(format, arg1, arg2)
    override fun warn(marker: Marker?, format: String, vararg args: Any?) = warn(format, *args)
    override fun warn(marker: Marker?, msg: String, t: Throwable?) = warn(msg, t)

    // ---- error ----
    override fun isErrorEnabled() = true
    override fun error(msg: String) {
        Log.e(tag, msg)
    }

    override fun error(format: String, arg: Any?) {
        Log.e(tag, render(format, arrayOf(arg)))
    }

    override fun error(format: String, arg1: Any?, arg2: Any?) {
        Log.e(tag, render(format, arrayOf(arg1, arg2)))
    }

    override fun error(format: String, vararg args: Any?) {
        Log.e(tag, render(format, args))
    }

    override fun error(msg: String, t: Throwable?) {
        Log.e(tag, msg, t)
    }

    override fun isErrorEnabled(marker: Marker?) = isErrorEnabled()
    override fun error(marker: Marker?, msg: String) = error(msg)
    override fun error(marker: Marker?, format: String, arg: Any?) = error(format, arg)
    override fun error(marker: Marker?, format: String, arg1: Any?, arg2: Any?) = error(format, arg1, arg2)
    override fun error(marker: Marker?, format: String, vararg args: Any?) = error(format, *args)
    override fun error(marker: Marker?, msg: String, t: Throwable?) = error(msg, t)
}

/** MINA 不用 MDC；给一个什么都不做的实现。 */
private class NopMdcAdapter : MDCAdapter {
    override fun put(key: String?, value: String?) {}
    override fun get(key: String?): String? = null
    override fun remove(key: String?) {}
    override fun clear() {}
    override fun getCopyOfContextMap(): MutableMap<String, String>? = null
    override fun setContextMap(contextMap: MutableMap<String, String>?) {}
    override fun pushByKey(key: String?, value: String?) {}
    override fun popByKey(key: String?): String? = null
    override fun getCopyOfDequeByKey(key: String?): Deque<String>? = null
    override fun clearDequeByKey(key: String?) {}
}
