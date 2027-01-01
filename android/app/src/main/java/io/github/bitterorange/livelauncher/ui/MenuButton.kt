package io.github.bitterorange.livelauncher.ui

import android.animation.ValueAnimator
import android.annotation.SuppressLint
import android.content.Context
import android.graphics.Canvas
import android.graphics.Paint
import android.graphics.Rect
import android.widget.Button
import androidx.core.graphics.ColorUtils
import io.github.bitterorange.livelauncher.R
import kotlin.math.roundToInt

/**
 * A button of the maintenance menu. The focus shows as a light plate, a ring and
 * a slight growth, never by colour alone. The ring lies outside the view, so
 * its parents must not clip it.
 */
@SuppressLint("ViewConstructor", "AppCompatCustomView")
open class MenuButton(context: Context, private val animationsEnabled: () -> Boolean) :
    Button(context, null, 0, R.style.Words_Button) {

    /** One property of the look on its way between 0 and 1. */
    private inner class Level {
        var value = 0f
            private set
        private var target = 0f
        private var change: ValueAnimator? = null

        fun moveTo(next: Float, motion: Motion) {
            if (next == target) return
            target = next
            change?.cancel()
            // A new page appears with the focus in its place.
            if (!isLaidOut || !animationsEnabled()) return set(next)
            change = ValueAnimator.ofFloat(value, next).apply {
                duration = motion.durationMs
                interpolator = motion.easing
                addUpdateListener { set(it.animatedValue as Float) }
                start()
            }
        }

        private fun set(next: Float) {
            value = next
            applyLook()
        }
    }

    protected val density = resources.displayMetrics.density
    private val rest = context.getColor(R.color.btn)
    private val light = context.getColor(R.color.btn_focus)
    private val pressed = context.getColor(R.color.btn_press)
    private val dark = context.getColor(R.color.bg)
    private val ink = context.getColor(R.color.ink)
    private val ink2 = context.getColor(R.color.ink2)
    private val plate = Paint(Paint.ANTI_ALIAS_FLAG)
    private val ring = Paint(Paint.ANTI_ALIAS_FLAG).apply {
        style = Paint.Style.STROKE
        strokeWidth = 3 * density
    }
    private val mark = Paint(Paint.ANTI_ALIAS_FLAG).apply {
        style = Paint.Style.STROKE
        strokeWidth = 2 * density
        color = context.getColor(R.color.ink3)
    }

    private val focus = Level()
    private val press = Level()

    /** What is in use now. Never shown by the frame alone. */
    var chosen = false
        set(value) {
            field = value
            isSelected = value // For a screen reader.
            applyLook()
        }

    init {
        isFocusable = true
        pad(20, 8, 8)
        applyLook()
    }

    /** In dp, around whole lines. The part that grows with the text completes the first and the last one, as in styles.xml. */
    protected fun pad(side: Int, top: Int, bottom: Int) {
        val edge = (side * density).roundToInt()
        setPadding(edge, (top * density + .18f * textSize).roundToInt(), edge, (bottom * density + .048f * textSize).roundToInt())
    }

    override fun onFocusChanged(focused: Boolean, direction: Int, previous: Rect?) {
        super.onFocusChanged(focused, direction, previous)
        focus.moveTo(if (focused) 1f else 0f, if (focused) Motion.BUTTON_FOCUS else Motion.BUTTON_BLUR)
    }

    override fun setPressed(pressed: Boolean) {
        super.setPressed(pressed)
        val down = pressed && isFocused
        press.moveTo(if (down) 1f else 0f, if (down) Motion.BUTTON_PRESS else Motion.BUTTON_FOCUS)
    }

    private fun applyLook() {
        plate.color = ColorUtils.blendARGB(ColorUtils.blendARGB(rest, light, focus.value), pressed, press.value)
        ring.color = ColorUtils.blendARGB(light, pressed, press.value)
        ring.alpha = (255 * focus.value).roundToInt()
        mark.alpha = (255 * (1 - focus.value)).roundToInt()
        setTextColor(ColorUtils.blendARGB(if (chosen) ink else ink2, dark, focus.value))
        val focusedScale = 1 + .03f * focus.value
        scaleX = focusedScale + (.98f - focusedScale) * press.value
        scaleY = scaleX
        invalidate()
    }

    override fun onDraw(canvas: Canvas) {
        drawFrame(canvas, 0f, 8f, plate)
        if (chosen) drawFrame(canvas, -1f, 7f, mark)
        if (focus.value > 0) drawFrame(canvas, 5.5f, 12f, ring)
        super.onDraw(canvas)
    }

    /** [outset] and [radius] in dp. */
    private fun drawFrame(canvas: Canvas, outset: Float, radius: Float, paint: Paint) {
        val out = outset * density
        canvas.drawRoundRect(-out, -out, width + out, height + out, radius * density, radius * density, paint)
    }
}
