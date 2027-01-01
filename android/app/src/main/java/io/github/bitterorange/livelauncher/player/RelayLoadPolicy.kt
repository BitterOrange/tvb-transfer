package io.github.bitterorange.livelauncher.player

import androidx.annotation.OptIn
import androidx.media3.common.C
import androidx.media3.common.util.UnstableApi
import androidx.media3.exoplayer.upstream.DefaultLoadErrorHandlingPolicy
import androidx.media3.exoplayer.upstream.LoadErrorHandlingPolicy
import io.github.bitterorange.livelauncher.device.NotBoundException
import io.github.bitterorange.livelauncher.network.AuthGate
import io.github.bitterorange.livelauncher.network.ForeignOriginException

/**
 * Media3 would retry a rejected login four times within seconds. Such errors go
 * straight to [PlaybackController]; only transient ones are retried in place.
 */
@OptIn(UnstableApi::class)
class RelayLoadPolicy(private val gate: AuthGate) : DefaultLoadErrorHandlingPolicy() {
    override fun getRetryDelayMsFor(info: LoadErrorHandlingPolicy.LoadErrorInfo): Long {
        val hopeless = generateSequence<Throwable>(info.exception) { it.cause }
            .any { it is ForeignOriginException || it is NotBoundException }
        if (hopeless) return C.TIME_UNSET
        return when (Failure.of(info.exception)) {
            // Two simultaneous logins elsewhere cause a one-second 429; ride it out.
            Failure.RATE_LIMITED -> gate.remainingMs()
                .takeIf { it <= SHORT_WAIT_MS && info.errorCount <= 3 }
                ?.plus(50) ?: C.TIME_UNSET
            // The same address keeps failing, so only a new master playlist helps.
            Failure.UNAUTHORIZED, Failure.STALE_ASSET, Failure.CLOCK, Failure.TLS -> C.TIME_UNSET
            else -> super.getRetryDelayMsFor(info)
        }
    }

    /** Never drop the only video or audio track because of a passing error. */
    override fun getFallbackSelectionFor(
        options: LoadErrorHandlingPolicy.FallbackOptions,
        info: LoadErrorHandlingPolicy.LoadErrorInfo,
    ): LoadErrorHandlingPolicy.FallbackSelection? = null

    private companion object {
        const val SHORT_WAIT_MS = 5_000L
    }
}
