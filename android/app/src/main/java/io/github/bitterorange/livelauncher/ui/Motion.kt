package io.github.bitterorange.livelauncher.ui

import android.animation.TimeInterpolator
import android.view.View
import android.view.ViewPropertyAnimator
import android.view.animation.LinearInterpolator
import io.github.bitterorange.livelauncher.ui.figure.Easing

/** How one change moves. The values are the motion table of android/design. */
class Motion(val durationMs: Long, val easing: TimeInterpolator, private val delayMs: Long = 0) {
    fun later(ms: Long) = Motion(durationMs, easing, delayMs + ms)

    /** An animator remembers all three from the change before. */
    fun applyTo(animator: ViewPropertyAnimator): ViewPropertyAnimator =
        animator.setDuration(durationMs).setStartDelay(delayMs).setInterpolator(easing)

    companion object {
        val LAYER_IN = Motion(600, Easing.ENTER)
        val LAYER_OUT = Motion(400, Easing.REVEAL)
        val STALL_DIM = Motion(900, Easing.MOVE)
        val STALL_TEXT = Motion(700, Easing.MOVE)
        val FRAME_FADE = Motion(600, Easing.MOVE)
        val LATE_DIM = Motion(600, Easing.MOVE)

        val FIGURE_IN = Motion(500, Easing.ENTER, 100)
        val FIGURE_CROSS_OUT = Motion(200, Easing.EXIT)
        val FIGURE_CROSS_IN = Motion(300, Easing.ENTER, 100)

        val TEXT_IN = Motion(500, Easing.ENTER, 200)
        val TEXT_OUT = Motion(300, Easing.EXIT)
        val SWAP_OUT = Motion(140, Easing.EXIT)
        val SWAP_IN = Motion(160, Easing.ENTER)

        val BOOT_GLIDE = Motion(480, Easing.MOVE)
        val BOOT_FADE = Motion(240, LinearInterpolator(), 240)

        val BINDING_IN = Motion(500, Easing.ENTER)
        val BINDING_OUT = Motion(400, Easing.EXIT)

        val MENU_OPEN = Motion(160, Easing.ENTER)
        val MENU_CLOSE = Motion(120, Easing.EXIT)
        val MENU_PAGE = Motion(120, Easing.ENTER)
        val MENU_SCROLL = Motion(160, Easing.MOVE)
        val BUTTON_FOCUS = Motion(120, Easing.ENTER)
        val BUTTON_BLUR = Motion(120, Easing.EXIT)
        val BUTTON_PRESS = Motion(80, Easing.MOVE)
    }
}

/**
 * Changes the opacity from whatever it is now, also in the middle of another
 * change, whose [end] then never runs. Without animation all of it happens at once.
 */
fun View.fade(to: Float, motion: Motion, animated: Boolean, end: () -> Unit = {}) {
    animate().cancel()
    if (to > 0) visibility = View.VISIBLE
    if (animated) {
        motion.applyTo(animate()).alpha(to).withEndAction(end)
    } else {
        alpha = to
        end()
    }
}
