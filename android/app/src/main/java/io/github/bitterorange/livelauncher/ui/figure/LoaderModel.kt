package io.github.bitterorange.livelauncher.ui.figure

import kotlin.math.ceil
import kotlin.math.max

/**
 * The clock of a loader. What is on screen follows from the time alone, so there
 * is nothing to start, stop or catch up with. Each change starts from the shape
 * of that moment.
 */
class LoaderModel {
    private enum class Mode { STILL, LOOP, COUNT }

    /** From one value to another, then to a second one at an even pace. */
    private class Ramp(
        val from: Double,
        val to: Double,
        val start: Long,
        val duration: Long,
        val easing: Bezier? = null,
        val then: Double = to,
        val thenDuration: Long = 0,
    ) {
        val end get() = start + duration + thenDuration

        fun at(now: Long): Double {
            val x = (now - start).toDouble() / duration
            if (x < 1) return from + (to - from) * (easing?.at(x) ?: max(0.0, x))
            if (now >= end) return then
            return to + (then - to) * (now - start - duration) / thenDuration
        }
    }

    private class Blend(val from: Shape, val start: Long, val duration: Double)

    var loader = Loader.ORBIT
        private set
    private var mode = Mode.STILL
    private var blend: Blend? = null

    /** The loop was at [loopCycle] when it started. */
    private var loopCycle = 0.0
    private var loopStart = 0L

    /** Where the orbit rests during a countdown. */
    private var home = 0.0

    /** The first number of this round, or null when nobody knows how long the wait is. */
    private var total: Int? = null
    private var seconds: Int? = null
    private var left: Ramp? = null

    fun loop(now: Long) {
        if (mode == Mode.LOOP) return
        val shape = shape(now, animated = true)
        loopCycle = loader.cycleOf(shape)
        loopStart = now
        blend = Blend(shape, now, TO_LOOP_MS)
        mode = Mode.LOOP
    }

    /**
     * Call with the whole number of seconds left, once a second. A larger number
     * than before starts a new round. Without [totalKnown] the loader keeps its
     * shortest form for this round.
     */
    fun countdown(seconds: Int, totalKnown: Boolean, now: Long) {
        if (mode != Mode.COUNT) enterCountdown(now)
        val before = this.seconds
        if (seconds == before) return
        this.seconds = seconds
        if (before == null || seconds > before) {
            val from = part(now)
            total = seconds.takeIf { totalKnown && it > 0 }
            left = total?.let {
                Ramp(from, 1.0, now, GROW_MS, Easing.MOVE, then = (it - 1.0) / it, thenDuration = SECOND_MS - GROW_MS)
            } ?: Ramp(from, 0.0, now, GROW_MS, Easing.MOVE)
        } else {
            // At the end of this second the next number is due.
            total?.let { left = Ramp(part(now), max(0.0, (seconds - 1.0) / it), now, SECOND_MS) }
        }
    }

    private fun enterCountdown(now: Long) {
        val shape = shape(now, animated = true)
        var duration = TO_COUNT_MS
        home = 0.0
        if (loader == Loader.ORBIT) {
            // The moon first completes its turn.
            home = ceil(shape.first / 360 - 1e-6) * 360
            duration += LAST_TURN_MS * (home - shape.first) / 360
        }
        total = null
        seconds = null
        left = null
        blend = Blend(shape, now, duration)
        mode = Mode.COUNT
    }

    /** Back to the still form at once. Only while nobody can see it. */
    fun rest() {
        mode = Mode.STILL
        blend = null
        left = null
    }

    /** Another loader goes on with the same wait, but its loop starts from the beginning. */
    fun use(loader: Loader, now: Long) {
        if (loader == this.loader) return
        this.loader = loader
        blend = null
        home = 0.0
        loopCycle = 0.0
        loopStart = now
    }

    fun shape(now: Long, animated: Boolean): Shape {
        if (!animated) {
            if (mode != Mode.COUNT) return loader.still
            return loader.count(total?.let { (seconds ?: 0).toDouble() / it } ?: 0.0, home = 0.0)
        }
        val target = when (mode) {
            Mode.STILL -> loader.still
            Mode.LOOP -> loader.loop(loopCycle + (now - loopStart).toDouble() / loader.periodMs)
            Mode.COUNT -> loader.count(part(now), home)
        }
        val blend = blend ?: return target
        // The target moves on meanwhile.
        val x = Easing.MOVE.at((now - blend.start) / blend.duration)
        return Shape(
            blend.from.first + (target.first - blend.from.first) * x,
            blend.from.second + (target.second - blend.from.second) * x,
        )
    }

    /** Whether the next frame can look different from this one. */
    fun running(now: Long, animated: Boolean) = animated &&
        (mode == Mode.LOOP || blend.let { it != null && now < it.start + it.duration } || left.let { it != null && now < it.end })

    /** The part of the wait that is left, 0..1. */
    private fun part(now: Long) = left?.at(now) ?: 0.0

    private companion object {
        const val TO_LOOP_MS = 400.0
        const val TO_COUNT_MS = 600.0
        const val LAST_TURN_MS = 900.0
        const val GROW_MS = 400L
        const val SECOND_MS = 1_000L
    }
}
