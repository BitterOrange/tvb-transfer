package io.github.bitterorange.livelauncher.ui.figure

import android.content.Context
import android.graphics.Canvas
import android.util.AttributeSet
import io.github.bitterorange.livelauncher.R
import io.github.bitterorange.livelauncher.ui.HiddenSequence

/**
 * Fills while OK is held to open the maintenance menu. It only shows the time;
 * the caller opens the menu.
 */
class HoldRingView @JvmOverloads constructor(context: Context, attrs: AttributeSet? = null) :
    FigureView(context, attrs) {

    private val plate = fill(R.color.hold_plate)
    private val track = stroke(R.color.track, 3f)
    private val arc = stroke(R.color.ink, 3f)
    private var start: Long? = null

    init {
        visibility = GONE
    }

    /** [downTime] is that of the key event, so that the ring is full when the menu opens. */
    fun start(downTime: Long) {
        start = downTime
        animate().cancel()
        visibility = VISIBLE
        if (animationsEnabled()) {
            alpha = 0f
            animate().alpha(1f).setDuration(FADE_MS).setInterpolator(Easing.ENTER)
        } else {
            alpha = 1f
        }
        invalidate()
    }

    /** At once: a ring that fades away would look as if it still counted. */
    fun stop() {
        start = null
        animate().cancel()
        visibility = GONE
    }

    override fun running(now: Long, animated: Boolean) = animated && start != null && filled(now) < 1

    override fun drawFigure(canvas: Canvas, now: Long, animated: Boolean) {
        fit(canvas, 60f)
        canvas.drawCircle(30f, 30f, 30f, plate)
        canvas.drawCircle(30f, 30f, 20f, track)
        val filled = filled(now)
        if (animated && filled >= SHORTEST) {
            canvas.drawArc(10f, 10f, 50f, 50f, TOP, 360 * filled.toFloat(), false, arc)
        }
    }

    private fun filled(now: Long) =
        start?.let { ((now - it).toDouble() / HiddenSequence.HOLD_MS).coerceIn(0.0, 1.0) } ?: 0.0

    private companion object {
        const val FADE_MS = 120L
    }
}
