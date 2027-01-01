package io.github.bitterorange.livelauncher

import android.app.Activity
import android.graphics.Rect
import android.os.Looper
import android.view.View
import android.view.ViewGroup
import android.widget.TextView
import androidx.core.view.isVisible
import androidx.core.widget.doAfterTextChanged
import io.github.bitterorange.livelauncher.ui.BindingScreen
import io.github.bitterorange.livelauncher.ui.Copy
import io.github.bitterorange.livelauncher.ui.FailKind
import io.github.bitterorange.livelauncher.ui.PromptLayer
import io.github.bitterorange.livelauncher.ui.PromptModel
import io.github.bitterorange.livelauncher.ui.Signal
import io.github.bitterorange.livelauncher.ui.figure.DotView
import io.github.bitterorange.livelauncher.ui.figure.Loader
import io.github.bitterorange.livelauncher.ui.figure.LoaderChoice
import io.github.bitterorange.livelauncher.ui.figure.LoaderView
import java.time.Duration
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.Robolectric
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.Shadows.shadowOf
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import org.robolectric.shadows.ShadowChoreographer

/** The layer together with its model, on a picture of 1920 × 1080. */
@RunWith(RobolectricTestRunner::class)
@Config(qualifiers = "w960dp-h540dp-land-xhdpi")
@GraphicsMode(GraphicsMode.Mode.NATIVE)
class PromptLayerTest {
    private val app get() = RuntimeEnvironment.getApplication() as TestApp
    private val playing = Signal.Playing(null)
    private val connecting = Signal.Opening(buffering = false)
    private fun waiting(seconds: Int, kind: FailKind = FailKind.NETWORK) = Signal.Waiting(kind, seconds)
    private fun pass(ms: Long) = repeat((ms / 10).toInt()) {
        shadowOf(Looper.getMainLooper()).idleFor(Duration.ofMillis(10))
    }

    /** Otherwise every frame moves the clock on by itself, and a change is over as soon as it starts. */
    @Before
    fun oneFrameAtATime() {
        ShadowChoreographer.setPaused(true)
        ShadowChoreographer.setFrameDelay(Duration.ofMillis(10))
    }

    private inner class Screen(private val animated: Boolean, private val elder: Boolean = false) {
        private val activity = Robolectric.buildActivity(Activity::class.java)
            .also { it.get().setContentView(R.layout.activity_main) }.setup().get()
        private val copy = Copy(activity.resources) { elder }
        private val model = PromptModel()
        var choice = LoaderChoice.ORBIT
        var now = 0L
        val layer = PromptLayer(view(R.id.root), copy, { choice }, { animated })
        val binding = BindingScreen(view(R.id.binding), copy) { animated }
        val scrim = view<View>(R.id.prompt_scrim)
        val content = view<View>(R.id.message)
        val title = view<TextView>(R.id.message_title)
        val detail1 = view<TextView>(R.id.message_detail)
        val detail2 = view<TextView>(R.id.message_detail2)
        val figures = view<ViewGroup>(R.id.prompt_figure)
        val loader = view<LoaderView>(R.id.prompt_loader)
        val quiet = view<View>(R.id.prompt_quiet)
        val dot = view<DotView>(R.id.prompt_dot)
        val mark = view<View>(R.id.prompt_mark)

        init {
            pass(20)
        }

        fun <T : View> view(id: Int): T = activity.findViewById(id)

        /** [at] is the time of the model, for waits that nobody wants to sit through. */
        fun show(signal: Signal, at: Long = now) {
            now = at
            val prompt = model.present(signal, now)
            layer.show(prompt)
            binding.show(prompt.binding, prompt.cut)
        }

        fun show(vararg signals: Signal) = signals.forEach { show(it) }

        fun placeOf(view: View) = Rect().also {
            val place = IntArray(2).also(view::getLocationInWindow)
            it.set(place[0], place[1], place[0] + view.width, place[1] + view.height)
        }

        fun assertNothingLeft() {
            assertEquals(0f, scrim.alpha)
            assertFalse(scrim.isVisible || content.isVisible || mark.isVisible || asksForBinding)
            assertFalse(loader.isRunning || dot.isRunning)
            assertEquals("", "${title.text}${detail1.text}${detail2.text}")
        }

        val asksForBinding get() = view<View>(R.id.binding).isVisible
    }

    private val everything = listOf(Signal.Starting, Signal.SafeMode, connecting, Signal.KeyTrouble) +
        FailKind.entries.map { waiting(299, it) }

    @Test
    fun everyPromptKeepsItsPlacesAndTheSafeArea() {
        for (scale in listOf(1f, 1.3f)) for (elder in listOf(false, true)) {
            RuntimeEnvironment.setFontScale(scale)
            val screen = Screen(animated = false, elder)
            for (signal in everything) for (age in listOf(0L, 600_000L, 1_200_000L, 2_400_000L, 3_000_000L)) {
                // A failure, its next attempt, and the failure after that.
                screen.show(Signal.Blank, 0)
                screen.show(signal, 0)
                if (signal is Signal.Waiting) screen.show(connecting, age)
                screen.show(signal, age)
                pass(50)
                val what = "$signal at $age, $scale, $elder"
                val x = screen.content.translationX.toInt()
                val y = screen.content.translationY.toInt()
                assertEquals(what, Rect(864 + x, 504 + y, 1056 + x, 696 + y), screen.placeOf(screen.figures))
                assertEquals(what, 464 + y, screen.placeOf(screen.title).bottom)
                assertEquals(what, 736 + y, screen.placeOf(screen.detail1).top)
                for (line in listOf(screen.title, screen.detail1, screen.detail2)) {
                    if (!line.isVisible) continue
                    val place = screen.placeOf(line)
                    assertTrue("$what: $place", place.top >= 54 && place.bottom <= 1026)
                    assertTrue(what, (0 until line.lineCount).all { line.layout.getLineWidth(it) <= 1728 })
                    val written = if (line === screen.title) line.text.lines().size else 1
                    assertEquals("$what: ${line.text}", written, line.lineCount)
                    assertTrue(what, line.layout.height <= line.height)
                }
            }
        }
    }

    @Test
    fun theTitleAboveDoesNotMoveTheFigureAndAnEmptyRowKeepsItsHeight() {
        val screen = Screen(animated = false)
        screen.show(playing, waiting(20))
        pass(50)
        val row = screen.placeOf(screen.detail2).top
        screen.show(connecting)
        pass(50)
        assertFalse(screen.detail1.isVisible)
        assertEquals("", screen.detail1.text.toString())
        assertEquals(row, screen.placeOf(screen.detail2).top)
    }

    @Test
    fun withoutAnimationsEveryScreenIsCompleteAtOnce() {
        val screen = Screen(animated = false)
        screen.show(Signal.Blank)
        screen.show(Signal.Starting)
        assertEquals(app.getString(R.string.status_starting), screen.title.text.toString())
        assertEquals(listOf(1f, 1f, 1f, 1f), listOf(screen.scrim, screen.title, screen.detail1, screen.loader).map { it.alpha })
        assertFalse("no mark", screen.mark.isVisible)
        assertFalse(screen.loader.isRunning)
        screen.show(playing)
        screen.assertNothingLeft()
        screen.show(waiting(20, FailKind.TLS))
        assertEquals(.86f, screen.scrim.alpha)
        assertTrue(screen.quiet.isVisible && !screen.loader.isVisible && !screen.detail2.isVisible)
        screen.show(Signal.SafeMode)
        assertTrue(screen.dot.isVisible && !screen.quiet.isVisible && !screen.dot.isRunning)
        screen.show(Signal.Binding)
        assertTrue(screen.asksForBinding)
        assertFalse(screen.content.isVisible)
        screen.show(connecting)
        assertFalse(screen.asksForBinding)
        assertEquals(app.getString(R.string.status_bound), screen.title.text.toString())
        screen.show(playing)
        assertTrue("long enough to be read", screen.title.isVisible)
        screen.show(playing, screen.now + 3_000)
        screen.assertNothingLeft()
    }

    @Test
    fun thePictureIsNeverKeptWaiting() {
        val screen = Screen(animated = true)
        screen.show(playing)
        pass(500)
        screen.show(waiting(20))
        pass(250)
        // In the middle of every entrance, each part turns around where it is.
        val parts = listOf(screen.scrim, screen.title, screen.detail1, screen.detail2, screen.loader)
        var last = parts.map { it.alpha }
        assertTrue("$last", last.all { it in .001f..(.86f) })
        screen.show(playing)
        assertEquals(last, parts.map { it.alpha })
        val before = last
        repeat(20) {
            pass(20)
            val next = parts.map { it.alpha }
            assertTrue("$last, then $next", next.zip(last).all { (a, b) -> a <= b })
            last = next
            if (it == 5) assertTrue("first fast", next.zip(before).all { (a, b) -> a < b * .5f })
        }
        pass(50)
        screen.assertNothingLeft()
    }

    @Test
    fun aStallDarkensInTwoSteps() {
        val screen = Screen(animated = true)
        screen.show(playing)
        pass(500)
        screen.show(Signal.Playing(0), 1_499)
        pass(100)
        screen.assertNothingLeft()
        screen.show(Signal.Playing(0), 1_500)
        pass(950)
        assertEquals(.62f, screen.scrim.alpha)
        assertEquals(1f, screen.loader.alpha)
        assertTrue(screen.loader.isRunning)
        assertFalse(screen.title.isVisible)
        screen.show(Signal.Playing(0), 4_000)
        pass(750)
        assertEquals(.86f, screen.scrim.alpha)
        assertEquals(1f, screen.title.alpha)
    }

    @Test
    fun wordsChangeOnlyWhileNobodySeesThem() {
        val screen = Screen(animated = true)
        screen.show(playing, waiting(20))
        pass(800)
        val written = mutableListOf<String>()
        screen.title.doAfterTextChanged {
            assertEquals(0f, screen.title.alpha)
            written += it.toString()
        }
        screen.show(waiting(20, FailKind.SERVER))
        pass(80)
        val alpha = screen.title.alpha
        assertTrue("$alpha", alpha in .1f..(.9f))
        screen.show(waiting(20, FailKind.BUSY))
        assertEquals("goes on from here", alpha, screen.title.alpha)
        pass(80)
        assertTrue(written.isEmpty())
        screen.show(waiting(20, FailKind.STALLED))
        pass(400)
        assertEquals(listOf(app.getString(R.string.failure_stalled)), written)
        assertEquals(1f, screen.title.alpha)
    }

    @Test
    fun aCountdownOnlyReplacesItsNumber() {
        val screen = Screen(animated = true)
        screen.show(playing, waiting(20))
        pass(800)
        screen.show(waiting(19))
        assertEquals(app.getString(R.string.status_retry_in, 19), screen.detail1.text.toString())
        assertEquals(1f, screen.detail1.alpha)
        // A number that arrives during a change of the sentence is written at its end.
        screen.show(Signal.KeyTrouble)
        pass(400)
        screen.show(waiting(20))
        pass(50)
        screen.show(waiting(19))
        assertTrue(screen.detail1.text.startsWith("一直"))
        pass(400)
        assertEquals(app.getString(R.string.status_retry_in, 19), screen.detail1.text.toString())
        // The next attempt takes the line away, and its failure brings it back.
        screen.show(connecting)
        pass(100)
        screen.show(waiting(30))
        pass(900)
        assertEquals(app.getString(R.string.status_retry_in, 30), screen.detail1.text.toString())
        assertEquals(1f, screen.detail1.alpha)
    }

    @Test
    fun theHintIsSmallerAndTheLineGrowsBack() {
        val screen = Screen(animated = false)
        screen.show(playing, waiting(20))
        val size = screen.detail2.textSize
        val colour = screen.detail2.currentTextColor
        screen.show(Signal.KeyTrouble)
        assertEquals(48f, screen.detail2.textSize)
        assertEquals(app.getColor(R.color.ink3), screen.detail2.currentTextColor)
        screen.show(waiting(20))
        assertEquals(size, screen.detail2.textSize)
        assertEquals(colour, screen.detail2.currentTextColor)
    }

    @Test
    fun aLongFailureIsDimmedAndMovedUntilThePictureHidesIt() {
        val screen = Screen(animated = true)
        screen.show(playing, waiting(20))
        pass(800)
        screen.show(connecting, 600_000)
        assertEquals("moves at once", listOf(24f, -12f), listOf(screen.content.translationX, screen.content.translationY))
        pass(300)
        assertTrue("dims slowly", screen.figures.alpha in .71f..(.99f))
        pass(400)
        assertEquals(.7f, screen.figures.alpha, .001f)
        assertEquals(app.getColor(R.color.ink2), screen.title.currentTextColor)
        assertEquals(app.getColor(R.color.ink3), screen.detail2.currentTextColor)
        assertEquals(1f, screen.scrim.alpha)
        screen.show(playing, 600_001)
        pass(200)
        assertTrue("nothing jumps while it leaves", screen.title.alpha > 0)
        assertEquals(24f, screen.content.translationX)
        assertEquals(app.getColor(R.color.ink2), screen.title.currentTextColor)
        pass(300)
        screen.assertNothingLeft()
        assertEquals(0f, screen.content.translationX)
        assertEquals(1f, screen.figures.alpha)
        assertEquals(app.getColor(R.color.ink), screen.title.currentTextColor)
    }

    @Test
    fun theStartWindowTurnsIntoTheFirstPrompt() {
        val screen = Screen(animated = true)
        screen.show(Signal.Blank)
        screen.show(Signal.Starting)
        pass(300)
        assertTrue(screen.mark.isVisible)
        assertEquals(Rect(864, 444, 1056, 636), screen.placeOf(screen.mark))
        assertFalse("the mark alone", screen.content.isVisible)
        screen.show(connecting) // Still the same start.
        assertTrue(screen.mark.isVisible)
        screen.layer.handOff()
        screen.layer.handOff()
        pass(230)
        assertEquals("glides first", 1f, screen.mark.alpha)
        assertTrue(screen.mark.translationY > 20f)
        pass(300)
        assertFalse(screen.mark.isVisible)
        assertTrue(screen.loader.alpha > .5f)
        pass(400)
        assertEquals(1f, screen.title.alpha)
        assertEquals(app.getString(R.string.status_starting), screen.title.text.toString())
        screen.show(Signal.Blank)
        screen.show(Signal.Starting)
        assertFalse("only once", screen.mark.isVisible)
    }

    @Test
    fun theMarkWaitsForNobodyAndGivesWayToAnotherScreen() {
        val unreported = Screen(animated = true)
        unreported.show(Signal.Blank)
        unreported.show(Signal.Starting)
        pass(1_600)
        assertEquals(1f, unreported.title.alpha)
        assertFalse(unreported.mark.isVisible)
        for (next in listOf(playing, Signal.KeyTrouble, Signal.Binding, waiting(20), Signal.Blank)) {
            for (gliding in listOf(false, true)) {
                val screen = Screen(animated = true)
                screen.show(Signal.Blank)
                screen.show(Signal.Starting)
                pass(50)
                if (gliding) screen.layer.handOff()
                pass(50)
                screen.show(next)
                assertFalse("$next", screen.mark.isVisible)
                pass(900)
                screen.layer.handOff()
                assertFalse("$next", screen.mark.isVisible)
                if (next == playing) screen.assertNothingLeft()
            }
        }
    }

    @Test
    fun aNewLoaderAppearsOnlyWithANewWait() {
        val screen = Screen(animated = true)
        screen.choice = LoaderChoice.TIDE
        screen.show(playing, waiting(20))
        assertEquals(Loader.TIDE, screen.loader.loader)
        screen.choice = LoaderChoice.PHASE
        pass(800)
        screen.show(connecting)
        screen.show(waiting(30))
        assertEquals("the same wait", Loader.TIDE, screen.loader.loader)
        screen.show(playing)
        pass(100)
        screen.show(waiting(20))
        assertEquals("still fading away", Loader.TIDE, screen.loader.loader)
        screen.show(playing)
        pass(500)
        screen.show(waiting(20))
        assertEquals(Loader.PHASE, screen.loader.loader)
    }

    @Test
    fun aLoaderFromTheMenuGoesOnWithTheWait() {
        val screen = Screen(animated = true)
        screen.choice = LoaderChoice.ORBIT
        screen.show(playing, waiting(20))
        pass(1_000)
        screen.show(waiting(10))
        pass(1_000)
        screen.choice = LoaderChoice.RANDOM
        screen.layer.onLoaderChosen()
        assertEquals("only for the next wait", Loader.ORBIT, screen.loader.loader)
        screen.choice = LoaderChoice.TIDE
        screen.layer.onLoaderChosen()
        assertEquals(Loader.TIDE, screen.loader.loader)
        assertTrue(screen.loader.isVisible)
        pass(50)
        assertFalse("it stands at the time left", screen.loader.isRunning)
        screen.show(waiting(9))
        assertTrue(screen.loader.isRunning)
    }

    @Test
    fun theBindingScreenComesAndGoesAboveTheNextPrompt() {
        val screen = Screen(animated = true)
        val layer = screen.view<View>(R.id.binding)
        val code = screen.view<TextView>(R.id.binding_code)
        val dot = screen.view<DotView>(R.id.binding_dot)
        screen.show(playing, waiting(20))
        pass(800)
        screen.binding.fill(app.bindingCard()!!)
        screen.show(Signal.Binding)
        pass(250)
        val alpha = layer.alpha
        assertTrue("$alpha", alpha in .1f..(.99f))
        pass(300)
        assertEquals(1f, layer.alpha)
        assertFalse(screen.content.isVisible)
        assertFalse(screen.loader.isRunning)
        assertTrue(dot.isRunning)
        screen.show(connecting)
        pass(200)
        assertTrue(layer.isVisible && layer.alpha in .01f..(.99f))
        assertEquals(1f, screen.scrim.alpha)
        screen.show(Signal.Binding) // Unbound again at this moment.
        pass(550)
        assertEquals(1f, layer.alpha)
        assertEquals(app.bindingCard()!!.checkCode, code.text.toString())
        screen.show(connecting)
        pass(750)
        assertFalse(layer.isVisible || dot.isRunning)
        assertEquals("nobody can read an old code", "", code.text.toString())
        assertEquals(app.getString(R.string.status_bound), screen.title.text.toString())
        assertEquals(1f, screen.title.alpha)
        screen.show(Signal.Binding)
        pass(100)
        screen.show(Signal.Blank)
        assertFalse(layer.isVisible || dot.isRunning)
    }
}
