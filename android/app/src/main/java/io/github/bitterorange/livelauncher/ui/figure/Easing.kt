package io.github.bitterorange.livelauncher.ui.figure

import android.animation.TimeInterpolator
import kotlin.math.abs
import kotlin.math.floor

/**
 * cubic-bezier(x1, y1, x2, y2) of CSS. Unlike PathInterpolator it also works in
 * plain unit tests and in the double precision of [LoaderModel].
 */
class Bezier(private val x1: Double, private val y1: Double, private val x2: Double, private val y2: Double) :
    TimeInterpolator {

    override fun getInterpolation(input: Float) = at(input.toDouble()).toFloat()

    fun at(x: Double): Double {
        if (x <= 0) return 0.0
        if (x >= 1) return 1.0
        var t = x
        for (step in 1..STEPS) {
            val slope = slope(t, x1, x2)
            if (abs(slope) < 1e-6) break
            t -= (value(t, x1, x2) - x) / slope
        }
        return value(t, y1, y2)
    }

    private fun value(t: Double, a: Double, b: Double) =
        ((1 - 3 * b + 3 * a) * t + (3 * b - 6 * a)) * t * t + 3 * a * t

    private fun slope(t: Double, a: Double, b: Double) =
        3 * (1 - 3 * b + 3 * a) * t * t + 2 * (3 * b - 6 * a) * t + 3 * a

    private companion object {
        /** Of Newton's method. */
        const val STEPS = 8
    }
}

/** The curves of android/design. */
object Easing {
    /** Something appears. */
    val ENTER = Bezier(0.2, 0.0, 0.0, 1.0)

    /** Something disappears while the layer around it stays. */
    val EXIT = Bezier(0.4, 0.0, 1.0, 1.0)

    /** A whole layer leaves and shows the picture. */
    val REVEAL = Bezier(0.0, 0.0, 0.2, 1.0)

    /** Something changes its place or its form. */
    val MOVE = Bezier(0.4, 0.0, 0.2, 1.0)

    /** Each half of a breath. */
    val BREATH = Bezier(0.45, 0.0, 0.55, 1.0)
}

/** 0 → 1 → 0 within one period, for a [cycle] counted from 0 without end. */
internal fun breath(cycle: Double): Double {
    val x = fraction(cycle)
    return if (x <= 0.5) Easing.BREATH.at(2 * x) else 1 - Easing.BREATH.at(2 * x - 1)
}

internal fun fraction(cycle: Double) = cycle - floor(cycle)
