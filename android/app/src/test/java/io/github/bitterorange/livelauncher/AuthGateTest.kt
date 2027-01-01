package io.github.bitterorange.livelauncher

import io.github.bitterorange.livelauncher.network.AuthGate
import io.github.bitterorange.livelauncher.network.GateClosedException
import org.junit.Assert.assertEquals
import org.junit.Assert.assertThrows
import org.junit.Test

class AuthGateTest {
    private var time = 1_000L
    private val store = MemoryGateStore()
    private fun gate() = AuthGate(store, { time }, { 0 })

    @Test
    fun waitsLongerAfterEveryRejectedLogin() {
        val gate = gate()
        for (expected in listOf(60_000L, 120_000L, 300_000L, 300_000L)) {
            gate.check()
            gate.onUnauthorized()
            gate.onUnauthorized() // A parallel request of the same attempt.
            assertEquals(expected, gate.remainingMs())
            assertThrows(GateClosedException::class.java) { gate.check() }
            time += expected
        }
        gate.onAccepted()
        gate.onUnauthorized()
        assertEquals(60_000L, gate.remainingMs())
    }

    @Test
    fun lateSuccessDoesNotReopen() {
        val gate = gate()
        gate.onUnauthorized()
        gate.onAccepted()
        assertEquals(60_000L, gate.remainingMs())
    }

    @Test
    fun newCredentialsSkipARejectionButNotARateLimit() {
        val gate = gate()
        gate.onUnauthorized()
        gate.onCredentialsChanged()
        gate.check()
        gate.onRateLimited(42)
        gate.onCredentialsChanged()
        assertEquals(42_000L, gate.remainingMs())
        assertEquals(AuthGate.Reason.RATE_LIMITED, gate.closedReason())
    }

    @Test
    fun aLongerRejectionDoesNotHideARateLimit() {
        val gate = gate()
        gate.onUnauthorized()
        gate.onRateLimited(42)
        assertEquals(60_000L, gate.remainingMs())
        assertEquals(AuthGate.Reason.UNAUTHORIZED, gate.closedReason())
        assertEquals(42_000L, gate.limitedMs())
        assertEquals("over a restart", 42_000L, gate().limitedMs())
        gate.onCredentialsChanged()
        assertEquals(42_000L, gate.remainingMs())
        assertEquals(AuthGate.Reason.RATE_LIMITED, gate.closedReason())
        time += 42_000
        gate.check()
        assertEquals(0L, gate.limitedMs())
    }

    @Test
    fun boundsRetryAfter() {
        for ((header, expected) in listOf(null to 60_000L, 0L to 1_000L, -5L to 1_000L, 99_999L to 300_000L)) {
            store.state = null
            assertEquals(expected, gate().apply { onRateLimited(header) }.remainingMs())
        }
    }

    @Test
    fun survivesARestart() {
        gate().onUnauthorized()
        time += 10_000
        assertEquals(50_000L, gate().remainingMs())
    }
}
