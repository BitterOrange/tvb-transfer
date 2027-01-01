package io.github.bitterorange.livelauncher

import android.content.Context
import android.graphics.Bitmap
import android.graphics.Canvas
import android.graphics.Color
import android.graphics.drawable.Drawable
import android.view.View
import io.github.bitterorange.livelauncher.ui.figure.DotView
import io.github.bitterorange.livelauncher.ui.figure.Easing
import io.github.bitterorange.livelauncher.ui.figure.FigureView
import io.github.bitterorange.livelauncher.ui.figure.HoldRingView
import io.github.bitterorange.livelauncher.ui.figure.Loader
import io.github.bitterorange.livelauncher.ui.figure.LoaderChoice
import io.github.bitterorange.livelauncher.ui.figure.LoaderModel
import io.github.bitterorange.livelauncher.ui.figure.LoaderView
import io.github.bitterorange.livelauncher.ui.figure.MiniLoaderView
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import kotlin.math.PI
import kotlin.math.abs
import kotlin.math.floor
import kotlin.random.Random

/** The numbers come from the prototype in android/design. */
class LoaderModelTest {
    private fun model(loader: Loader = Loader.ORBIT) = LoaderModel().apply { use(loader, 0) }

    private fun LoaderModel.at(now: Long) = shape(now, animated = true)

    private fun LoaderModel.expect(now: Long, first: Double, second: Double = 0.0) {
        assertEquals("first at $now", first, at(now).first, if (loader == Loader.ORBIT) 0.01 else 0.002)
        assertEquals("second at $now", second, at(now).second, 0.002)
    }

    @Test
    fun theCurvesMatchTheDesign() {
        val expected = mapOf(
            Easing.ENTER to listOf(0.6072, 0.8778, 0.9755),
            Easing.EXIT to listOf(0.0986, 0.3248, 0.6301),
            Easing.REVEAL to listOf(0.5776, 0.8392, 0.9642),
            Easing.MOVE to listOf(0.2366, 0.7756, 0.9594),
            Easing.BREATH to listOf(0.1202, 0.5, 0.8798),
        )
        for ((curve, values) in expected) {
            values.forEachIndexed { index, value -> assertEquals(value, curve.at(0.25 * (index + 1)), 0.0001) }
            val all = (0..1000).map { curve.at(it / 1000.0) }
            assertEquals(0.0, all.first(), 0.0)
            assertEquals(1.0, all.last(), 0.0)
            assertTrue(all.zipWithNext().all { (a, b) -> b >= a })
        }
    }

    @Test
    fun theOrbitFinishesItsTurnBeforeTheCountdownAndGoesOnFromThere() {
        val model = model()
        model.loop(0)
        model.expect(0, 0.0, 1.0)
        model.expect(100, 2.662, 0.823)
        model.expect(200, 17.45, 0.418)
        model.expect(400, 45.0, 0.25)
        model.expect(1000, 112.5, 0.25)
        model.countdown(5, true, 1000)
        model.expect(1000, 112.5, 0.25)
        model.expect(1200, 132.78, 0.282)
        model.expect(1400, 222.32, 0.472)
        model.expect(1700, 324.0, 0.635)
        model.expect(2000, 355.17, 0.642)
        model.countdown(4, true, 2000)
        model.expect(2500, 360.0, 0.6)
        model.expect(3000, 360.0, 0.55)
        model.countdown(3, true, 3000)
        model.countdown(2, true, 4000)
        model.countdown(1, true, 5000)
        model.expect(5500, 360.0, 0.3)
        model.expect(6000, 360.0, 0.25)
        model.loop(6000)
        model.expect(6000, 360.0, 0.25)
        model.expect(6200, 377.45, 0.25)
        model.expect(6800, 450.0, 0.25)
    }

    @Test
    fun theTideGoesOnFromTheLineOnScreen() {
        val model = model(Loader.TIDE)
        model.loop(0)
        model.expect(0, 0.0, 1.0)
        model.expect(200, 0.055, 1.0)
        model.expect(1400, 0.5, 1.0)
        model.expect(2800, 0.0, 0.0)
        model.expect(4200, 0.0, 0.5)
        model.countdown(10, true, 4200)
        model.expect(4500, 0.0, 0.864)
        model.expect(4800, 0.0, 0.975)
        model.expect(5200, 0.0, 0.925)
        model.loop(5200)
        model.expect(5400, 0.0, 0.98)
        model.expect(5600, 0.068, 1.0)
    }

    @Test
    fun theMoonWanesDuringTheCountdown() {
        val model = model(Loader.PHASE)
        model.loop(0)
        model.expect(0, -1.0)
        model.expect(400, -0.958)
        model.expect(1400, -0.418)
        model.expect(2800, 0.458)
        model.expect(4200, 0.210)
        model.countdown(10, true, 4200)
        model.expect(4500, -0.681)
        model.expect(4800, -0.950)
        model.expect(5200, -0.850)
        model.loop(5200)
        model.expect(5400, -0.959)
    }

    @Test
    fun repeatedCallsChangeNothing() {
        val model = model()
        model.loop(0)
        model.loop(1_234)
        model.expect(1_600, 180.0, 0.25)
        model.countdown(5, true, 1_600)
        model.countdown(5, true, 2_500)
        model.expect(4_000, 360.0, 0.65) // Waits for the next number.
        assertFalse(model.running(4_000, animated = true))
    }

    @Test
    fun anUnknownWaitKeepsTheShortestFormUntilTheNextRound() {
        val model = model()
        model.countdown(7, false, 0)
        model.countdown(6, false, 1_000)
        model.expect(1_500, 0.0, 0.25)
        model.countdown(30, true, 2_000)
        model.expect(2_400, 0.0, 0.75)
        model.expect(3_000, 0.0, 0.25 + 0.5 * 29 / 30)
        model.countdown(0, true, 3_000)
        model.expect(4_000, 0.0, 0.25)
        model.countdown(8, true, 4_000)
        model.countdown(9, false, 4_400)
        model.expect(4_400, 0.0, 0.75)
        model.expect(4_800, 0.0, 0.25)
    }

    @Test
    fun aChangeInTheMiddleOfAnotherStartsFromTheScreen() {
        for (loader in Loader.entries) {
            val model = model(loader)
            model.loop(0)
            var now = 100L
            repeat(20) { round ->
                val before = model.at(now)
                if (round % 2 == 0) model.countdown(9, true, now) else model.loop(now)
                assertEquals(before, model.at(now))
                now += 70 * round
            }
        }
    }

    @Test
    fun withoutAnimationsEveryFormStandsStill() {
        for (loader in Loader.entries) {
            val model = model(loader)
            model.loop(0)
            assertEquals(loader.still, model.shape(777, animated = false))
            model.countdown(4, true, 1_000)
            model.countdown(3, true, 2_000)
            assertEquals(loader.count(0.75, 0.0), model.shape(2_100, animated = false))
            assertFalse(model.running(2_100, animated = false))
            model.rest()
            assertEquals(loader.still, model.at(3_000))
            assertFalse(model.running(3_000, animated = true))
        }
    }

    @Test
    fun theOrbitIsStillExactAfterDays() {
        val model = model()
        model.loop(0)
        val now = 30 * 86_400_000L + 800
        assertEquals(90.0, model.at(now).first % 360, 0.01)
    }

    @Test
    fun aRandomLoaderIsAlwaysAnotherOne() {
        val random = Random(1)
        for (last in Loader.entries) {
            val seen = List(50) { LoaderChoice.RANDOM.next(last, random) }.toSet()
            assertEquals(Loader.entries.toSet() - last, seen)
            assertEquals(Loader.TIDE, LoaderChoice.TIDE.next(last))
        }
        for (choice in LoaderChoice.entries) assertEquals(choice, LoaderChoice.of(choice.key))
        assertEquals(LoaderChoice.ORBIT, LoaderChoice.of(null))
        assertEquals(LoaderChoice.ORBIT, LoaderChoice.of("spiral"))
    }
}

/** One picture of a figure, addressed in the units of the design. */
private class Frame(private val size: Int, private val scale: Float, val pixels: IntArray) {
    constructor(bitmap: Bitmap, units: Int) : this(
        bitmap.width,
        bitmap.width.toFloat() / units,
        IntArray(bitmap.width * bitmap.width).also {
            bitmap.getPixels(it, 0, bitmap.width, 0, 0, bitmap.width, bitmap.width)
        },
    )

    fun at(x: Double, y: Double) = pixels[floor(y * scale).toInt() * size + floor(x * scale).toInt()]

    fun alpha(x: Double, y: Double) = Color.alpha(at(x, y))

    /** Square units of the colour, without the soft edges. */
    fun area(color: Int) = pixels.count { near(it, color) } / (scale * scale).toDouble()

    /** The columns with this colour, from left to right. */
    fun columns(color: Int) = pixels.indices.filter { near(pixels[it], color) }.map { it % size / scale.toDouble() }

    /** How much differs from the other picture, in square units. */
    fun difference(other: Frame) = pixels.indices.sumOf { index ->
        val a = pixels[index]
        val b = other.pixels[index]
        if (a == b) 0 else maxOf(
            abs(Color.alpha(a) - Color.alpha(b)),
            abs(Color.red(a) * Color.alpha(a) - Color.red(b) * Color.alpha(b)) / 255,
            abs(Color.blue(a) * Color.alpha(a) - Color.blue(b) * Color.alpha(b)) / 255,
        )
    } / 255.0 / (scale * scale)

    fun mirrored() = moved { x, y -> Pair(size - 1 - x, y) }
    fun turnedClockwise() = moved { x, y -> Pair(y, size - 1 - x) }

    /** Only the rows above [bottom], upside down around [axis]. */
    fun flipped(axis: Int) = moved { x, y -> Pair(x, (2 * axis * scale).toInt() - 1 - y) }
    fun above(bottom: Int) = moved { x, y -> if (y < bottom * scale) Pair(x, y) else Pair(-1, 0) }

    private fun moved(from: (Int, Int) -> Pair<Int, Int>) = Frame(size, scale, IntArray(pixels.size) { index ->
        val (x, y) = from(index % size, index / size)
        if (x in 0..<size && y in 0..<size) pixels[y * size + x] else 0
    })

    companion object {
        fun near(pixel: Int, color: Int) = Color.alpha(pixel) > 250 &&
            abs(Color.red(pixel) - Color.red(color)) < 4 &&
            abs(Color.green(pixel) - Color.green(color)) < 4 &&
            abs(Color.blue(pixel) - Color.blue(color)) < 4
    }
}

@RunWith(RobolectricTestRunner::class)
@Config(qualifiers = "w960dp-h540dp-land-xhdpi")
@GraphicsMode(GraphicsMode.Mode.NATIVE)
class FigureTest {
    private val context: Context = RuntimeEnvironment.getApplication()
    private val ink = context.getColor(R.color.ink)
    private val lit = context.getColor(R.color.ink2)
    private val accent = context.getColor(R.color.accent)
    private var now = 0L
    private var animated = true

    private fun <T : FigureView> T.sized(units: Int): T = apply {
        clock = { now }
        animationsEnabled = { animated }
        val size = View.MeasureSpec.makeMeasureSpec(2 * units, View.MeasureSpec.EXACTLY)
        measure(size, size)
        layout(0, 0, 2 * units, 2 * units)
    }

    private fun loader(kind: Loader) = LoaderView(context).sized(96).apply { loader = kind }

    private fun View.frame(time: Long = now): Frame {
        now = time
        val bitmap = Bitmap.createBitmap(width, height, Bitmap.Config.ARGB_8888)
        draw(Canvas(bitmap))
        return Frame(bitmap, width / 2)
    }

    private fun Drawable.frame(): Frame {
        val bitmap = Bitmap.createBitmap(intrinsicWidth, intrinsicHeight, Bitmap.Config.ARGB_8888)
        setBounds(0, 0, bitmap.width, bitmap.height)
        draw(Canvas(bitmap))
        return Frame(bitmap, bitmap.width / 2)
    }

    private fun assertColor(expected: Int, actual: Int) =
        assertTrue("${Integer.toHexString(actual)} is not ${Integer.toHexString(expected)}", Frame.near(actual, expected))

    /** The loop beyond the change from the still form, for a whole period and the step into the next one. */
    private fun cycle(kind: Loader, step: Long = FRAME_MS): List<Frame> {
        now = 0
        val view = loader(kind)
        view.loop()
        // Both of these loaders join the loop at its middle.
        val start = kind.periodMs * if (kind == Loader.ORBIT) 1.0 else 0.5
        return (0..kind.periodMs + step step step).map { view.frame(start.toLong() + it) }
    }

    /** A wait of five seconds from the loop and back. */
    private fun wait(kind: Loader, each: (Long, Frame) -> Unit) {
        now = 0
        val view = loader(kind)
        view.loop()
        for (time in 0L..8_000L step FRAME_MS) {
            now = time
            if (time in 1_500L..<6_500L) view.countdown(5 - ((time - 1_500) / 1_000).toInt(), totalKnown = true)
            if (time >= 6_500) view.loop()
            each(time, view.frame())
        }
    }

    @Test
    fun noLoaderIsEverEmptyOrJumps() {
        for (kind in Loader.entries) {
            val solid = if (kind == Loader.PHASE) lit else accent
            val check = { name: String, frames: List<Frame>, limit: Double ->
                assertTrue("$kind $name is empty", frames.all { it.area(solid) > 60 })
                val jump = frames.zipWithNext { a, b -> a.difference(b) }.max()
                assertTrue("$kind $name jumps by $jump", jump < limit)
            }
            check("loop", cycle(kind), LOOP_STEP)
            val frames = mutableListOf<Frame>()
            wait(kind) { _, frame -> frames += frame }
            check("countdown", frames, CHANGE_STEP)
        }
    }

    @Test
    fun theOrbitLooksTheSameFromEverySide() {
        val quarter = Loader.ORBIT.periodMs / 4
        val turn = cycle(Loader.ORBIT, step = quarter / 5)
        for (index in 0..<turn.size - 5) {
            val difference = turn[index].turnedClockwise().difference(turn[index + 5])
            assertTrue("$index differs by $difference", difference < TURNED)
        }
        // The moon is ahead and its tail behind it, clockwise.
        val bottom = turn[10]
        assertColor(accent, bottom.at(48.0, 82.0))
        assertColor(ink, bottom.at(72.0, 72.0))
        assertEquals(0x57, bottom.alpha(48.0, 14.0))
        assertEquals(0x57, bottom.alpha(24.0, 72.0))

        val still = loader(Loader.ORBIT).frame()
        assertTrue(still.mirrored().difference(still) < SAME)
        assertColor(accent, still.at(48.0, 14.0))
        assertColor(ink, still.at(82.0, 48.0))
        assertEquals(0, still.alpha(48.0, 48.0))
    }

    @Test
    fun theTailOfTheOrbitShrinksTowardsTheMoon() {
        val areas = mutableListOf<Double>()
        wait(Loader.ORBIT) { time, frame ->
            if (time in 3_000L..<6_500L) {
                assertColor(accent, frame.at(48.0, 14.0))
                assertColor(ink, frame.at(14.0, 47.0))
                assertEquals(0x57, frame.alpha(72.0, 24.0))
                areas += frame.area(ink)
            }
        }
        // The soft edges of the ring change a little with every frame.
        assertTrue(areas.windowed(10).all { it.last() < it.first() })
        assertTrue(areas.last() < areas.first() / 2)
    }

    @Test
    fun theTideIsDrawnFromTheLeftAndTakenBackFromTheLeft() {
        val frames = cycle(Loader.TIDE)
        val half = frames.size / 2
        frames.forEachIndexed { index, frame ->
            assertColor(accent, frame.at(48.0, 30.0))
            assertTrue(frame.alpha(48.0, 69.0) >= 0x57)
            val columns = frame.columns(ink)
            if (columns.isEmpty()) return@forEachIndexed
            if (index in 1..<half) assertTrue("$index", columns.min() < 14)
            if (index in half..<frames.size - 2) assertTrue("$index", columns.max() > 82)
        }
        val areas = frames.map { it.area(ink) }
        assertTrue(areas.take(half).zipWithNext().all { (a, b) -> b >= a - NOISE })
        assertTrue(areas.drop(half + 1).dropLast(1).zipWithNext().all { (a, b) -> b <= a + NOISE })

        val still = loader(Loader.TIDE).frame()
        assertTrue(still.mirrored().difference(still) < SAME)
        assertEquals(areas.max(), still.area(ink), 2.0)
    }

    @Test
    fun theTideGoesOutDuringTheCountdown() {
        val ends = mutableListOf<Double>()
        wait(Loader.TIDE) { time, frame ->
            if (time in 2_200L..<6_500L) {
                assertTrue(frame.columns(ink).min() < 14)
                ends += frame.columns(ink).max()
            }
        }
        assertTrue(ends.zipWithNext().all { (a, b) -> b <= a })
        assertTrue(ends.first() > 75)
        assertEquals(29.5, ends.last(), 3.0) // A quarter of the line and its round end.
    }

    /** The lit part: round on the right, its area as large as the edge says, the same above and below. */
    private fun assertMoon(frame: Frame, name: String): Double {
        val disc = frame.above(68)
        assertTrue("$name is lopsided", disc.flipped(40).difference(disc) < SAME)
        assertColor(lit, frame.at(71.0, 40.0))
        assertColor(lit, frame.at(64.0, 24.0))
        // The middle row: dark, then lit up to the right edge.
        val row = (25..70).map { Frame.near(frame.at(it.toDouble(), 40.0), lit) }
        assertTrue("$name is in pieces", row.zipWithNext().none { (a, b) -> a && !b })
        assertEquals("$name has no sea", 0xff, frame.alpha(48.0, 80.0))
        val edge = 72.0 - frame.pixelsInRow(40.25, lit)
        val expected = PI * 24 * 24 * (72 - edge) / 48
        assertEquals(name, expected, frame.area(lit), 90.0)
        return frame.area(lit)
    }

    private fun Frame.pixelsInRow(y: Double, color: Int) =
        (0..<192).count { Frame.near(at(it / 2.0, y), color) } / 2.0

    @Test
    fun theMoonWaxesAndWanesOnItsLeftSide() {
        val frames = cycle(Loader.PHASE)
        val areas = frames.mapIndexed { index, frame -> assertMoon(frame, "phase at $index") }
        val half = (frames.size - 1) / 2
        val full = PI * 24 * 24
        assertEquals(full / 4, areas.first(), 40.0)
        assertEquals(full, areas[half], 90.0)
        assertTrue(areas.take(half + 1).zipWithNext().all { (a, b) -> b >= a })
        assertTrue(areas.drop(half).dropLast(1).zipWithNext().all { (a, b) -> b <= a })
        // Waxing and waning are the same way there and back.
        for (index in 0..half) assertEquals(areas[index], areas[2 * half - index], 3.0)
        assertTrue(frames[half].mirrored().difference(frames[half]) < SAME)

        val still = loader(Loader.PHASE).frame()
        assertMoon(still, "the still moon")
        assertTrue(still.difference(frames[half]) < SAME)
    }

    @Test
    fun theMoonWanesToACrescentDuringTheCountdown() {
        val areas = mutableListOf<Double>()
        wait(Loader.PHASE) { time, frame ->
            val area = assertMoon(frame, "countdown at $time")
            if (time in 2_200L..<6_500L) areas += area
        }
        assertTrue(areas.zipWithNext().all { (a, b) -> b <= a })
        assertEquals(PI * 24 * 24 / 4, areas.last(), 40.0)
        assertTrue(areas.first() > PI * 24 * 24 * 0.75)
    }

    @Test
    fun withoutAnimationsTheLoadersShowEachSecondOnly() {
        animated = false
        for (kind in Loader.entries) {
            now = 0
            val view = loader(kind)
            val still = view.frame()
            view.loop()
            assertEquals(0.0, view.frame(1_234).difference(still), 0.0)
            view.countdown(4, totalKnown = true)
            val first = view.frame()
            assertEquals(0.0, view.frame(1_900).difference(first), 0.0)
            view.countdown(3, totalKnown = true)
            assertTrue(view.frame().difference(first) > 5)
            assertFalse(view.isRunning)
        }
    }

    @Test
    fun aLoaderMovesOnlyWhileItIsNeeded() {
        val view = loader(Loader.PHASE)
        assertFalse(view.isRunning)
        view.loop()
        assertTrue(view.isRunning)
        now = 3_000
        view.countdown(2, totalKnown = true)
        assertTrue(view.isRunning)
        view.rest()
        assertFalse(view.isRunning)
        view.loop()
        view.loader = Loader.PHASE // Nothing new, so the movement goes on.
        assertTrue(view.isRunning)
        now = 4_000
        view.loader = Loader.TIDE
        assertTrue("goes on with the same wait", view.isRunning)
        view.rest()
        assertFalse(view.isRunning)
    }

    @Test
    fun theDotBreathes() {
        val view = DotView(context).sized(96)
        assertEquals(0xff, view.frame().alpha(48.0, 48.0))
        assertFalse(view.isRunning)
        now = 5_000
        view.breathing = true
        assertTrue(view.isRunning)
        for ((after, alpha) in listOf(0 to 0.45, 1_400 to 0.725, 2_800 to 1.0, 4_200 to 0.725, 5_600 to 0.45)) {
            assertEquals(255 * alpha, view.frame(5_000L + after).alpha(48.0, 48.0).toDouble(), 2.0)
        }
        assertEquals(0, view.frame().alpha(48.0, 41.0))
        animated = false
        assertEquals(0xff, view.frame().alpha(48.0, 48.0))
        assertFalse(view.isRunning)

        // On the binding screen the view itself is the dot.
        val small = DotView(context).sized(10).frame()
        assertColor(accent, small.at(1.0, 5.0))
        assertEquals(0, small.alpha(0.5, 0.5))
    }

    @Test
    fun theHoldRingIsFullWhenTheMenuOpens() {
        val view = HoldRingView(context).sized(60)
        assertEquals(View.GONE, view.visibility)
        now = 10_000
        view.start(downTime = 9_900)
        assertEquals(View.VISIBLE, view.visibility)
        view.alpha = 1f
        val half = view.frame(11_400)
        assertColor(ink, half.at(50.0, 30.0))
        assertColor(ink, half.at(30.0, 10.0))
        assertFalse(Frame.near(half.at(10.0, 30.0), ink))
        assertEquals(0xb8, half.alpha(3.0, 30.0))
        assertTrue(view.isRunning)
        assertColor(ink, view.frame(12_900).at(10.0, 30.0))
        assertFalse(view.isRunning)
        view.stop()
        assertEquals(View.GONE, view.visibility)
        assertFalse(view.isRunning)

        animated = false
        view.start(downTime = 12_900)
        assertEquals(1f, view.alpha)
        assertEquals(0.0, view.frame(14_400).area(ink), 0.0)
        assertFalse(view.isRunning)
    }

    @Test
    fun theMiniLoaderTurnsOrStandsStill() {
        val view = MiniLoaderView(context).sized(24)
        val start = view.frame(0)
        assertColor(ink, start.at(18.3, 5.6))
        assertEquals(0x57, start.alpha(5.6, 18.3))
        val turned = view.frame(1_600)
        assertColor(ink, turned.at(5.6, 18.3))
        assertEquals(0x57, turned.alpha(18.3, 5.6))
        assertTrue(view.isRunning)
        animated = false
        val still = view.frame()
        assertColor(context.getColor(R.color.ink3), still.at(18.3, 5.6))
        assertColor(context.getColor(R.color.ink3), still.at(5.6, 18.3))
        assertFalse(view.isRunning)
    }

    @Test
    fun theStillFiguresAreWhereTheDesignPutsThem() {
        val mark = context.getDrawable(R.drawable.figure_mark)!!.frame()
        assertColor(accent, mark.at(48.0, 30.0))
        assertColor(ink, mark.at(24.0, 58.75))
        assertTrue(mark.mirrored().difference(mark) < SAME)
        val quiet = context.getDrawable(R.drawable.figure_quiet)!!.frame()
        assertColor(lit, quiet.at(48.0, 40.0))
        assertEquals(0, quiet.alpha(48.0, 62.0))
        assertColor(context.getColor(R.color.ink3), quiet.at(12.0, 68.0))
        assertTrue(quiet.mirrored().difference(quiet) < SAME)
        val splash = context.getDrawable(R.drawable.splash_mark)!!.frame()
        assertColor(accent, splash.at(144.0, 126.0))
        assertColor(ink, splash.at(120.0, 154.75))
        assertEquals(mark.area(accent), splash.area(accent), 1.0)
        assertEquals(mark.area(ink), splash.area(ink), 1.0)
    }

    private companion object {
        const val FRAME_MS = 20L

        /** Square units. A moon of 24 has 1810. */
        const val LOOP_STEP = 45.0

        /** The ring of the orbit opens in 400 ms. */
        const val CHANGE_STEP = 130.0
        const val SAME = 6.0

        /** The soft edges of a turned line never match exactly. */
        const val TURNED = 12.0
        const val NOISE = 1.5
    }
}
