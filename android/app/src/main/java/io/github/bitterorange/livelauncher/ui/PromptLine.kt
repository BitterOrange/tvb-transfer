package io.github.bitterorange.livelauncher.ui

import android.util.TypedValue
import android.view.View
import android.widget.TextView
import androidx.annotation.ColorInt
import androidx.core.graphics.ColorUtils
import kotlin.math.roundToInt

/** [counts]: only the number differs from the text a second before. */
data class Words(val text: String, val style: LineStyle = LineStyle.BODY, val counts: Boolean = false)

/**
 * One line of the prompt. A sentence leaves before the next one is written, so
 * nobody sees words change, except for the number of a countdown.
 */
class PromptLine(
    private val view: TextView,
    @param:ColorInt private val ink: Int,
    /** For hints, and for everything once the line is [dim]. */
    @param:ColorInt private val dimInk: Int,
    private val onGone: () -> Unit,
) {
    private var words: Words? = null
    private var style = LineStyle.BODY

    /** The sentence before is still on its way out. */
    private var swapping = false

    val isVisible get() = view.visibility == View.VISIBLE

    /** 0 is the normal colour, 1 that of a prompt that has been there for long. */
    var dim = 0f
        set(value) {
            field = value
            paint()
        }

    /** [leave]: how the line goes if there are no more [next] words. */
    fun show(next: Words?, leave: Motion, enterDelayMs: Long, animated: Boolean) {
        val last = words
        if (next == last) return
        words = next
        when {
            next == null -> {
                swapping = false
                view.fade(0f, leave, animated, ::clear)
            }
            last?.counts == true && next.counts -> if (!swapping) write(next)
            last == null && (!isVisible || view.alpha == 0f || view.text.contentEquals(next.text)) -> {
                write(next)
                view.fade(1f, Motion.TEXT_IN.later(enterDelayMs), animated)
            }
            else -> {
                swapping = true
                view.fade(0f, Motion.SWAP_OUT, animated) {
                    swapping = false
                    words?.let(::write)
                    view.fade(1f, Motion.SWAP_IN, animated)
                }
            }
        }
    }

    /** Removes the line in the middle of whatever it does. */
    fun clear() {
        view.animate().cancel()
        words = null
        swapping = false
        view.alpha = 0f
        view.visibility = View.INVISIBLE
        view.text = ""
        onGone()
    }

    private fun write(words: Words) {
        view.text = words.text
        if (words.style != style) resize(words.style)
        paint()
    }

    /** The same proportions as in styles.xml. */
    private fun resize(next: LineStyle) {
        style = next
        val size = if (style == LineStyle.HINT) 24f else 34f
        view.setTextSize(TypedValue.COMPLEX_UNIT_SP, size)
        view.setLineHeight(TypedValue.COMPLEX_UNIT_SP, size * 1.45f)
        view.setPadding(0, (view.textSize * .204f).roundToInt(), 0, (view.textSize * .074f).roundToInt())
    }

    private fun paint() {
        view.setTextColor(if (style == LineStyle.HINT) dimInk else ColorUtils.blendARGB(ink, dimInk, dim))
    }
}
