package io.github.bitterorange.livelauncher.player

/**
 * Notices a player that cannot leave a quality that is too much for the network.
 * Media3 changes the quality only while it holds more than one whole segment.
 * Below that it goes on with the old one, stopping again and again. Preparing
 * the stream anew lets it choose freely.
 */
class StallWatch(private val now: () -> Long) {
    private var last: Long? = null

    /**
     * Call when the picture stops for want of data. Returns whether to prepare
     * the stream again. All rates are in bits per second.
     */
    fun onStall(playing: Int, lowest: Int, network: Long): Boolean {
        val previous = last
        last = now()
        if (previous == null || now() - previous > WINDOW_MS) return false
        // The same reserve that Media3 keeps when it chooses.
        val stuck = playing > lowest && network * RESERVE < playing
        if (stuck) reset()
        return stuck
    }

    fun reset() {
        last = null
    }

    private companion object {
        const val WINDOW_MS = 90_000L
        const val RESERVE = 0.7
    }
}
