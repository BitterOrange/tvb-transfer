package io.github.bitterorange.livelauncher.ui.figure

import android.content.Context
import android.graphics.Canvas
import android.graphics.Path
import android.graphics.PathMeasure
import android.util.AttributeSet
import io.github.bitterorange.livelauncher.R

/**
 * Shows that the app is working, or how much of a wait is left. Use one view for
 * a whole wait, so that the movement never starts again.
 */
class LoaderView @JvmOverloads constructor(context: Context, attrs: AttributeSet? = null) :
    FigureView(context, attrs) {

    private val model = LoaderModel()
    private val track = stroke(R.color.track, 2.5f)
    private val line = stroke(R.color.ink, 3.5f)
    private val sea = stroke(R.color.ink3, 3f)
    private val moon = fill(R.color.accent)
    private val lit = fill(R.color.ink2)

    private val wave = Path().apply {
        moveTo(12f, 64f)
        cubicTo(21f, 57f, 27f, 57f, 36f, 64f)
        cubicTo(45f, 71f, 51f, 71f, 60f, 64f)
        cubicTo(69f, 57f, 75f, 57f, 84f, 64f)
    }
    private val waveMeasure = PathMeasure(wave, false)
    private val part = Path()

    /** Setting another one is for the time between two waits, see [LoaderModel.use]. */
    var loader: Loader
        get() = model.loader
        set(value) {
            model.use(value)
            invalidate()
        }

    /** The app is working. Goes on from whatever is on screen. */
    fun loop() {
        model.loop(clock())
        invalidate()
    }

    /** See [LoaderModel.countdown]. */
    fun countdown(seconds: Int, totalKnown: Boolean) {
        model.countdown(seconds, totalKnown, clock())
        invalidate()
    }

    /** The wait is over and the view has faded away. */
    fun rest() {
        model.rest()
        invalidate()
    }

    override fun running(now: Long, animated: Boolean) = model.running(now, animated)

    override fun drawFigure(canvas: Canvas, now: Long, animated: Boolean) {
        fit(canvas, 96f)
        val shape = model.shape(now, animated)
        when (model.loader) {
            Loader.ORBIT -> drawOrbit(canvas, (shape.first % 360).toFloat(), shape.second)
            Loader.TIDE -> drawTide(canvas, shape.first, shape.second)
            Loader.PHASE -> drawPhase(canvas, shape.first.toFloat())
        }
    }

    private fun drawOrbit(canvas: Canvas, angle: Float, tail: Double) {
        canvas.drawCircle(48f, 48f, 34f, track)
        canvas.rotate(angle, 48f, 48f)
        val sweep = 360 * tail.toFloat()
        canvas.drawArc(14f, 14f, 82f, 82f, TOP - sweep, sweep, false, line)
        canvas.drawCircle(48f, 14f, 5.5f, moon)
    }

    private fun drawTide(canvas: Canvas, start: Double, end: Double) {
        canvas.drawCircle(48f, 30f, 8.5f, moon)
        canvas.drawPath(wave, track)
        if (end - start < SHORTEST) return
        part.rewind()
        val length = waveMeasure.length
        waveMeasure.getSegment(start.toFloat() * length, end.toFloat() * length, part, true)
        canvas.drawPath(part, line)
    }

    /** The right limb is always lit. The other side of the lit part is an ellipse through [edge]. */
    private fun drawPhase(canvas: Canvas, edge: Float) {
        canvas.drawCircle(48f, 40f, 24f, track)
        val x = 48 + 24 * edge
        val handle = 48 + 13.26f * edge
        part.rewind()
        part.moveTo(48f, 16f)
        part.cubicTo(61.26f, 16f, 72f, 26.74f, 72f, 40f)
        part.cubicTo(72f, 53.26f, 61.26f, 64f, 48f, 64f)
        part.cubicTo(handle, 64f, x, 53.26f, x, 40f)
        part.cubicTo(x, 26.74f, handle, 16f, 48f, 16f)
        part.close()
        canvas.drawPath(part, lit)
        canvas.drawLine(22f, 80f, 74f, 80f, sea)
    }
}
