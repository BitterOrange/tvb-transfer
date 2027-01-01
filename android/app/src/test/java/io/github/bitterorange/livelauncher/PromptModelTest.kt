package io.github.bitterorange.livelauncher

import io.github.bitterorange.livelauncher.player.Failure
import io.github.bitterorange.livelauncher.ui.Countdown
import io.github.bitterorange.livelauncher.ui.FailKind
import io.github.bitterorange.livelauncher.ui.Figure
import io.github.bitterorange.livelauncher.ui.LineStyle
import io.github.bitterorange.livelauncher.ui.Prompt
import io.github.bitterorange.livelauncher.ui.PromptModel
import io.github.bitterorange.livelauncher.ui.Scrim
import io.github.bitterorange.livelauncher.ui.Signal
import io.github.bitterorange.livelauncher.ui.Text
import io.github.bitterorange.livelauncher.ui.TextId
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

class PromptModelTest {
    private val model = PromptModel()
    private val connecting = Signal.Opening(buffering = false)
    private val buffering = Signal.Opening(buffering = true)
    private val moving = Signal.Playing(null)

    private fun network(seconds: Int) = Signal.Waiting(FailKind.NETWORK, seconds)
    private fun at(ms: Long, signal: Signal) = model.present(signal, ms)
    private fun fixed(id: TextId) = Text.Fixed(id)

    /** The picture is there and everything before it is forgotten. */
    private fun watching(ms: Long = 0) {
        at(ms, connecting)
        assertPicture(at(ms, moving))
    }

    private fun assertPicture(prompt: Prompt) =
        assertEquals(Prompt(null, Scrim.NONE, wait = prompt.wait, nextAtMs = prompt.nextAtMs), prompt)

    private fun assertScreen(prompt: Prompt, key: String, scrim: Scrim, figure: Figure, title: TextId?, line1: Text? = null, line2: TextId? = null) {
        assertEquals(key, prompt.key)
        assertEquals(scrim, prompt.scrim)
        assertEquals(figure, prompt.figure)
        assertEquals(title?.let(::fixed), prompt.title)
        assertEquals(line1, prompt.line1)
        assertEquals(line2?.let(::fixed), prompt.line2)
        assertEquals(figure == Figure.COUNT, prompt.countdown != null)
    }

    @Test
    fun theStartHasOneSentence() {
        val blank = at(0, Signal.Blank)
        assertScreen(blank, "S1", Scrim.SOLID, Figure.NONE, null)
        assertTrue(blank.cut)
        val starting = at(10, Signal.Starting)
        assertScreen(starting, "S2", Scrim.SOLID, Figure.LOOP, TextId.STARTING, fixed(TextId.NO_ACTION))
        assertTrue(starting.handoff)
        assertEquals(starting.copy(handoff = false), at(900, connecting))
        assertEquals(starting.copy(handoff = false), at(30_000, buffering))
        assertPicture(at(31_000, moving))
    }

    @Test
    fun onlyTheFirstStartTakesOverTheSplashScreen() {
        at(0, Signal.Starting)
        at(1_000, moving)
        assertScreen(at(2_000, Signal.Blank), "S1", Scrim.SOLID, Figure.NONE, null)
        assertFalse(at(3_000, Signal.Starting).handoff)
    }

    @Test
    fun aShortStallShowsOnlyTheLoader() {
        watching()
        val t = 10_000L
        val still = at(t, Signal.Playing(t))
        assertPicture(still)
        assertEquals(t + 1_500, still.nextAtMs)
        assertPicture(model.tick(t + 1_499))
        val loader = model.tick(t + 1_500)
        assertScreen(loader, "S6", Scrim.SOFT, Figure.LOOP, null)
        assertEquals(t + 4_000, loader.nextAtMs)
        val again = at(t + 2_900, moving)
        assertPicture(again)
        assertNull(again.nextAtMs)
    }

    @Test
    fun aLongStallSpeaksAtItsOwnTimeWhateverTheStatusIs() {
        for (status in listOf(3_200L, 4_800L)) {
            watching(status)
            val t = 20_000L
            at(t, Signal.Playing(t))
            val first = if (status < 4_000) at(t + status, buffering) else model.tick(t + 3_999)
            assertScreen(first, "S6", Scrim.SOFT, Figure.LOOP, null)
            val text = model.tick(t + 4_000)
            assertScreen(text, "S7", Scrim.TEXT, Figure.LOOP, TextId.BUFFERING)
            assertNull("a stall never hides the picture", text.nextAtMs)
            assertEquals(text, at(t + 4_800, buffering))
            assertEquals(text, model.tick(t + 300_000))
        }
    }

    @Test
    fun aReloadContinuesTheStall() {
        watching()
        at(1_000, Signal.Playing(1_000))
        model.tick(2_500)
        val later = at(3_000, Signal.Playing(3_000))
        assertScreen(later, "S6", Scrim.SOFT, Figure.LOOP, null)
        assertScreen(at(5_000, connecting), "S7", Scrim.TEXT, Figure.LOOP, TextId.BUFFERING)
    }

    @Test
    fun aStallThatWasNoticedLateSpeaksAtOnce() {
        watching()
        assertScreen(at(9_000, buffering), "S7", Scrim.TEXT, Figure.LOOP, TextId.BUFFERING)
        assertScreen(model.tick(9_001), "S7", Scrim.TEXT, Figure.LOOP, TextId.BUFFERING)
    }

    @Test
    fun aPictureThatStopsOnANewScreenIsNotHidden() {
        at(0, Signal.Blank)
        assertPicture(at(1_000, Signal.Playing(900)))
        assertEquals(Scrim.SOFT, model.tick(2_400).scrim)
    }

    @Test
    fun aFailureKeepsItsTitleThroughAllRetries() {
        watching()
        at(1_000, Signal.Playing(1_000))
        model.tick(5_000)
        val wait = at(6_000, network(2))
        assertScreen(wait, "S8", Scrim.TEXT, Figure.COUNT, TextId.NETWORK, Text.Retry(2), TextId.NO_ACTION)
        assertEquals(2, wait.countdown?.total)
        for (retry in listOf(at(8_000, connecting), at(8_500, buffering))) {
            assertScreen(retry, "S8", Scrim.TEXT, Figure.LOOP, TextId.NETWORK, null, TextId.NO_ACTION)
        }
        val next = at(9_500, network(5))
        assertEquals(Text.Retry(5), next.line1)
        assertEquals(wait.countdown!!.round + 1, next.countdown!!.round)
        assertEquals("one loader for the whole wait", wait.wait, next.wait)
        assertEquals(TextId.SERVER, (at(20_000, Signal.Waiting(FailKind.SERVER, 9)).title as Text.Fixed).id)
        assertPicture(at(30_000, moving))
        assertEquals("the failure is forgotten", "S7", at(31_000, connecting).key)
    }

    @Test
    fun bindingEndsWithOneSentence() {
        at(0, Signal.Blank)
        at(10, Signal.Starting)
        val binding = at(2_000, Signal.Binding)
        assertScreen(binding, "S11", Scrim.SOLID, Figure.NONE, null)
        assertTrue(binding.binding)
        val done = at(60_000, connecting)
        assertScreen(done, "S11ok", Scrim.SOLID, Figure.LOOP, TextId.BOUND)
        assertFalse(done.binding)
        assertEquals(done, at(61_000, buffering))
        assertEquals("long enough to be read", done, at(61_500, moving))
        assertEquals(63_000L, done.nextAtMs)
        assertEquals(done, model.tick(62_999))
        assertPicture(model.tick(63_000))
        at(70_000, Signal.Binding)
        assertPicture(at(80_000, moving))
    }

    @Test
    fun aBindingWhileTheOldPasswordPlaysIsReportedOnce() {
        for (next in listOf(moving, Signal.Playing(10_000), connecting)) {
            watching()
            model.bound(10_000)
            assertScreen(at(10_000, next), "S11ok", Scrim.TEXT, Figure.LOOP, TextId.BOUND)
            assertEquals(13_000L, at(11_000, moving).nextAtMs)
            assertPicture(model.tick(13_000))
            assertFalse("S11ok" == at(20_000, connecting).key)
        }
        watching()
        model.bound(10_000)
        assertNull("nothing changes before the first frame", at(13_000, connecting).nextAtMs)
        assertPicture(at(14_000, moving))
        // Trouble and standby replace the good news.
        for (next in listOf(network(5), Signal.Blank)) {
            watching()
            model.bound(10_000)
            at(10_000, moving)
            at(10_500, next)
            assertPicture(at(11_000, moving))
        }
    }

    @Test
    fun wakingUpSpeaksOnlyWhenItTakesLong() {
        at(0, Signal.Blank)
        val loader = at(1_000, connecting)
        assertScreen(loader, "S3", Scrim.SOLID, Figure.LOOP, null)
        assertEquals(2_600L, loader.nextAtMs)
        assertEquals(2_600L, at(1_800, buffering).nextAtMs)
        assertNull(model.tick(2_599).title)
        val text = model.tick(2_600)
        assertScreen(text, "S4", Scrim.SOLID, Figure.LOOP, TextId.BUFFERING)
        assertNull(text.nextAtMs)
        assertEquals("no second delay", fixed(TextId.CONNECTING), at(2_700, connecting).title)
        at(3_000, moving)
        at(4_000, Signal.Blank)
        assertNull("the next wait starts anew", at(5_000, connecting).title)
    }

    @Test
    fun aStillPictureGivesWayStepByStep() {
        watching()
        fun Prompt.step() = scrim to nextAtMs
        assertEquals(Scrim.TEXT to 70_000L, at(10_000, network(2)).step())
        assertEquals(Scrim.TEXT to 70_000L, at(12_000, connecting).step())
        assertEquals(Scrim.TEXT, model.tick(69_999).scrim)
        assertEquals(Scrim.FADE1 to 100_000L, model.tick(70_000).step())
        assertEquals(Scrim.FADE2 to 130_000L, at(100_000, network(30)).step())
        assertEquals(Scrim.SOLID to null, model.tick(130_000).step())
        // After playback has returned the next failure is a new one.
        at(140_000, moving)
        assertEquals(Scrim.TEXT, at(150_000, network(2)).scrim)
    }

    @Test
    fun theScrimNeverGetsLighterInsideAWait() {
        for (before in listOf(Signal.Blank, Signal.Starting, Signal.Binding, Signal.SafeMode)) {
            for (after in listOf(network(5), Signal.KeyTrouble)) {
                watching()
                at(1_000, before)
                assertEquals("$before $after", Scrim.SOLID, at(2_000, after).scrim)
            }
        }
    }

    @Test
    fun whatAPersonHasToFixShowsNoProgress() {
        for (kind in listOf(FailKind.ACCOUNT, FailKind.TLS, FailKind.CLOCK_LONG)) {
            watching()
            val wait = at(1_000, Signal.Waiting(kind, 30))
            assertScreen(wait, "S8", Scrim.TEXT, Figure.QUIET, kind.title, Text.Retry(30))
            assertScreen(at(31_000, connecting), "S8", Scrim.TEXT, Figure.QUIET, kind.title)
        }
    }

    @Test
    fun everyFailureHasAKind() {
        val expected = mapOf(
            Failure.NETWORK to FailKind.NETWORK,
            Failure.SERVER to FailKind.SERVER,
            Failure.UNAUTHORIZED to FailKind.ACCOUNT,
            Failure.RATE_LIMITED to FailKind.BUSY,
            Failure.CLOCK to FailKind.CLOCK,
            Failure.TLS to FailKind.TLS,
        )
        for (failure in Failure.entries) {
            assertEquals(expected[failure] ?: FailKind.STALLED, FailKind.of(failure, 600_000))
        }
        assertEquals(FailKind.CLOCK_LONG, FailKind.of(Failure.CLOCK, 600_001))
        assertEquals(
            setOf(FailKind.ACCOUNT, FailKind.TLS, FailKind.CLOCK_LONG),
            FailKind.entries.filter { it.person }.toSet(),
        )
    }

    @Test
    fun aCountdownKnowsItsTotalOnlyIfItWasSeenFromTheStart() {
        at(0, Signal.Blank)
        assertEquals(Countdown(7, null, 1), at(100, network(7)).countdown)
        assertEquals(Countdown(6, null, 1), at(1_100, network(6)).countdown)
        assertEquals(Countdown(6, null, 1), model.tick(1_500).countdown)
        at(7_000, connecting)
        assertEquals(Countdown(10, 10, 2), at(8_000, network(10)).countdown)
        assertEquals("a skipped second", Countdown(8, 10, 2), at(9_900, network(8)).countdown)
        assertEquals("the wait got longer", Countdown(40, 40, 3), at(10_900, network(40)).countdown)
    }

    @Test
    fun aVeryLongFailureDimsAndMovesOnlyWithAnotherChange() {
        watching()
        fun Prompt.place() = late to shift
        at(0, network(30))
        at(599_000, connecting)
        assertEquals(false to 0, at(599_500, network(30)).place())
        assertEquals(false to 0, model.tick(610_000).place())
        assertEquals(false to 0, at(620_000, network(5)).place())
        assertEquals(true to 1, at(625_000, connecting).place())
        assertEquals(true to 1, model.tick(1_200_000).place())
        assertEquals(true to 2, at(1_201_000, network(30)).place())
        assertEquals(false to 0, at(1_210_000, moving).place())
        assertEquals(false to 0, at(1_220_000, network(2)).place())
    }

    @Test
    fun aSilentKeystoreFollowsItsOwnClock() {
        watching()
        val start = at(5_000, Signal.KeyTrouble)
        assertScreen(start, "S10", Scrim.TEXT, Figure.QUIET, TextId.KEYSTORE, fixed(TextId.KEYSTORE_HELP_1), TextId.KEYSTORE_HELP_2)
        assertEquals(LineStyle.HINT, start.line2Style)
        assertEquals(65_000L, start.nextAtMs)
        val solid = model.tick(125_000)
        assertEquals(Scrim.SOLID, solid.scrim)
        assertEquals(605_000L, solid.nextAtMs)
        assertFalse(model.tick(604_999).late)
        val late = model.tick(605_000)
        assertTrue(late.late)
        assertEquals(1, late.shift)
        assertEquals(1_205_000L, late.nextAtMs)
        assertEquals(2, at(1_205_000, Signal.KeyTrouble).shift)
        val opening = at(1_206_000, connecting)
        assertEquals("no delay after a sentence", fixed(TextId.CONNECTING), opening.title)
        assertFalse(opening.late)
    }

    @Test
    fun safeModeNeverChanges() {
        at(0, Signal.Blank)
        val safe = at(1_000, Signal.SafeMode)
        assertScreen(safe, "S9", Scrim.SOLID, Figure.DOT, TextId.SAFE_MODE, fixed(TextId.NO_ACTION))
        assertNull(safe.nextAtMs)
        assertEquals(safe, model.tick(3_600_000))
        val starting = at(3_601_000, Signal.Starting)
        assertEquals("S2", starting.key)
        assertFalse(starting.handoff)
    }

    @Test
    fun aNewWaitIsCountedOnce() {
        assertEquals(1, at(0, Signal.Starting).wait)
        assertEquals(1, at(1_000, network(2)).wait)
        assertEquals(1, at(2_000, Signal.Waiting(FailKind.ACCOUNT, 60)).wait)
        assertEquals(1, at(3_000, Signal.Starting).wait)
        at(4_000, moving)
        at(5_000, Signal.Playing(5_000))
        assertEquals(1, model.tick(6_000).wait)
        assertEquals(2, model.tick(6_500).wait)
    }
}
