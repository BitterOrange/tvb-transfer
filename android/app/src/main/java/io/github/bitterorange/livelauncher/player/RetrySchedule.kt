package io.github.bitterorange.livelauncher.player

/**
 * The single "not before" time that every retry trigger has to respect.
 * Knows nothing about Android; times are monotonic milliseconds.
 */
class RetrySchedule(private val now: () -> Long) {
    var failure: Failure? = null
        private set
    var consecutive = 0
        private set

    /** Start of the current run of failures, for "still not fixed" messages. */
    var failingSince = 0L
        private set
    private var notBefore = 0L

    val remainingMs: Long get() = (notBefore - now()).coerceAtLeast(0)

    /** Records a failure and returns the wait. [gateMs] is the login wait, if any. */
    fun onFailure(kind: Failure, gateMs: Long): Long {
        if (consecutive == 0) failingSince = now()
        val delays = when (kind) {
            Failure.STALE_ASSET, Failure.BEHIND_LIVE -> IMMEDIATE_FIRST_MS
            Failure.CLOCK -> CLOCK_MS
            Failure.TLS -> TLS_MS
            else -> NETWORK_MS
        }
        val own = delays[consecutive.coerceAtMost(delays.lastIndex)]
        failure = kind
        consecutive++
        notBefore = now() + maxOf(own, gateMs)
        return remainingMs
    }

    /** The cause seems gone. The login wait still applies. */
    fun shorten(gateMs: Long) {
        notBefore = minOf(notBefore, now() + gateMs)
    }

    fun onStable() {
        failure = null
        consecutive = 0
        notBefore = 0
    }

    private companion object {
        val NETWORK_MS = longArrayOf(2_000, 5_000, 10_000, 20_000, 30_000)
        val IMMEDIATE_FIRST_MS = longArrayOf(0, 5_000, 15_000, 30_000)
        val CLOCK_MS = longArrayOf(10_000)
        val TLS_MS = longArrayOf(30_000, 60_000)
    }
}
