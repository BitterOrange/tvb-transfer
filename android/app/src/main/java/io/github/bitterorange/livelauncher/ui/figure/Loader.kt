package io.github.bitterorange.livelauncher.ui.figure

import kotlin.math.max
import kotlin.math.min
import kotlin.random.Random

/** What a loader shows at one instant. The meaning of the numbers depends on the [Loader]. */
data class Shape(val first: Double, val second: Double = 0.0)

/**
 * The three loaders. Each one is a function from time to a [Shape]: it repeats
 * while the app works, and shrinks with the time left during a countdown.
 */
enum class Loader(val periodMs: Long, val still: Shape) {
    /** A moon on its orbit. Angle of the moon in degrees, without end; length of its tail, 1 is the whole ring. */
    ORBIT(3_200, Shape(0.0, 1.0)) {
        override fun loop(cycle: Double) = Shape(360 * cycle, 0.25)
        override fun count(left: Double, home: Double) = Shape(home, 0.25 + 0.5 * left)
        override fun cycleOf(shape: Shape) = shape.first / 360
    },

    /** A line of tide below the moon. Start and end of the drawn part of the line. */
    TIDE(5_600, Shape(0.0, 1.0)) {
        override fun loop(cycle: Double): Shape {
            val x = 2 * fraction(cycle)
            return Shape(max(0.0, x - 1), min(1.0, x))
        }

        override fun count(left: Double, home: Double) = Shape(0.0, 0.25 + 0.75 * left)
        override fun cycleOf(shape: Shape) =
            if (shape.first > 0.002) 0.5 + shape.first / 2 else shape.second / 2
    },

    /** The phases of the moon. Edge of the lit part: 0.5 is a crescent, 0 half a moon, -1 a full one. */
    PHASE(6_400, Shape(-1.0)) {
        override fun loop(cycle: Double) = Shape(0.5 - 1.5 * breath(cycle))
        override fun count(left: Double, home: Double) = Shape(0.5 - 1.5 * left)
        override fun cycleOf(shape: Shape) = if (shape.first < -0.25) 0.5 else 0.0
    }, ;

    /** The shape after [cycle] periods. */
    abstract fun loop(cycle: Double): Shape

    /** The shape with the part [left] of a wait to go, 0..1. The orbit rests at the angle [home]. */
    abstract fun count(left: Double, home: Double): Shape

    /** From where in the loop to go on after [shape]. */
    abstract fun cycleOf(shape: Shape): Double
}

/** The loader chosen in the maintenance menu. */
enum class LoaderChoice(val key: String, val loader: Loader?) {
    ORBIT("orbit", Loader.ORBIT),
    TIDE("tide", Loader.TIDE),
    PHASE("phase", Loader.PHASE),
    RANDOM("random", null), ;

    /** The loader for a new wait. A random one always differs from the [last] one. */
    fun next(last: Loader, random: Random = Random): Loader =
        loader ?: Loader.entries.filter { it != last }.random(random)

    companion object {
        /** Anything unknown means the default. */
        fun of(key: String?) = entries.find { it.key == key } ?: ORBIT
    }
}
