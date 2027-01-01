package io.github.bitterorange.livelauncher.player

import android.content.Context
import android.net.ConnectivityManager
import android.net.Network
import android.os.Handler
import android.os.Looper
import android.os.Process
import android.os.SystemClock
import androidx.annotation.OptIn
import androidx.media3.common.AudioAttributes
import androidx.media3.common.C
import androidx.media3.common.Format
import androidx.media3.common.MediaItem
import androidx.media3.common.PlaybackException
import androidx.media3.common.Player
import androidx.media3.common.Timeline
import androidx.media3.common.TrackSelectionOverride
import androidx.media3.common.Tracks
import androidx.media3.common.util.UnstableApi
import androidx.media3.datasource.HttpDataSource
import androidx.media3.datasource.okhttp.OkHttpDataSource
import androidx.media3.exoplayer.ExoPlayer
import androidx.media3.exoplayer.analytics.AnalyticsListener
import androidx.media3.exoplayer.hls.HlsMediaSource
import androidx.media3.exoplayer.source.MediaLoadData
import androidx.media3.exoplayer.upstream.DefaultBandwidthMeter
import io.github.bitterorange.livelauncher.config.ServerConfig
import io.github.bitterorange.livelauncher.config.StoredConfig
import io.github.bitterorange.livelauncher.device.DeviceAnswerException
import io.github.bitterorange.livelauncher.device.DeviceSession
import io.github.bitterorange.livelauncher.device.KeyUnavailableException
import io.github.bitterorange.livelauncher.device.NotBoundException
import io.github.bitterorange.livelauncher.network.AuthGate
import io.github.bitterorange.livelauncher.network.RelayHttp
import io.github.bitterorange.livelauncher.network.sameOriginAs
import java.io.IOException
import java.util.concurrent.Executor
import java.util.concurrent.TimeoutException
import kotlin.reflect.KMutableProperty0
import okhttp3.Credentials
import okhttp3.HttpUrl
import okhttp3.OkHttpClient

/** What the screen should say. [failure] is null while things are merely slow. */
sealed interface PlaybackStatus {
    data object Idle : PlaybackStatus
    data object Playing : PlaybackStatus
    data object Connecting : PlaybackStatus
    data object Buffering : PlaybackStatus

    /** The first answer is not there yet; nobody has to do anything. */
    data object Starting : PlaybackStatus

    /** The television has to be bound by somebody with a phone. */
    data object NeedsSetup : PlaybackStatus

    /** The keystore does not answer, so nobody knows whether the television is bound. */
    data object KeystoreSilent : PlaybackStatus
    data class Waiting(val failure: Failure, val seconds: Int, val failingForMs: Long) : PlaybackStatus
}

/**
 * Owns the only player in the process and is the only place that decides when to
 * try again. Everything runs on the main thread.
 */
@OptIn(UnstableApi::class)
class PlaybackController(
    private val context: Context,
    private val gate: AuthGate,
    private val session: DeviceSession,
    /** Remembers over restarts whether the server knew this device. */
    private val bound: KMutableProperty0<Boolean>,
    /** Remembers over restarts whether the old password was of no use the last time. */
    private val passwordFails: KMutableProperty0<Boolean>,
    /** The address and password from before devices were bound. */
    private val loadConfig: () -> StoredConfig,
    /** For keystore work and other short tasks, never for the network. */
    private val background: Executor,
    private val audioPreference: () -> AudioPreference?,
    private val baseClient: OkHttpClient,
    private val buildPlayer: (Context) -> ExoPlayer = { ExoPlayer.Builder(it, VideoRenderers(it)).build() },
    /** The keystore never answered. Only a new process gets a new connection to it. */
    private val onHung: () -> Unit = { Process.killProcess(Process.myPid()) },
) {
    fun interface Listener {
        fun onPlaybackChanged()
    }

    private val now: () -> Long = SystemClock::elapsedRealtime
    private val handler = Handler(Looper.getMainLooper())
    private val schedule = RetrySchedule(now)
    private val listeners = LinkedHashSet<Listener>()

    /**
     * Started activities, oldest first. Android can briefly run two MainActivity
     * instances (an ordinary task and a HOME task). The old one stops after the
     * new one has started, which must not stop the shared player.
     */
    private val owners = LinkedHashSet<Any>()

    var player: ExoPlayer? = null
        private set
    var status: PlaybackStatus = PlaybackStatus.Idle
        private set

    /**
     * Since when the player has been buffering while [status] is still Playing;
     * otherwise [C.TIME_UNSET]. Known long before the status changes.
     */
    var stalledSince = C.TIME_UNSET
        private set

    /** When a television without a binding was found to have one; otherwise [C.TIME_UNSET]. */
    var boundAt = C.TIME_UNSET
        private set
    var lastErrorSummary: String = ""
        private set

    private class Access(val url: HttpUrl, val client: OkHttpClient, val isToken: Boolean)

    /** How the server is reached; null until that has been decided, and after the old password was refused. */
    private var access: Access? = null

    /** Outdates answers that are still on their way. */
    private var generation = 0

    /** The start of playback is being prepared. */
    private var loading = false
    private var attemptActive = false

    /** A token is being asked for, at a start or while something plays. */
    private var asking = false
    private var askedAt = 0L
    private var configFailures = 0
    private var configLoadSince = C.TIME_UNSET
    private var setupSince = C.TIME_UNSET

    /** When the server last said that it does not know this device. */
    private var unboundAt = C.TIME_UNSET

    /** An old address that leads nowhere is not tried again before. */
    private var oldServerRetryAt = 0L

    /** The next try while nothing can be played and no [schedule] applies. */
    private var recheckAt = 0L

    private var lastPosition = C.TIME_UNSET
    private var lastProgressAt = 0L

    /** When the player last had a picture to show. Movement is seen only by the next tick. */
    private var readyAt = 0L
    private var progressSince = C.TIME_UNSET
    private var suppressedSince = C.TIME_UNSET
    private val period = Timeline.Period()

    private val stalls = StallWatch(now)
    private var videoBitrate = Format.NO_VALUE

    fun addListener(listener: Listener) {
        listeners += listener
    }

    fun removeListener(listener: Listener) {
        listeners -= listener
    }

    /** Call from onStart. */
    fun start(owner: Any) {
        val first = owners.isEmpty()
        owners += owner
        if (first) {
            registerNetworkCallback()
            handler.post(ticker)
        }
        ensurePlaying()
    }

    /**
     * Call from onStop. Playback ends only when no activity is left on screen;
     * returns whether that was the case.
     */
    fun stop(owner: Any): Boolean {
        if (!owners.remove(owner) || owners.isNotEmpty()) return false
        handler.removeCallbacksAndMessages(null)
        unregisterNetworkCallback()
        forgetAnswers()
        session.abandon()
        setupSince = C.TIME_UNSET
        releasePlayer()
        // Sockets do not survive standby; do not wait for them to time out.
        dropConnections()
        setStatus(PlaybackStatus.Idle)
        return true
    }

    /** Safe to call at any time: does nothing while playing or waiting. */
    fun ensurePlaying() {
        if (owners.isEmpty() || loading) return
        if (attemptActive) {
            player?.playWhenReady = true
            return
        }
        if (maxOf(schedule.remainingMs, gateMs()) > 0) {
            if (schedule.failure == null) {
                // The process restarted during a login wait.
                schedule.onFailure(gateFailure(), gateMs())
            }
            showWaiting()
            return
        }
        attempt()
    }

    /** Somebody is about to bind this television and waits for the result. */
    fun expectBinding() {
        if (owners.isEmpty() || loading || asking || now() - askedAt < SETUP_RECHECK_MS) return
        if (access?.isToken == false) ask() else if (status == PlaybackStatus.NeedsSetup) ensurePlaying()
    }

    /** The clock was set; a certificate problem may be gone. */
    fun onClockChanged() {
        if (schedule.failure == Failure.CLOCK) retrySooner()
    }

    fun audioTracks(): List<AudioTrack> = audioGroups().map { it.track }

    fun selectedAudio(): AudioTrack? = audioGroups().firstOrNull { it.group.isTrackSelected(it.trackIndex) }?.track

    /** Applies the stored preference to the running stream. */
    fun applyAudioPreference() {
        val current = player ?: return
        val groups = audioGroups()
        val chosen = audioPreference()?.resolve(groups.map { it.track })
        val parameters = current.trackSelectionParameters.buildUpon().clearOverridesOfType(C.TRACK_TYPE_AUDIO)
        if (chosen != null) {
            val match = groups.first { it.track == chosen }
            parameters.addOverride(TrackSelectionOverride(match.group.mediaTrackGroup, match.trackIndex))
        }
        val next = parameters.build()
        if (next != current.trackSelectionParameters) current.trackSelectionParameters = next
    }

    private class AudioEntry(val group: Tracks.Group, val trackIndex: Int, val track: AudioTrack)

    private fun audioGroups(): List<AudioEntry> {
        val entries = ArrayList<AudioEntry>()
        for (group in player?.currentTracks?.groups.orEmpty()) {
            if (group.type != C.TRACK_TYPE_AUDIO) continue
            for (i in 0 until group.length) {
                val format = group.getTrackFormat(i)
                val isDefault = format.selectionFlags and C.SELECTION_FLAG_DEFAULT != 0
                val track = AudioTrack(format.label.orEmpty(), format.language.orEmpty(), isDefault, entries.size)
                entries += AudioEntry(group, i, track)
            }
        }
        return entries
    }

    private fun attempt() {
        access?.let { return open(it) }
        loading = true
        if (!asking) ask()
        showLoading()
    }

    /** A refused login is no reason to wait with the question for a token. */
    private fun gateMs(): Long =
        if (access == null && gate.closedReason() == AuthGate.Reason.UNAUTHORIZED) gate.limitedMs() else gate.remainingMs()

    /** Without this a slow answer would look like a dead, black screen. */
    private fun showLoading() = setStatus(
        when (status) {
            PlaybackStatus.Idle -> PlaybackStatus.Starting
            PlaybackStatus.Starting, PlaybackStatus.NeedsSetup, PlaybackStatus.KeystoreSilent -> status
            else -> PlaybackStatus.Connecting
        },
    )

    /** Asks for a token. Never disturbs what is on the screen. */
    private fun ask() {
        asking = true
        askedAt = now()
        val expected = generation
        val old = session.token
        baseClient.dispatcher.executorService.execute {
            val error = try {
                session.renew(old)
                null
            } catch (error: IOException) {
                error
            }
            handler.post { if (generation == expected) onAnswer(error) }
        }
    }

    private fun onAnswer(error: IOException?) {
        asking = false
        when {
            error == null -> onBound()
            error is NotBoundException -> onUnbound()
            // Something plays or the old password is being read; there is time to ask again.
            !loading || configLoadSince != C.TIME_UNSET -> Unit
            bound.get() -> loginFailed(error)
            else -> loadOldConfig(error)
        }
    }

    private fun onBound() {
        // A refusal of the old password says nothing about the token.
        if (!bound.get()) {
            gate.onCredentialsChanged()
            boundAt = now()
        }
        remember(true)
        if (access?.isToken == true) return
        forgetAnswers() // The old password may still be on its way.
        schedule.onStable()
        access = Access(
            session.origin.newBuilder().encodedPath("/hls/live.m3u8").build(),
            RelayHttp.client(session.origin, session::authorization, gate, baseClient),
            isToken = true,
        )
        configFailures = 0
        attemptActive = false
        ensurePlaying()
    }

    private fun onUnbound() {
        remember(false)
        unboundAt = now()
        if (access?.isToken == false) return // The old password still plays.
        forgetAnswers()
        access = null
        schedule.onStable() // The server answers, so earlier troubles are over.
        releasePlayer()
        loadOldConfig(null)
    }

    /** [cause] tells why there is no token; null if the server does not know this device. */
    private fun loadOldConfig(cause: IOException?) {
        loading = true
        configLoadSince = now()
        showLoading()
        val expected = generation
        background.execute {
            val stored = loadConfig()
            handler.post { if (generation == expected) onConfigLoaded(stored, cause) }
        }
    }

    private fun onConfigLoaded(stored: StoredConfig, cause: IOException?) {
        loading = false
        configLoadSince = C.TIME_UNSET
        // A password that was just refused is as good as none until the gate opens again.
        val refused = gate.closedReason() == AuthGate.Reason.UNAUTHORIZED || now() < oldServerRetryAt
        when {
            stored is StoredConfig.Ready && !refused -> usePassword(stored.config)
            cause != null -> loginFailed(cause)
            // The device key works. A password that stays unreadable must not hide that somebody has to bind.
            stored is StoredConfig.Unavailable && configFailures < KEYSTORE_TRIES - 1 -> keystoreFailed(stored.cause)
            else -> {
                if (stored !is StoredConfig.Unavailable) configFailures = 0
                askForBinding()
            }
        }
    }

    private fun usePassword(config: ServerConfig) {
        configFailures = 0
        val basic = Credentials.basic(config.username, config.password, Charsets.UTF_8)
        val client = RelayHttp.client(config.url, { rejected -> basic.takeIf { rejected == null } }, gate, baseClient)
        access = Access(config.url, client, isToken = false)
        ensurePlaying()
    }

    private fun askForBinding() {
        if (setupSince == C.TIME_UNSET) setupSince = now()
        recheckAt = now() + setupRecheckMs()
        setStatus(PlaybackStatus.NeedsSetup)
        notifyListeners() // The device may have a new key since the last time.
    }

    private fun setupRecheckMs() = if (now() - setupSince < SETUP_FAST_MS) SETUP_RECHECK_MS else SLOW_RECHECK_MS

    private fun loginFailed(error: IOException) {
        loading = false
        if (error is KeyUnavailableException) keystoreFailed(error) else recover(Failure.of(error), error)
    }

    private fun keystoreFailed(error: Exception) {
        lastErrorSummary = summarize(Failure.OTHER, error)
        recheckAt = now() + CONFIG_RETRY_MS[configFailures.coerceAtMost(CONFIG_RETRY_MS.lastIndex)]
        configFailures++
        // Keep trying, but do not promise a recovery that may never come.
        if (configFailures >= KEYSTORE_TRIES) setStatus(PlaybackStatus.KeystoreSilent) else showLoading()
    }

    private fun remember(value: Boolean) {
        if (bound.get() != value) bound.set(value)
    }

    private fun forgetAnswers() {
        generation++
        asking = false
        loading = false
        configLoadSince = C.TIME_UNSET
    }

    private fun open(access: Access) {
        val current = player ?: createPlayer().also { player = it }
        val item = MediaItem.Builder()
            .setUri(access.url.toString())
            // Fixed speed: the relay already chooses a safe distance to live.
            .setLiveConfiguration(
                MediaItem.LiveConfiguration.Builder().setMinPlaybackSpeed(1f).setMaxPlaybackSpeed(1f).build(),
            )
            .build()
        val source = HlsMediaSource.Factory(OkHttpDataSource.Factory(access.client))
            .setLoadErrorHandlingPolicy(RelayLoadPolicy(gate))
            .createMediaSource(item)
        attemptActive = true
        lastPosition = C.TIME_UNSET
        lastProgressAt = now()
        progressSince = C.TIME_UNSET
        suppressedSince = C.TIME_UNSET
        stalls.reset()
        // A new source always fetches the master again, with a new start point
        // and freshly signed segment addresses.
        current.setMediaSource(source, /* resetPosition = */ true)
        current.playWhenReady = true
        current.prepare()
        refreshStatus()
        notifyListeners()
    }

    private fun createPlayer(): ExoPlayer = buildPlayer(context).apply {
        setAudioAttributes(
            AudioAttributes.Builder().setUsage(C.USAGE_MEDIA).setContentType(C.AUDIO_CONTENT_TYPE_MOVIE).build(),
            /* handleAudioFocus = */ true,
        )
        addListener(object : Player.Listener {
            override fun onPlayerError(error: PlaybackException) {
                val causes = generateSequence<Throwable>(error) { it.cause }.take(16)
                val silent = causes.firstNotNullOfOrNull { it as? KeyUnavailableException }
                when {
                    causes.any { it is NotBoundException } -> if (attemptActive) onUnbound()
                    silent != null -> if (attemptActive) onKeyUnavailable(silent)
                    else -> fail(Failure.of(error), error)
                }
            }
            override fun onPlaybackStateChanged(playbackState: Int) {
                if (playbackState == Player.STATE_READY) {
                    readyAt = now()
                    setStalled(C.TIME_UNSET)
                } else if (playbackState == Player.STATE_BUFFERING && attemptActive &&
                    status == PlaybackStatus.Playing && stalledSince == C.TIME_UNSET
                ) {
                    setStalled(now())
                }
                if (playbackState == Player.STATE_BUFFERING && progressSince != C.TIME_UNSET && isTooMuch()) {
                    access?.let { return open(it) }
                }
                refreshStatus()
            }
            override fun onTracksChanged(tracks: Tracks) {
                applyAudioPreference()
                notifyListeners()
            }
        })
        addAnalyticsListener(object : AnalyticsListener {
            override fun onDownstreamFormatChanged(eventTime: AnalyticsListener.EventTime, mediaLoadData: MediaLoadData) {
                val format = mediaLoadData.trackFormat ?: return
                if (mediaLoadData.trackType != C.TRACK_TYPE_AUDIO) videoBitrate = format.bitrate
            }
        })
    }

    /** The picture has just stopped. Tells whether only a new start leads to a lower quality. */
    private fun isTooMuch(): Boolean {
        val offered = player?.currentTracks?.groups.orEmpty().filter { it.type == C.TRACK_TYPE_VIDEO }
            .flatMap { group -> (0 until group.length).filter(group::isTrackSupported).map { group.getTrackFormat(it).bitrate } }
        val lowest = offered.filter { it != Format.NO_VALUE }.minOrNull() ?: return false
        return stalls.onStall(videoBitrate, lowest, DefaultBandwidthMeter.getSingletonInstance(context).bitrateEstimate)
    }

    private fun fail(kind: Failure, error: Throwable?) {
        if (!attemptActive) return
        val old = access?.takeIf { !it.isToken }
        val gone = old != null && isGone(old, kind, error)
        if (gone) oldServerRetryAt = now() + SLOW_RECHECK_MS
        if (old != null && (gone || kind == Failure.UNAUTHORIZED)) {
            // The next answer about this device tells whether it has to be bound.
            if (!passwordFails.get()) passwordFails.set(true)
            lastErrorSummary = summarize(kind, error)
            dropAccess()
            ensurePlaying()
        } else {
            recover(kind, error)
        }
    }

    /** The old address may no longer exist, while the server of this app answers. */
    private fun isGone(old: Access, kind: Failure, error: Throwable?): Boolean {
        if (old.url.sameOriginAs(session.origin)) return false
        val possible = when (kind) {
            Failure.NETWORK, Failure.TLS, Failure.STUCK -> true
            Failure.STALE_ASSET -> true // 403; from a relay only right after a restart.
            Failure.SERVER -> {
                // A relay without a signal answers 5xx, and that passes.
                val refusal = generateSequence(error) { it.cause }.take(16)
                    .firstNotNullOfOrNull { it as? HttpDataSource.InvalidResponseCodeException }
                refusal == null || refusal.responseCode < 500
            }
            else -> false
        }
        return possible && (passwordFails.get() || schedule.failure != null && unboundAt >= schedule.failingSince)
    }

    /** The token has ended and the keystore gives no signature for a new one. */
    private fun onKeyUnavailable(error: KeyUnavailableException) {
        dropAccess()
        loginFailed(error)
    }

    private fun dropAccess() {
        access = null
        attemptActive = false
        player?.stop()
    }

    private fun recover(kind: Failure, error: Throwable?) {
        attemptActive = false
        lastErrorSummary = summarize(kind, error)
        schedule.onFailure(kind, gateMs())
        if (kind == Failure.DECODER || kind == Failure.OTHER || kind == Failure.STUCK) {
            releasePlayer() // A new player also gets new decoders and surfaces.
        } else {
            player?.stop()
        }
        if (kind == Failure.STUCK || kind == Failure.NETWORK) dropConnections()
        ensurePlaying()
    }

    private fun dropConnections() = background.execute { baseClient.connectionPool.evictAll() }

    private fun gateFailure(): Failure = if (gate.limitedMs() > 0) Failure.RATE_LIMITED else Failure.UNAUTHORIZED

    private fun retrySooner() {
        if (owners.isEmpty() || attemptActive || loading) return
        schedule.shorten(gateMs())
        ensurePlaying()
    }

    private val ticker = object : Runnable {
        override fun run() {
            tick()
            if (owners.isNotEmpty()) handler.postDelayed(this, TICK_MS)
        }
    }

    private fun tick() {
        val configLoadMs = if (configLoadSince == C.TIME_UNSET) 0 else now() - configLoadSince
        val playable = status == PlaybackStatus.Playing || access?.isToken == false
        if (configLoadMs >= HUNG_MS || session.keystoreBusyMs >= HUNG_MS && !playable) return onHung()
        if (loading && configLoadSince == C.TIME_UNSET && !bound.get() && session.keystoreBusyMs >= KEY_PATIENCE_MS) {
            loadOldConfig(KeyUnavailableException(TimeoutException())) // A later answer still counts.
        }
        askInBackground()
        val current = player
        if (!attemptActive || current == null) {
            // A keystore that failed at boot may have been read as "no password",
            // so everything is looked at again while the binding screen is shown.
            if (status is PlaybackStatus.Waiting || access == null && now() >= recheckAt) ensurePlaying()
            return
        }
        val time = now()
        val position = periodPosition(current)
        val suppressed = current.playbackSuppressionReason != Player.PLAYBACK_SUPPRESSION_REASON_NONE
        if (!suppressed) {
            suppressedSince = C.TIME_UNSET
        } else if (suppressedSince == C.TIME_UNSET) {
            suppressedSince = time
        }
        val patient = suppressed && time - suppressedSince < SUPPRESSED_MS
        val moved = !suppressed && current.playbackState == Player.STATE_READY &&
            lastPosition != C.TIME_UNSET && position > lastPosition
        if (moved) {
            lastProgressAt = time
            setupSince = C.TIME_UNSET
            if (access?.isToken == false && passwordFails.get()) passwordFails.set(false)
            if (progressSince == C.TIME_UNSET) progressSince = time
            if (time - progressSince >= STABLE_MS) schedule.onStable()
        } else if (patient) {
            lastProgressAt = time // Interrupted by the system, for example by the assistant.
        } else if (time - lastProgressAt >= QUIET_MS) {
            progressSince = C.TIME_UNSET
        }
        lastPosition = position
        // Another app took the sound and did not give it back. This device has
        // only one job, so ask for it again; setting the flag does that.
        if (!current.playWhenReady || (suppressed && !patient)) current.playWhenReady = true
        if (time - lastProgressAt >= STUCK_MS) fail(Failure.STUCK, null) else refreshStatus()
    }

    /** For a renewal in time, or for the end of the old password. A start asks by itself. */
    private fun askInBackground() {
        val current = access ?: return
        if (asking) return
        val due = if (current.isToken) {
            attemptActive && session.isRenewalDue && now() - askedAt >= RENEWAL_RETRY_MS
        } else {
            now() - askedAt >= if (status == PlaybackStatus.NeedsSetup) setupRecheckMs() else SLOW_RECHECK_MS
        }
        if (due) ask()
    }

    /**
     * The position a viewer would call progress. The plain live position is
     * relative to a window that moves with every playlist, even for a still image.
     */
    private fun periodPosition(current: ExoPlayer): Long {
        val timeline = current.currentTimeline
        if (timeline.isEmpty) return C.TIME_UNSET
        return current.currentPosition - timeline.getPeriod(current.currentPeriodIndex, period).positionInWindowMs
    }

    private fun refreshStatus() {
        if (!attemptActive) return
        val current = player ?: return
        val stalledFor = now() - maxOf(lastProgressAt, readyAt)
        setStatus(
            when {
                current.playbackState == Player.STATE_READY && stalledFor < QUIET_MS -> PlaybackStatus.Playing
                // The old password is tried again; most likely it is refused again.
                status == PlaybackStatus.NeedsSetup && access?.isToken == false -> PlaybackStatus.NeedsSetup
                // Short gaps need no message; long ones do.
                stalledFor < QUIET_MS && status == PlaybackStatus.Playing -> PlaybackStatus.Playing
                lastPosition != C.TIME_UNSET -> PlaybackStatus.Buffering
                else -> PlaybackStatus.Connecting
            },
        )
    }

    private fun showWaiting() {
        val wait = maxOf(schedule.remainingMs, gateMs())
        val seconds = ((wait + 999) / 1000).toInt()
        setStatus(PlaybackStatus.Waiting(schedule.failure ?: Failure.OTHER, seconds, now() - schedule.failingSince))
    }

    private fun setStatus(next: PlaybackStatus) {
        if (next == status) return
        status = next
        if (next != PlaybackStatus.Playing) stalledSince = C.TIME_UNSET
        notifyListeners()
    }

    private fun setStalled(since: Long) {
        if (since == stalledSince) return
        stalledSince = since
        notifyListeners()
    }

    private fun notifyListeners() = listeners.toList().forEach { it.onPlaybackChanged() }

    private fun releasePlayer() {
        attemptActive = false
        val old = player ?: return
        player = null
        notifyListeners() // Views let go of the player before it is released.
        old.release()
    }

    private var networkCallback: ConnectivityManager.NetworkCallback? = null

    private fun registerNetworkCallback() {
        val callback = object : ConnectivityManager.NetworkCallback() {
            override fun onAvailable(network: Network) {
                oldServerRetryAt = 0
                if (schedule.failure == Failure.NETWORK || schedule.failure == Failure.CLOCK) retrySooner()
            }
        }
        try {
            context.getSystemService(ConnectivityManager::class.java).registerDefaultNetworkCallback(callback, handler)
            networkCallback = callback
        } catch (_: RuntimeException) {
            // Retries still run on their own schedule.
        }
    }

    private fun unregisterNetworkCallback() {
        val callback = networkCallback ?: return
        networkCallback = null
        context.getSystemService(ConnectivityManager::class.java).unregisterNetworkCallback(callback)
    }

    companion object {
        private const val TICK_MS = 1_000L
        private const val QUIET_MS = 4_000L
        private const val STUCK_MS = 45_000L
        private const val STABLE_MS = 60_000L
        private const val SUPPRESSED_MS = 30_000L
        private const val HUNG_MS = 30_000L
        private const val KEY_PATIENCE_MS = 5_000L
        private const val KEYSTORE_TRIES = 5
        private const val RENEWAL_RETRY_MS = 30_000L
        private const val SETUP_RECHECK_MS = 10_000L
        private const val SETUP_FAST_MS = 15 * 60_000L
        private const val SLOW_RECHECK_MS = 60_000L
        private val CONFIG_RETRY_MS = longArrayOf(1_000, 2_000, 5_000, 15_000, 30_000)

        /** Class names and codes only; messages can contain signed addresses. */
        internal fun summarize(kind: Failure, error: Throwable?): String {
            val code = (error as? PlaybackException)?.errorCodeName
            val root = error?.let { generateSequence(it) { cause -> cause.cause }.take(16).last() }
            val answer = (root as? DeviceAnswerException)?.code
            return listOfNotNull(kind.name, code, root?.javaClass?.simpleName, answer).joinToString(" / ")
        }
    }
}
