package io.github.bitterorange.livelauncher.recovery

/**
 * Detects starts that die early, whatever killed them: an exception, a native
 * crash or an ANR. The system restarts a crashing HOME
 * app forever, so the app itself has to notice the loop. Counts starts and
 * never looks at the clock, which can jump after a power cut.
 */
class CrashGuard(private val store: Store) {
    interface Store {
        /** Must be on disk when this returns. */
        var unfinishedStarts: Int
    }

    private var marked = false

    val safeMode: Boolean get() = !marked && store.unfinishedStarts >= LIMIT

    /** How long the safe screen stays before one more try. */
    val safeModeDelayMs: Long
        get() = when (store.unfinishedStarts) {
            in 0..LIMIT -> 60_000L
            LIMIT + 1 -> 120_000L
            else -> 300_000L
        }

    /** Call before anything that might crash. */
    fun markStarting() {
        if (marked) return
        marked = true
        store.unfinishedStarts = (store.unfinishedStarts + 1).coerceAtMost(MAX)
    }

    /** The process survived [SURVIVAL_MS] on screen, or left it in good order. */
    fun markFinished() {
        marked = false
        if (store.unfinishedStarts != 0) store.unfinishedStarts = 0
    }

    companion object {
        /** Not tied to playback: an outage is no crash, and power may fail during one. */
        const val SURVIVAL_MS = 90_000L

        private const val LIMIT = 3
        private const val MAX = 100
    }
}
