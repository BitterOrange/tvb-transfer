package io.github.bitterorange.livelauncher.network

import java.io.IOException

/** A request was refused locally because the server asked us to wait. */
class GateClosedException(val reason: AuthGate.Reason) : IOException("waiting before the next login attempt")

/**
 * Shared brake for every HTTP request. The relay allows five failed logins per
 * address and minute, so after a 401 or 429 nothing may reach the server until
 * the wait is over, whichever loader, key press or wake-up asks for it.
 */
class AuthGate(
    private val store: Store,
    private val now: () -> Long,
    private val jitter: (Long) -> Long = { bound -> (Math.random() * bound).toLong() },
) {
    enum class Reason { UNAUTHORIZED, RATE_LIMITED }

    /** [limitedUntil] is never later than [until]. It outlives a longer wait after a rejection. */
    data class State(val reason: Reason?, val until: Long, val rejections: Int, val limitedUntil: Long = 0)

    /** Survives a crash restart, so a crash loop cannot spend the login budget. */
    interface Store {
        fun load(): State?
        fun save(state: State)
    }

    private var state = store.load() ?: State(null, 0, 0)

    @Synchronized
    fun check() {
        closedReason()?.let { throw GateClosedException(it) }
    }

    @Synchronized
    fun closedReason(): Reason? = state.reason?.takeIf { now() < state.until }

    @Synchronized
    fun remainingMs(): Long = if (state.reason == null) 0 else (state.until - now()).coerceAtLeast(0)

    /** The part of the wait that holds for every login, also for one that was not rejected. */
    @Synchronized
    fun limitedMs(): Long = (state.limitedUntil - now()).coerceAtLeast(0)

    @Synchronized
    fun onUnauthorized() {
        // Parallel requests rejected together are one failed login.
        if (state.reason == Reason.UNAUTHORIZED && remainingMs() > 0) return
        val rejections = state.rejections + 1
        val delay = UNAUTHORIZED_DELAYS_MS[(rejections - 1).coerceAtMost(UNAUTHORIZED_DELAYS_MS.lastIndex)]
        close(Reason.UNAUTHORIZED, delay + jitter(JITTER_MS), rejections)
    }

    @Synchronized
    fun onRateLimited(retryAfterSeconds: Long?) {
        val seconds = (retryAfterSeconds ?: DEFAULT_RETRY_AFTER_S).coerceIn(1, MAX_RETRY_AFTER_S)
        val delay = seconds * 1000 + jitter(JITTER_MS)
        if (now() + delay > state.limitedUntil) state = state.copy(limitedUntil = now() + delay)
        close(Reason.RATE_LIMITED, delay, state.rejections)
    }

    @Synchronized
    fun onAccepted() {
        // A late success from before the wait must not reopen the gate.
        if (remainingMs() == 0L && state != OPEN) update(OPEN)
    }

    /** Another login may be tried at once, but never during a rate limit. */
    @Synchronized
    fun onCredentialsChanged() {
        update(if (limitedMs() == 0L) OPEN else state.copy(reason = Reason.RATE_LIMITED, until = state.limitedUntil))
    }

    private fun close(reason: Reason, delay: Long, rejections: Int) {
        val until = now() + delay
        val longer = until > state.until || remainingMs() == 0L
        update(if (longer) State(reason, until, rejections, state.limitedUntil) else state)
    }

    private fun update(next: State) {
        state = next
        store.save(next)
    }

    private companion object {
        val OPEN = State(null, 0, 0)
        val UNAUTHORIZED_DELAYS_MS = longArrayOf(60_000, 120_000, 300_000)
        const val JITTER_MS = 2_000L
        const val DEFAULT_RETRY_AFTER_S = 60L
        const val MAX_RETRY_AFTER_S = 300L
    }
}
