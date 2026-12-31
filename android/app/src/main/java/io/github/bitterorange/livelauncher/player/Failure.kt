package io.github.bitterorange.livelauncher.player

import androidx.annotation.OptIn
import androidx.media3.common.PlaybackException
import androidx.media3.common.util.UnstableApi
import androidx.media3.datasource.HttpDataSource
import androidx.media3.exoplayer.hls.playlist.HlsPlaylistTracker
import androidx.media3.exoplayer.source.BehindLiveWindowException
import io.github.bitterorange.livelauncher.device.DeviceAnswerException
import io.github.bitterorange.livelauncher.device.KeyUnavailableException
import io.github.bitterorange.livelauncher.network.AuthGate
import io.github.bitterorange.livelauncher.network.GateClosedException
import java.io.EOFException
import java.io.IOException
import java.net.SocketException
import java.net.SocketTimeoutException
import java.security.cert.CertPathValidatorException
import java.security.cert.CertificateNotYetValidException
import javax.net.ssl.SSLHandshakeException
import javax.net.ssl.SSLPeerUnverifiedException

enum class Failure {
    NETWORK,
    SERVER,
    UNAUTHORIZED,
    RATE_LIMITED,

    /** Signed segment addresses die with a relay restart; a new master fixes it. */
    STALE_ASSET,
    BEHIND_LIVE,

    /** Playback stopped moving, or the server keeps sending the same playlist. */
    STUCK,

    /** The certificate is not valid yet: the TV clock is still wrong. */
    CLOCK,
    TLS,
    DECODER,
    OTHER,
    ;

    companion object {
        /** Error codes are too coarse for this, so the whole cause chain is read. */
        @OptIn(UnstableApi::class)
        fun of(error: Throwable): Failure {
            val chain = generateSequence(error) { it.cause }.take(16).toList()
            for (cause in chain) {
                when (cause) {
                    is GateClosedException -> return when (cause.reason) {
                        AuthGate.Reason.UNAUTHORIZED -> UNAUTHORIZED
                        AuthGate.Reason.RATE_LIMITED -> RATE_LIMITED
                    }
                    is HttpDataSource.InvalidResponseCodeException -> return when (cause.responseCode) {
                        401 -> UNAUTHORIZED
                        429 -> RATE_LIMITED
                        403 -> STALE_ASSET
                        else -> SERVER
                    }
                    is DeviceAnswerException -> return SERVER
                    is KeyUnavailableException -> return OTHER
                    is BehindLiveWindowException, is HlsPlaylistTracker.PlaylistResetException -> return BEHIND_LIVE
                    is HlsPlaylistTracker.PlaylistStuckException -> return STUCK
                    is CertificateNotYetValidException -> return CLOCK
                    is CertPathValidatorException ->
                        if (cause.reason == CertPathValidatorException.BasicReason.NOT_YET_VALID) return CLOCK
                }
            }
            if (chain.any { it is SSLHandshakeException || it is SSLPeerUnverifiedException }) {
                // A connection cut during the handshake is a network problem.
                val cut = chain.any { it is EOFException || it is SocketException || it is SocketTimeoutException }
                return if (cut) NETWORK else TLS
            }
            val code = (error as? PlaybackException)?.errorCode
            return when {
                code == PlaybackException.ERROR_CODE_BEHIND_LIVE_WINDOW -> BEHIND_LIVE
                code != null && code in 3000..3999 -> SERVER // Unreadable playlist or segment.
                code != null && code in 4000..5999 -> DECODER // Decoder and audio output.
                chain.any { it is IOException } -> NETWORK
                else -> OTHER
            }
        }
    }
}
