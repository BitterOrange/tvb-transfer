package io.github.bitterorange.livelauncher.ui.figure

import android.animation.ValueAnimator
import android.content.Context
import android.graphics.Canvas
import android.graphics.Paint
import android.os.SystemClock
import android.util.AttributeSet
import android.view.View
import androidx.core.graphics.withSave

/**
 * A figure that draws itself from the clock. It asks for the next frame only
 * while something moves, so a hidden or still figure costs nothing. Moving it
 * sends no accessibility events.
 */
abstract class FigureView(context: Context, attrs: AttributeSet?) : View(context, attrs) {
    /** On the time base of [SystemClock.uptimeMillis]. */
    var clock: () -> Long = SystemClock::uptimeMillis
    var animationsEnabled: () -> Boolean = ValueAnimator::areAnimatorsEnabled

    /** The system keeps only a weak reference. */
    private val settingChanged = ValueAnimator.DurationScaleChangeListener { postInvalidate() }

    /** Whether the next frame can look different from this one. */
    val isRunning get() = running(clock(), animationsEnabled())

    init {
        importantForAccessibility = IMPORTANT_FOR_ACCESSIBILITY_NO
    }

    protected abstract fun running(now: Long, animated: Boolean): Boolean

    protected abstract fun drawFigure(canvas: Canvas, now: Long, animated: Boolean)

    final override fun onDraw(canvas: Canvas) {
        val now = clock()
        val animated = animationsEnabled()
        canvas.withSave { drawFigure(this, now, animated) }
        if (running(now, animated)) postInvalidateOnAnimation()
    }

    override fun onAttachedToWindow() {
        super.onAttachedToWindow()
        ValueAnimator.registerDurationScaleChangeListener(settingChanged)
    }

    override fun onDetachedFromWindow() {
        ValueAnimator.unregisterDurationScaleChangeListener(settingChanged)
        super.onDetachedFromWindow()
    }

    /** From now on the figure is [viewport] units wide. */
    protected fun fit(canvas: Canvas, viewport: Float) = canvas.scale(width / viewport, width / viewport)

    protected fun fill(color: Int) = Paint(Paint.ANTI_ALIAS_FLAG).also { it.color = context.getColor(color) }

    protected fun stroke(color: Int, width: Float) = fill(color).apply {
        style = Paint.Style.STROKE
        strokeCap = Paint.Cap.ROUND
        strokeWidth = width
    }

    protected companion object {
        /** A shorter part of a line would leave only the dot of its round ends. */
        const val SHORTEST = 0.004

        /** Twelve o'clock in the degrees of [Canvas.drawArc]. */
        const val TOP = 270f
    }
}
