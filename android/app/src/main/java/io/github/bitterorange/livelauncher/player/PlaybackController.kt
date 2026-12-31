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
import androidx.media3.common.MediaItem
import androidx.media3.common.PlaybackException
import androidx.media3.common.Player
import androidx.media3.common.Timeline
import androidx.media3.common.TrackSelectionOverride
import androidx.media3.common.Tracks
import androidx.media3.common.util.UnstableApi
import androidx.media3.datasource.okhttp.OkHttpDataSource
import androidx.media3.exoplayer.ExoPlayer
import androidx.media3.exoplayer.hls.HlsMediaSource
import io.github.bitterorange.livelauncher.config.ServerConfig
import io.github.bitterorange.livelauncher.config.StoredConfig
import io.github.bitterorange.livelauncher.network.AuthGate
import io.github.bitterorange.livelauncher.network.RelayHttp
import java.util.concurrent.Executor
import okhttp3.OkHttpClient

/** What the screen should say. [failure] is null while things are merely slow. */
sealed interface PlaybackStatus {
    data object Idle : PlaybackStatus
    data object Playing : PlaybackStatus
    data object Connecting : PlaybackStatus
    data object Buffering : PlaybackStatus

    /** Stored settings cannot be read right now; nobody has to do anything. */
    data object Starting : PlaybackStatus
    data object NeedsSetup : PlaybackStatus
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
    private val loadConfig: () -> StoredConfig,
    private val background: Executor,
    private val audioPreference: () -> AudioPreference?,
    private val baseClient: OkHttpClient = OkHttpClient(),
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
    var lastErrorSummary: String = ""
        private set
    var configuredHost: String = ""
        private set

    private var client: OkHttpClient? = null
    private var activeConfig: ServerConfig? = null

    /** Outdates results of configuration loads that are still running. */
    private var generation = 0
    private var loadingConfig = false
    private var attemptActive = false
    private var configFailures = 0
    private var loadStartedAt = 0L

    private var lastPosition = C.TIME_UNSET
    private var lastProgressAt = 0L
    private var progressSince = C.TIME_UNSET
    private var suppressedSince = C.TIME_UNSET
    private val period = Timeline.Period()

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
        generation++
        loadingConfig = false
        releasePlayer()
        // Sockets do not survive standby; do not wait for them to time out.
        client?.let { stale -> background.execute { stale.connectionPool.evictAll() } }
        setStatus(PlaybackStatus.Idle)
        return true
    }

    /** Safe to call at any time: does nothing while playing or waiting. */
    fun ensurePlaying() {
        if (owners.isEmpty() || loadingConfig) return
        if (attemptActive) {
            player?.playWhenReady = true
            return
        }
        val wait = maxOf(schedule.remainingMs, gate.remainingMs())
        if (wait > 0) {
            if (schedule.failure == null) {
                // The process restarted during a login wait.
                schedule.onFailure(gateFailure(), gate.remainingMs())
            }
            showWaiting()
            return
        }
        attempt()
    }

    fun onConfigSaved() {
        generation++
        loadingConfig = false
        activeConfig = null
        client = null
        configFailures = 0
        schedule.onStable()
        releasePlayer()
        ensurePlaying()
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
        val known = activeConfig
        if (known != null) {
            open(known)
            return
        }
        // Without this a slow keystore would look like a dead, black screen.
        if (status == PlaybackStatus.Idle) setStatus(PlaybackStatus.Starting)
        loadingConfig = true
        loadStartedAt = now()
        val expected = ++generation
        background.execute {
            val stored = loadConfig()
            handler.post { if (generation == expected) onConfigLoaded(stored) }
        }
    }

    private fun onConfigLoaded(stored: StoredConfig) {
        loadingConfig = false
        when (stored) {
            is StoredConfig.Ready -> {
                configFailures = 0
                activeConfig = stored.config
                configuredHost = stored.config.url.host
                client = RelayHttp.client(stored.config, gate, baseClient)
                open(stored.config)
            }
            is StoredConfig.Unavailable -> {
                lastErrorSummary = stored.cause.javaClass.simpleName
                val delay = CONFIG_RETRY_MS[configFailures.coerceAtMost(CONFIG_RETRY_MS.lastIndex)]
                configFailures++
                // Keep trying, but do not promise a recovery that may never come.
                setStatus(if (configFailures < 5) PlaybackStatus.Starting else PlaybackStatus.NeedsSetup)
                handler.postDelayed(::ensurePlaying, delay)
            }
            is StoredConfig.PasswordLost, StoredConfig.Missing -> setStatus(PlaybackStatus.NeedsSetup)
        }
    }

    private fun open(config: ServerConfig) {
        val current = player ?: createPlayer().also { player = it }
        val item = MediaItem.Builder()
            .setUri(config.url.toString())
            // Fixed speed: the relay already chooses a safe distance to live.
            .setLiveConfiguration(
                MediaItem.LiveConfiguration.Builder().setMinPlaybackSpeed(1f).setMaxPlaybackSpeed(1f).build(),
            )
            .build()
        val source = HlsMediaSource.Factory(OkHttpDataSource.Factory(checkNotNull(client)))
            .setLoadErrorHandlingPolicy(RelayLoadPolicy(gate))
            .createMediaSource(item)
        attemptActive = true
        lastPosition = C.TIME_UNSET
        lastProgressAt = now()
        progressSince = C.TIME_UNSET
        suppressedSince = C.TIME_UNSET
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
            override fun onPlayerError(error: PlaybackException) = fail(Failure.of(error), error)
            override fun onPlaybackStateChanged(playbackState: Int) = refreshStatus()
            override fun onTracksChanged(tracks: Tracks) {
                applyAudioPreference()
                notifyListeners()
            }
        })
    }

    private fun fail(kind: Failure, error: Throwable?) {
        if (!attemptActive) return
        attemptActive = false
        lastErrorSummary = summarize(kind, error)
        schedule.onFailure(kind, gate.remainingMs())
        if (kind == Failure.DECODER || kind == Failure.OTHER || kind == Failure.STUCK) {
            releasePlayer() // A new player also gets new decoders and surfaces.
        } else {
            player?.stop()
        }
        if (kind == Failure.STUCK || kind == Failure.NETWORK) {
            client?.let { stale -> background.execute { stale.connectionPool.evictAll() } }
        }
        ensurePlaying()
    }

    private fun gateFailure(): Failure = when (gate.closedReason()) {
        AuthGate.Reason.RATE_LIMITED -> Failure.RATE_LIMITED
        else -> Failure.UNAUTHORIZED
    }

    private fun retrySooner() {
        if (owners.isEmpty() || attemptActive || loadingConfig) return
        schedule.shorten(gate.remainingMs())
        ensurePlaying()
    }

    private val ticker = object : Runnable {
        override fun run() {
            tick()
            if (owners.isNotEmpty()) handler.postDelayed(this, TICK_MS)
        }
    }

    private fun tick() {
        val current = player
        if (!attemptActive || current == null) {
            val sinceLoad = now() - loadStartedAt
            when {
                loadingConfig -> if (sinceLoad >= HUNG_MS) onHung()
                status is PlaybackStatus.Waiting -> ensurePlaying()
                // A keystore that failed at boot may have been read as "no password".
                status == PlaybackStatus.NeedsSetup && sinceLoad >= RECHECK_MS -> ensurePlaying()
            }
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
        val stalledFor = now() - lastProgressAt
        setStatus(
            when {
                current.playbackState == Player.STATE_READY && stalledFor < QUIET_MS -> PlaybackStatus.Playing
                // Short gaps need no message; long ones do.
                stalledFor < QUIET_MS && status == PlaybackStatus.Playing -> PlaybackStatus.Playing
                lastPosition != C.TIME_UNSET -> PlaybackStatus.Buffering
                else -> PlaybackStatus.Connecting
            },
        )
    }

    private fun showWaiting() {
        val wait = maxOf(schedule.remainingMs, gate.remainingMs())
        val seconds = ((wait + 999) / 1000).toInt()
        setStatus(PlaybackStatus.Waiting(schedule.failure ?: Failure.OTHER, seconds, now() - schedule.failingSince))
    }

    private fun setStatus(next: PlaybackStatus) {
        if (next == status) return
        status = next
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
        private const val RECHECK_MS = 60_000L
        private val CONFIG_RETRY_MS = longArrayOf(1_000, 2_000, 5_000, 15_000, 30_000)

        /** Class names and codes only; messages can contain signed addresses. */
        internal fun summarize(kind: Failure, error: Throwable?): String {
            val code = (error as? PlaybackException)?.errorCodeName
            val root = error?.let { generateSequence(it) { cause -> cause.cause }.take(16).last().javaClass.simpleName }
            return listOfNotNull(kind.name, code, root).joinToString(" / ")
        }
    }
}
