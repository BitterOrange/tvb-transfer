package io.github.bitterorange.livelauncher.ui

import android.animation.ValueAnimator
import android.view.View
import androidx.core.view.isVisible
import io.github.bitterorange.livelauncher.R
import io.github.bitterorange.livelauncher.ui.figure.DotView
import io.github.bitterorange.livelauncher.ui.figure.LoaderChoice
import io.github.bitterorange.livelauncher.ui.figure.LoaderView
import kotlin.math.max

/**
 * Puts a [Prompt] above the video. Only what differs from the screen moves, and
 * it starts from where it is at that moment. While the picture plays, nothing
 * of this layer is visible or running.
 */
class PromptLayer(
    root: View,
    private val copy: Copy,
    private val loaderChoice: () -> LoaderChoice,
    private val animationsEnabled: () -> Boolean,
) {
    private val resources = root.resources
    private val scrim: View = root.findViewById(R.id.prompt_scrim)
    private val content: View = root.findViewById(R.id.message)
    private val figures: View = root.findViewById(R.id.prompt_figure)
    private val loader: LoaderView = root.findViewById(R.id.prompt_loader)
    private val quiet: View = root.findViewById(R.id.prompt_quiet)
    private val dot: DotView = root.findViewById(R.id.prompt_dot)
    private val mark: View = root.findViewById(R.id.prompt_mark)

    private val titleView: View = root.findViewById(R.id.message_title)
    private val title = line(root, R.id.message_title, R.color.ink, R.color.ink2)
    private val detail1 = line(root, R.id.message_detail, R.color.ink2, R.color.ink3)
    private val detail2 = line(root, R.id.message_detail2, R.color.ink2, R.color.ink3)
    private val lines = listOf(title, detail1, detail2)

    private var prompt = Prompt("S1", Scrim.SOLID)
    private var level = Scrim.SOLID
    private var figure: View? = null
    private var wait = 0
    private var shift = 0
    private var late = false
    private var dimming: ValueAnimator? = null

    /** The mark of the start window is still alone on the screen. */
    private var holdsMark = false
    private val handOffLate = Runnable(::handOff)

    init {
        loader.animationsEnabled = animationsEnabled
        dot.animationsEnabled = animationsEnabled
        // A title of two lines leaves less room above it.
        titleView.addOnLayoutChangeListener { _, _, _, _, _, _, _, _, _ -> place() }
    }

    private fun line(root: View, id: Int, ink: Int, dimInk: Int) =
        PromptLine(root.findViewById(id), root.context.getColor(ink), root.context.getColor(dimInk), ::rest)

    fun show(next: Prompt) {
        val last = prompt
        prompt = next
        if (next.key != last.key || next.cut) dropMark()
        when {
            next.cut -> cut()
            next.handoff && animationsEnabled() -> holdMark()
            !holdsMark -> render()
        }
    }

    /** Somebody chose a loader in the menu, and the one below it follows at once. A random one waits for the next wait. */
    fun onLoaderChosen() {
        loaderChoice().loader?.let { loader.loader = it }
    }

    private fun render(booting: Boolean = false) {
        val animated = animationsEnabled()
        val gone = prompt.key == null
        showScrim(animated)
        if (prompt.figure != Figure.NONE || prompt.title != null) {
            content.visibility = View.VISIBLE
            shift = prompt.shift
            place()
            dim(prompt.late, animated)
        }
        showFigure(if (gone) Motion.LAYER_OUT else Motion.FIGURE_CROSS_OUT, if (booting) 140 else 0, animated)
        val leave = if (gone) Motion.LAYER_OUT else Motion.TEXT_OUT
        val delay = if (booting) 120L else 0
        title.show(words(prompt.title), leave, delay, animated)
        detail1.show(words(prompt.line1), leave, delay, animated)
        detail2.show(words(prompt.line2, prompt.line2Style), leave, delay, animated)
    }

    private fun words(text: Text?, style: LineStyle = LineStyle.BODY) =
        text?.let { Words(copy.text(it), style, counts = it is Text.Retry) }

    private fun showScrim(animated: Boolean) {
        val last = level
        val next = prompt.scrim
        if (next == last) return
        level = next
        val motion = when {
            next == Scrim.NONE -> Motion.LAYER_OUT
            next == Scrim.SOFT -> Motion.STALL_DIM
            last == Scrim.SOFT -> Motion.STALL_TEXT
            last >= Scrim.TEXT && next > Scrim.TEXT -> Motion.FRAME_FADE
            else -> Motion.LAYER_IN
        }
        scrim.fade(next.alpha, motion, animated) { if (next == Scrim.NONE) scrim.visibility = View.GONE }
    }

    private fun showFigure(leave: Motion, enterDelayMs: Long, animated: Boolean) {
        if (prompt.wait != wait) {
            wait = prompt.wait
            // One that is still fading away from the wait before stays what it is.
            if (!loader.isVisible) loader.loader = loaderChoice().next(loader.loader)
        }
        val last = figure
        val next = when (prompt.figure) {
            Figure.NONE -> null
            Figure.LOOP, Figure.COUNT -> loader
            Figure.QUIET -> quiet
            Figure.DOT -> dot
        }
        if (next !== last) {
            figure = next
            last?.fade(0f, leave, animated) { hide(last) }
            val enter = if (last == null) Motion.FIGURE_IN else Motion.FIGURE_CROSS_IN
            next?.fade(1f, enter.later(enterDelayMs), animated)
        }
        when (prompt.figure) {
            Figure.LOOP -> loader.loop()
            Figure.COUNT -> prompt.countdown?.let { loader.countdown(it.n, it.total != null) }
            Figure.DOT -> dot.breathing = true
            Figure.NONE, Figure.QUIET -> Unit
        }
    }

    private fun hide(view: View) {
        view.animate().cancel()
        view.alpha = 0f
        view.visibility = View.INVISIBLE
        if (view === loader) loader.rest()
        if (view === dot) dot.breathing = false
        rest()
    }

    /** Takes back what a long failure changed, but not before its last word is gone. */
    private fun rest() {
        if (lines.any { it.isVisible } || loader.isVisible || quiet.isVisible || dot.isVisible) return
        content.visibility = View.GONE
        shift = 0
        place()
        dim(false, animated = false)
    }

    private fun cut() {
        level = prompt.scrim
        figure = null
        scrim.fade(level.alpha, Motion.LAYER_IN, animated = false)
        listOf(loader, quiet, dot).forEach(::hide)
        lines.forEach(PromptLine::clear)
    }

    /** Moves the whole prompt a little, without ever pushing the title out of the safe area. */
    private fun place() {
        val density = resources.displayMetrics.density
        val (x, y) = SHIFTS[shift % SHIFTS.size]
        val room = max(0, titleView.top - resources.getDimensionPixelSize(R.dimen.safe_y))
        content.translationX = x * density
        content.translationY = max(y * density, -room.toFloat())
    }

    private fun dim(next: Boolean, animated: Boolean) {
        if (next == late && (animated || dimming == null)) return
        late = next
        dimming?.cancel()
        dimming = null
        val to = if (next) 1f else 0f
        if (!animated) return setDim(to)
        dimming = ValueAnimator.ofFloat(title.dim, to).apply {
            duration = Motion.LATE_DIM.durationMs
            interpolator = Motion.LATE_DIM.easing
            addUpdateListener { setDim(it.animatedValue as Float) }
            start()
        }
    }

    private fun setDim(strength: Float) {
        lines.forEach { it.dim = strength }
        figures.alpha = 1 - .3f * strength
    }

    /**
     * The first frame looks like the start window, which is still above it. The
     * prompt follows with [handOff].
     */
    private fun holdMark() {
        holdsMark = true
        mark.alpha = 1f
        mark.translationY = 0f
        mark.visibility = View.VISIBLE
        // Without a start window nobody reports that it is gone.
        mark.postDelayed(handOffLate, HAND_OFF_LIMIT_MS)
    }

    /** The start window is gone: its mark glides to the place of the loader and turns into it. */
    fun handOff() {
        if (!holdsMark) return
        holdsMark = false
        mark.removeCallbacks(handOffLate)
        val way = resources.getDimension(R.dimen.prompt_figure_drop)
        Motion.BOOT_GLIDE.applyTo(mark.animate()).translationY(way).start()
        Motion.BOOT_FADE.applyTo(mark.animate()).alpha(0f).withEndAction { mark.visibility = View.GONE }.start()
        render(booting = true)
    }

    private fun dropMark() {
        holdsMark = false
        mark.removeCallbacks(handOffLate)
        mark.animate().cancel()
        mark.visibility = View.GONE
    }

    private companion object {
        const val HAND_OFF_LIMIT_MS = 500L

        /** In dp, one after the other. */
        val SHIFTS = listOf(0 to 0, 12 to -6, -12 to 6, 12 to 6, -12 to -6, 0 to -6, 0 to 6)
    }
}
