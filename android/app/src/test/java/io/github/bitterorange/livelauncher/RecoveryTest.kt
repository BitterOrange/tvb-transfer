package io.github.bitterorange.livelauncher

import android.view.KeyEvent
import io.github.bitterorange.livelauncher.network.AuthGate
import io.github.bitterorange.livelauncher.network.GateClosedException
import io.github.bitterorange.livelauncher.player.AudioPreference
import io.github.bitterorange.livelauncher.player.AudioTrack
import io.github.bitterorange.livelauncher.player.Failure
import io.github.bitterorange.livelauncher.player.PlaybackController
import io.github.bitterorange.livelauncher.player.RetrySchedule
import io.github.bitterorange.livelauncher.recovery.CrashGuard
import io.github.bitterorange.livelauncher.recovery.CrashHandler
import io.github.bitterorange.livelauncher.ui.HiddenSequence
import java.io.EOFException
import java.io.IOException
import java.net.UnknownHostException
import java.security.cert.CertPathValidatorException
import java.security.cert.CertificateNotYetValidException
import javax.net.ssl.SSLException
import javax.net.ssl.SSLHandshakeException
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

class RecoveryTest {
    private var time = 0L

    @Test
    fun retryDelaysGrowAndResetAfterStablePlayback() {
        val schedule = RetrySchedule { time }
        assertEquals(
            listOf(2_000L, 5_000L, 10_000L, 20_000L, 30_000L, 30_000L),
            List(6) { schedule.onFailure(Failure.NETWORK, 0) },
        )
        schedule.onStable()
        assertEquals(0L, schedule.onFailure(Failure.STALE_ASSET, 0))
        assertEquals(5_000L, schedule.onFailure(Failure.STALE_ASSET, 0))
        schedule.onStable()
        assertEquals(60_000L, schedule.onFailure(Failure.UNAUTHORIZED, 60_000))
        schedule.shorten(60_000)
        assertEquals("a network change must not skip the login wait", 60_000L, schedule.remainingMs)
    }

    @Test
    fun classifiesCauses() {
        fun handshake(cause: Throwable) = SSLHandshakeException("x").apply { initCause(cause) }
        assertEquals(Failure.CLOCK, Failure.of(IOException(handshake(CertificateNotYetValidException()))))
        val path = CertPathValidatorException("x", null, null, -1, CertPathValidatorException.BasicReason.NOT_YET_VALID)
        assertEquals(Failure.CLOCK, Failure.of(handshake(path)))
        assertEquals(Failure.TLS, Failure.of(SSLHandshakeException("alert")))
        assertEquals(Failure.NETWORK, Failure.of(handshake(EOFException())))
        assertEquals(Failure.NETWORK, Failure.of(SSLException("reset")))
        assertEquals(Failure.NETWORK, Failure.of(UnknownHostException()))
        assertEquals(Failure.UNAUTHORIZED, Failure.of(IOException(GateClosedException(AuthGate.Reason.UNAUTHORIZED))))
        assertEquals(Failure.RATE_LIMITED, Failure.of(GateClosedException(AuthGate.Reason.RATE_LIMITED)))
        assertEquals(Failure.OTHER, Failure.of(IllegalStateException()))
    }

    @Test
    fun crashNotesNeverContainMessages() {
        val error = IllegalStateException("https://tvb.example.com/?sig=secret", IOException("secret"))
        val note = CrashHandler.describe(error, "1.0") + PlaybackController.summarize(Failure.OTHER, error)
        assertFalse(note.contains("secret"))
        assertTrue(note.contains("IllegalStateException"))
    }

    @Test
    fun entersSafeModeAfterThreeUnfinishedStarts() {
        val store = MemoryCrashStore()
        repeat(3) {
            val process = CrashGuard(store)
            assertFalse(process.safeMode)
            process.markStarting()
            process.markStarting()
        }
        val safe = CrashGuard(store)
        assertTrue(safe.safeMode)
        assertEquals(60_000L, safe.safeModeDelayMs)
        safe.markStarting() // The automatic retry, which crashes again.
        assertFalse(safe.safeMode)
        assertEquals(120_000L, CrashGuard(store).safeModeDelayMs)
        safe.markFinished()
        assertFalse(CrashGuard(store).safeMode)
    }

    @Test
    fun findsTheChosenAudioTrackAfterReordering() {
        val a = AudioTrack("粤语", "yue", true, 0)
        val b = AudioTrack("普通话", "cmn", false, 1)
        val chosen = AudioPreference("普通话", "cmn", 1)
        assertEquals(b, chosen.resolve(listOf(a, b)))
        assertEquals("普通话", chosen.resolve(listOf(b.copy(index = 0), a.copy(index = 1)))?.label)
        assertNull("a single track needs no choice", chosen.resolve(listOf(a)))
        assertNull(chosen.resolve(listOf(a, AudioTrack("x", "en", false, 1))))
        val unnamed = List(2) { AudioTrack("", "", it == 0, it) }
        assertEquals(unnamed[1], AudioPreference("", "", 1).resolve(unnamed))
    }

    private val up = KeyEvent.KEYCODE_DPAD_UP
    private val down = KeyEvent.KEYCODE_DPAD_DOWN
    private val left = KeyEvent.KEYCODE_DPAD_LEFT
    private val right = KeyEvent.KEYCODE_DPAD_RIGHT
    private val ok = KeyEvent.KEYCODE_DPAD_CENTER
    private val code = listOf(up, up, down, down, left, right, left, right)

    private fun press(keys: List<Int>, gap: Long = 300): Boolean {
        val sequence = HiddenSequence { time }
        return keys.map { time += gap; sequence.onKeyDown(it) }.last()
    }

    @Test
    fun recognisesOnlyTheHiddenSequence() {
        assertTrue(press(code + ok))
        assertTrue("extra presses before it do not matter", press(listOf(left, up) + code + ok))
        assertFalse(press(code.dropLast(1) + ok))
        assertFalse(press(code + left + ok))
        assertFalse(press(code + ok + ok))
        assertFalse("too slow", press(code + ok, gap = 1_500))
        assertFalse(press(listOf(ok)))
    }
}
