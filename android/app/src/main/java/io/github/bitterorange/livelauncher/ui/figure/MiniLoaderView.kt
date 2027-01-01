package io.github.bitterorange.livelauncher.ui.figure

import android.content.Context
import android.graphics.Canvas
import android.util.AttributeSet
import io.github.bitterorange.livelauncher.R

/** A small turning arc for the menu. Without animations it is a whole ring. */
class MiniLoaderView @JvmOverloads constructor(context: Context, attrs: AttributeSet? = null) :
    FigureView(context, attrs) {

    private val track = stroke(R.color.track, 2.5f)
    private val arc = stroke(R.color.ink, 2.5f)
    private val still = stroke(R.color.ink3, 2.5f)
    private var start = 0L

    override fun onAttachedToWindow() {
        super.onAttachedToWindow()
        start = clock()
    }

    override fun running(now: Long, animated: Boolean) = animated

    override fun drawFigure(canvas: Canvas, now: Long, animated: Boolean) {
        fit(canvas, 24f)
        if (!animated) {
            canvas.drawCircle(12f, 12f, 9f, still)
            return
        }
        canvas.drawCircle(12f, 12f, 9f, track)
        canvas.rotate((360 * fraction((now - start) / PERIOD_MS)).toFloat(), 12f, 12f)
        canvas.drawArc(3f, 3f, 21f, 21f, TOP, 90f, false, arc)
    }

    private companion object {
        const val PERIOD_MS = 3_200.0
    }
}
