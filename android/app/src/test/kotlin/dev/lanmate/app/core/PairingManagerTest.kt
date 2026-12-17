package dev.lanmate.app.core

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

class PairingManagerTest {

    private class RecordingNotifier : PairingManager.Notifier {
        var started = 0
        var ended = 0
        var lastCode: String? = null
        override fun pairingStarted(code: String, deviceName: String, expiresAt: Long) {
            started++
            lastCode = code
        }

        override fun pairingEnded() {
            ended++
        }
    }

    /** 手动推进的时钟：初值随意，测试里按需走表。 */
    private class FakeClock {
        var now = 10_000L
        fun tick(ms: Long) {
            now += ms
        }
    }

    private fun manager(notifier: RecordingNotifier, clock: FakeClock): PairingManager =
        PairingManager(
            notifier = notifier,
            clock = { clock.now },
            codeGenerator = { "123456" },
        )

    @Test
    fun `发起配对后验证正确的码`() {
        val notifier = RecordingNotifier()
        val clock = FakeClock()
        val pairing = manager(notifier, clock)
        val session = Object()

        val challenge = pairing.beginChallenge(session, "lucien-laptop")
        assertTrue(challenge is PairingManager.Challenge.Issued)
        assertEquals("123456", (challenge as PairingManager.Challenge.Issued).code)
        assertEquals(1, notifier.started)

        val verdict = pairing.verify(session, " 123456 ") { }
        assertTrue(verdict is PairingManager.Verdict.Accepted)
        assertEquals(1, notifier.ended)
        assertNull(pairing.snapshot())
    }

    @Test
    fun `同一连接在有效期内重试沿用同一个码`() {
        val clock = FakeClock()
        val pairing = manager(RecordingNotifier(), clock)
        val session = Object()
        val first = pairing.beginChallenge(session, "a") as PairingManager.Challenge.Issued
        clock.tick(30_000)
        val second = pairing.beginChallenge(session, "a") as PairingManager.Challenge.Issued
        assertEquals(first.code, second.code)
        assertEquals(first.expiresAt, second.expiresAt)
    }

    @Test
    fun `第二个连接来了要等Busy`() {
        val pairing = manager(RecordingNotifier(), FakeClock())
        pairing.beginChallenge(Object(), "a")
        val verdict = pairing.beginChallenge(Object(), "b")
        assertTrue(verdict is PairingManager.Challenge.Busy)
    }

    @Test
    fun `过期后可以重新发起`() {
        val notifier = RecordingNotifier()
        val clock = FakeClock()
        val pairing = manager(notifier, clock)
        val session = Object()
        pairing.beginChallenge(session, "a")
        clock.tick(PairingManager.CODE_TTL_MS + 1)
        val again = pairing.beginChallenge(session, "a")
        assertTrue(again is PairingManager.Challenge.Issued)
        assertEquals(2, notifier.started)
    }

    @Test
    fun `验证时码已过期`() {
        val clock = FakeClock()
        val pairing = manager(RecordingNotifier(), clock)
        val session = Object()
        pairing.beginChallenge(session, "a")
        clock.tick(PairingManager.CODE_TTL_MS + 1)
        val verdict = pairing.verify(session, "123456") { }
        assertTrue(verdict is PairingManager.Verdict.Expired)
    }

    @Test
    fun `错的码不算数，别的连接也用不了`() {
        val pairing = manager(RecordingNotifier(), FakeClock())
        val session = Object()
        pairing.beginChallenge(session, "a")
        val verdict = pairing.verify(session, "000000") { }
        assertTrue(verdict is PairingManager.Verdict.Wrong)
        // 换一个连接来验证：没有对应的配对流程
        val other = pairing.verify(Object(), "123456") { }
        assertTrue(other is PairingManager.Verdict.NotStarted)
    }

    @Test
    fun `连续三次输错锁定五分钟`() {
        val notifier = RecordingNotifier()
        val clock = FakeClock()
        var lockUntil = 0L
        val pairing = PairingManager(
            notifier = notifier,
            clock = { clock.now },
            codeGenerator = { "123456" },
            onLockChanged = { lockUntil = it },
        )
        val session = Object()
        pairing.beginChallenge(session, "a")

        assertTrue(pairing.verify(session, "111111") {} is PairingManager.Verdict.Wrong)
        assertTrue(pairing.verify(session, "222222") {} is PairingManager.Verdict.Wrong)
        val third = pairing.verify(session, "333333") {}
        assertTrue(third is PairingManager.Verdict.Locked)
        assertTrue(lockUntil > clock.now)

        // 锁定期间重新发起与验证都被拒
        assertTrue(pairing.beginChallenge(session, "a") is PairingManager.Challenge.Locked)
        assertTrue(pairing.verify(session, "123456") {} is PairingManager.Verdict.Locked)

        // 五分钟后解锁，同一连接可以重新开始配对
        clock.tick(PairingManager.LOCK_MS + 1)
        val resumed = pairing.beginChallenge(session, "a")
        assertTrue(resumed is PairingManager.Challenge.Issued)
    }

    @Test
    fun `连接断开释放配对`() {
        val notifier = RecordingNotifier()
        val pairing = manager(notifier, FakeClock())
        val session = Object()
        pairing.beginChallenge(session, "a")
        pairing.abandon(session)
        assertEquals(1, notifier.ended)
        // 释放后别的连接可以发起
        assertTrue(pairing.beginChallenge(Object(), "b") is PairingManager.Challenge.Issued)
    }

    @Test
    fun `生成码是6位数字`() {
        repeat(50) {
            val code = TrustStore.generateCode()
            assertEquals(6, code.length)
            code.forEach { c -> assertTrue(c.isDigit()) }
        }
    }

    @Test
    fun `snapshot 展示当前状态`() {
        val clock = FakeClock()
        val pairing = manager(RecordingNotifier(), clock)
        pairing.beginChallenge(Object(), "work-laptop")
        val state = pairing.snapshot()
        assertNotNull(state)
        assertEquals("work-laptop", state!!.deviceName)
        assertEquals("123456", state.code)
        assertEquals(0L, state.lockedForMs)
        assertFalse(state.deviceName.isEmpty())
    }
}
