package io.github.bitterorange.livelauncher.ui.figure

import android.content.Context
import android.graphics.Canvas
import android.util.AttributeSet
import io.github.bitterorange.livelauncher.R
import kotlin.math.min

/**
 * One dot that breathes while the app waits for a person. Six dp in radius, or
 * as large as the view allows.
 */
class DotView @JvmOverloads constructor(context: Context, attrs: AttributeSet? = null) :
    FigureView(context, attrs) {

    private val dot = fill(R.color.accent)
    private val largest = 6 * resources.displayMetrics.density
    private var start = 0L

    var breathing = false
        set(value) {
            if (field == value) return
            field = value
            start = clock()
            invalidate()
        }

    override fun running(now: Long, animated: Boolean) = breathing && animated

    override fun drawFigure(canvas: Canvas, now: Long, animated: Boolean) {
        val strength = if (running(now, animated)) 0.45 + 0.55 * breath((now - start) / PERIOD_MS) else 1.0
        dot.alpha = (255 * strength).toInt()
        canvas.drawCircle(width / 2f, height / 2f, min(largest, width / 2f), dot)
    }

    override fun hasOverlappingRendering() = false

    private companion object {
        const val PERIOD_MS = 5_600.0
    }
}
