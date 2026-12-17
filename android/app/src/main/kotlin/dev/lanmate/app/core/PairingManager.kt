package dev.lanmate.app.core

import java.util.concurrent.Executors
import java.util.concurrent.ScheduledExecutorService
import java.util.concurrent.TimeUnit

/**
 * 配对码流程的状态机（与 SSH 库解耦，便于单测）。
 *
 * 规则：
 *  - 电脑请求配对时生成 6 位数字码，60 秒内有效，同一时间只进行一个配对；
 *  - 同一个连接在有效期内重试沿用同一个码（方便标准 ssh 客户端重试）；
 *  - 连续 3 次输错锁定 5 分钟；锁定状态由平台层持久化，重启 App 也不能绕过。
 */
class PairingManager(
    private val notifier: Notifier,
    private val clock: () -> Long = System::currentTimeMillis,
    private val codeTtlMs: Long = CODE_TTL_MS,
    private val lockMs: Long = LOCK_MS,
    private val codeGenerator: () -> String = TrustStore::generateCode,
    initialLockUntil: Long = 0L,
    private val onLockChanged: (Long) -> Unit = {},
) {
    interface Notifier {
        /** 在手机上展示配对码。 */
        fun pairingStarted(code: String, deviceName: String, expiresAt: Long)

        /** 配对结束（成功、过期、取消或锁定），收起配对码。 */
        fun pairingEnded()
    }

    sealed class Challenge {
        class Issued(val code: String, val expiresAt: Long, val deviceName: String) : Challenge()
        object Busy : Challenge()
        class Locked(val remainingMs: Long) : Challenge()
    }

    sealed class Verdict {
        object Accepted : Verdict()
        class Wrong(val attemptsLeft: Int) : Verdict()
        object Expired : Verdict()
        object NotStarted : Verdict()
        class Locked(val remainingMs: Long) : Verdict()
    }

    class State internal constructor(
        val deviceName: String,
        val code: String,
        val expiresAt: Long,
        /** 锁定剩余毫秒，0 表示未锁定。 */
        val lockedForMs: Long,
    )

    private class Pending(val session: Any, val deviceName: String, val code: String, var expiresAt: Long)

    private var pending: Pending? = null
    private var failures = 0
    private var lastFailureAt = 0L
    private var lockUntil = initialLockUntil
    private val timer: ScheduledExecutorService = Executors.newSingleThreadScheduledExecutor { runnable ->
        Thread(runnable, "lanmate-pairing-timer").apply { isDaemon = true }
    }
    private var expiryTicket = 0

    /** 当前状态快照，供界面展示。 */
    @Synchronized
    fun snapshot(): State? {
        val p = pending ?: return null
        val now = clock()
        return State(p.deviceName, p.code, p.expiresAt, lockRemainingMs(now))
    }

    @Synchronized
    fun lockRemainingMs(): Long = lockRemainingMs(clock())

    private fun lockRemainingMs(now: Long): Long {
        val remaining = lockUntil - now
        if (remaining <= 0L) {
            lockUntil = 0L
            return 0L
        }
        return remaining
    }

    /**
     * 电脑发起配对。返回 [Challenge.Issued] 表示手机端已开始显示配对码。
     *
     * @param sessionKey 用来区分“是不是同一个连接”的键（SSH 会话对象）。
     */
    @Synchronized
    fun beginChallenge(sessionKey: Any, deviceName: String): Challenge {
        val now = clock()
        lockRemainingMs(now).takeIf { it > 0L }?.let { return Challenge.Locked(it) }

        val current = pending
        if (current != null) {
            if (now >= current.expiresAt) {
                clearLocked()
            } else if (current.session === sessionKey) {
                return Challenge.Issued(current.code, current.expiresAt, current.deviceName)
            } else {
                return Challenge.Busy
            }
        }

        val name = TrustStore.sanitizeName(deviceName)
        val code = codeGenerator()
        val expiresAt = now + codeTtlMs
        pending = Pending(sessionKey, name, code, expiresAt)
        notifier.pairingStarted(code, name, expiresAt)
        scheduleExpiry(expiresAt)
        return Challenge.Issued(code, expiresAt, name)
    }

    /**
     * 校验电脑提交的配对码。正确时先回调 [onAccepted]（由调用方登记信任），再结束本次配对。
     */
    @Synchronized
    fun verify(sessionKey: Any, code: String, onAccepted: () -> Unit): Verdict {
        val now = clock()
        lockRemainingMs(now).takeIf { it > 0L }?.let { return Verdict.Locked(it) }

        val current = pending
        if (current == null || current.session !== sessionKey) {
            return Verdict.NotStarted
        }
        if (now >= current.expiresAt) {
            clearLocked()
            return Verdict.Expired
        }
        if (code.trim() != current.code) {
            if (now - lastFailureAt > lockMs) {
                failures = 0
            }
            failures++
            lastFailureAt = now
            if (failures >= MAX_FAILURES) {
                lockUntil = now + lockMs
                failures = 0
                onLockChanged(lockUntil)
                clearLocked()
                return Verdict.Locked(lockMs)
            }
            return Verdict.Wrong(MAX_FAILURES - failures)
        }

        onAccepted()
        failures = 0
        clearLocked()
        return Verdict.Accepted
    }

    /** 连接断开：如果它正占着配对流程，就结束。 */
    @Synchronized
    fun abandon(sessionKey: Any) {
        if (pending?.session === sessionKey) {
            clearLocked()
        }
    }

    /** 用户在界面上取消。 */
    @Synchronized
    fun cancel() = clearLocked()

    private fun clearLocked() {
        expiryTicket++
        if (pending != null) {
            pending = null
            notifier.pairingEnded()
        }
    }

    private fun scheduleExpiry(expiresAt: Long) {
        val ticket = ++expiryTicket
        val delay = (expiresAt - clock()).coerceAtLeast(0L)
        timer.schedule({ synchronized(this) { if (expiryTicket == ticket) clearLocked() } }, delay, TimeUnit.MILLISECONDS)
    }

    companion object {
        const val CODE_TTL_MS = 60_000L
        const val MAX_FAILURES = 3
        const val LOCK_MS = 5 * 60_000L
    }
}
