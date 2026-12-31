package io.github.bitterorange.livelauncher

import android.annotation.SuppressLint
import android.content.BroadcastReceiver
import android.content.Context
import android.content.Intent
import android.content.IntentFilter
import android.os.Bundle
import android.os.Handler
import android.os.Looper
import android.os.SystemClock
import android.view.KeyEvent
import android.view.View
import android.view.WindowManager
import android.widget.FrameLayout
import android.widget.ImageView
import android.widget.TextView
import androidx.activity.ComponentActivity
import androidx.activity.OnBackPressedCallback
import androidx.annotation.OptIn
import androidx.media3.common.util.UnstableApi
import androidx.media3.ui.PlayerView
import io.github.bitterorange.livelauncher.player.Failure
import io.github.bitterorange.livelauncher.player.PlaybackController
import io.github.bitterorange.livelauncher.player.PlaybackStatus
import io.github.bitterorange.livelauncher.recovery.CrashGuard
import io.github.bitterorange.livelauncher.ui.HiddenSequence
import io.github.bitterorange.livelauncher.ui.MaintenancePanel
import io.github.bitterorange.livelauncher.ui.QualityFade
import java.lang.ref.WeakReference

/**
 * The home screen: video, one large message, and the hidden maintenance pages.
 * Extras of incoming intents are ignored, since any app may start this activity.
 */
@OptIn(UnstableApi::class)
class MainActivity : ComponentActivity() {
    private val app get() = application as App
    private val handler = Handler(Looper.getMainLooper())
    private val sequence = HiddenSequence(SystemClock::uptimeMillis)

    private lateinit var message: View
    private lateinit var messageTitle: TextView
    private lateinit var messageDetail: TextView
    private lateinit var binding: View
    private lateinit var maintenance: MaintenancePanel
    private var playerView: PlayerView? = null
    private var qualityFade: QualityFade? = null
    private var controller: PlaybackController? = null
    private var started = false
    private var holdPending = false

    private val playbackListener = PlaybackController.Listener(::showPlayback)
    private val openMaintenance = Runnable {
        holdPending = false
        handler.removeCallbacks(leaveSafeMode)
        maintenance.open()
        updateKeepScreenOn()
    }
    private val idleClose = Runnable { closeMaintenance() }
    private val leaveSafeMode = Runnable { beginPlayback() }
    private val survived = Runnable { app.crashGuard.markFinished() }

    private val clockReceiver = object : BroadcastReceiver() {
        override fun onReceive(context: Context, intent: Intent) {
            controller?.onClockChanged()
        }
    }

    override fun onCreate(savedInstanceState: Bundle?) {
        if (!app.crashGuard.safeMode) app.crashGuard.markStarting()
        super.onCreate(savedInstanceState)
        // Pressing HOME after an ordinary start (adb, app list) makes Android
        // create a second instance in a HOME task. Only the newest one stays.
        newest?.get()?.takeIf { it !== this && !it.isDestroyed }?.finishAndRemoveTask()
        newest = WeakReference(this)

        setContentView(R.layout.activity_main)
        message = findViewById(R.id.message)
        messageTitle = findViewById(R.id.message_title)
        messageDetail = findViewById(R.id.message_detail)
        binding = findViewById(R.id.binding)
        maintenance = MaintenancePanel(this, findViewById(R.id.maintenance), findViewById(R.id.maintenance_content))

        // Always enabled: there is nothing behind the home screen.
        onBackPressedDispatcher.addCallback(
            this,
            object : OnBackPressedCallback(true) {
                override fun handleOnBackPressed() {
                    if (maintenance.isOpen) maintenance.back()
                }
            },
        )
    }

    override fun onStart() {
        super.onStart()
        started = true
        registerReceiver(clockReceiver, IntentFilter(Intent.ACTION_TIME_CHANGED), RECEIVER_NOT_EXPORTED)
        if (maintenance.isOpen) {
            // Time in standby counts, so a page left open does not greet the viewer.
            val left = maintenance.idleLimitMs - (SystemClock.elapsedRealtime() - lastMaintenanceUse)
            if (left <= 0) maintenance.close() else handler.postDelayed(idleClose, left)
        }
        if (app.crashGuard.safeMode) {
            showMessage(getString(R.string.status_safe_mode), getString(R.string.status_no_action))
            if (!maintenance.isOpen) handler.postDelayed(leaveSafeMode, app.crashGuard.safeModeDelayMs)
        } else {
            beginPlayback()
        }
        updateKeepScreenOn()
    }

    override fun onStop() {
        super.onStop()
        started = false
        unregisterReceiver(clockReceiver)
        handler.removeCallbacksAndMessages(null)
        cancelHold()
        controller?.let {
            it.removeListener(playbackListener)
            playerView?.player = null
            qualityFade?.attach(null)
            // Leaving in good order is not a failed start. In safe mode nothing
            // was started, so the count stays.
            if (it.stop(this)) app.crashGuard.markFinished()
        }
    }

    override fun onDestroy() {
        // A recreated activity shares its task with this one, which it must not finish.
        if (newest?.get() === this) newest = null
        maintenance.close()
        super.onDestroy()
    }

    override fun onNewIntent(intent: Intent) {
        super.onNewIntent(intent)
        // HOME was pressed. Playback that is running stays untouched.
        closeMaintenance()
    }

    override fun onWindowFocusChanged(hasFocus: Boolean) {
        super.onWindowFocusChanged(hasFocus)
        if (!hasFocus) cancelHold()
    }

    /** Null in safe mode, so that opening a page never starts the player. */
    fun controllerOrNull(): PlaybackController? = controller

    fun closeMaintenance() {
        handler.removeCallbacks(idleClose)
        val wasOpen = maintenance.isOpen
        maintenance.close()
        if (started) {
            val current = controller
            if (current != null) {
                current.ensurePlaying()
            } else if (wasOpen && app.crashGuard.safeMode) {
                // Only after a page: pressing HOME must not postpone the retry.
                handler.removeCallbacks(leaveSafeMode)
                handler.postDelayed(leaveSafeMode, app.crashGuard.safeModeDelayMs)
            }
        }
        updateKeepScreenOn()
    }

    /** Restarts the idle timer of the maintenance pages. */
    fun onMaintenanceActivity() {
        lastMaintenanceUse = SystemClock.elapsedRealtime()
        handler.removeCallbacks(idleClose)
        if (started) handler.postDelayed(idleClose, maintenance.idleLimitMs)
    }

    // Lint mistakes this public Activity method for a library-internal one.
    @SuppressLint("RestrictedApi")
    override fun dispatchKeyEvent(event: KeyEvent): Boolean {
        if (event.keyCode in SYSTEM_KEYS) return super.dispatchKeyEvent(event)
        if (maintenance.isOpen) {
            onMaintenanceActivity()
            // The OK press that opened the page must not click its first button.
            if (event.downTime == ignoredDownTime) return true
            return super.dispatchKeyEvent(event)
        }
        if (event.action == KeyEvent.ACTION_UP || event.isCanceled) {
            cancelHold()
        } else if (event.action == KeyEvent.ACTION_DOWN && event.repeatCount == 0) {
            cancelHold()
            if (controller?.status in UNWATCHABLE && event.keyCode in CONFIRM_KEYS) {
                // Nothing to watch yet, so nobody can open it by mistake.
                ignoredDownTime = event.downTime
                openMaintenance.run()
            } else if (sequence.onKeyDown(event.keyCode)) {
                holdPending = true
                ignoredDownTime = event.downTime
                handler.postDelayed(openMaintenance, HiddenSequence.HOLD_MS)
            }
        }
        // Everything else, including pause and unknown keys, has no effect.
        return true
    }

    private var ignoredDownTime = -1L
    private var lastMaintenanceUse = 0L

    private fun cancelHold() {
        if (!holdPending) return
        holdPending = false
        handler.removeCallbacks(openMaintenance)
    }

    private fun beginPlayback() {
        app.crashGuard.markStarting()
        handler.removeCallbacks(survived)
        handler.postDelayed(survived, CrashGuard.SURVIVAL_MS)
        val current = controller ?: app.controller.also { controller = it }
        if (playerView == null) {
            val video = findViewById<FrameLayout>(R.id.video)
            playerView = PlayerView(this).apply {
                useController = false
                isFocusable = false
                setShowBuffering(PlayerView.SHOW_BUFFERING_NEVER)
                setKeepContentOnPlayerReset(true)
            }.also(video::addView)
            qualityFade = QualityFade(video, { playerView?.videoSurfaceView })
        }
        current.addListener(playbackListener)
        current.start(this)
        showPlayback()
    }

    private fun showPlayback() {
        val current = controller ?: return
        playerView?.let { if (it.player !== current.player) it.player = current.player }
        qualityFade?.attach(current.player)
        if (current.status != PlaybackStatus.NeedsSetup) binding.visibility = View.GONE
        when (val status = current.status) {
            PlaybackStatus.Playing, PlaybackStatus.Idle -> message.visibility = View.GONE
            PlaybackStatus.Connecting -> showMessage(getString(R.string.status_connecting), "")
            PlaybackStatus.Buffering -> showMessage(getString(R.string.status_buffering), "")
            PlaybackStatus.Starting ->
                showMessage(getString(R.string.status_starting), getString(R.string.status_no_action))
            PlaybackStatus.NeedsSetup -> showBinding()
            PlaybackStatus.KeystoreSilent -> showKeystoreSilent()
            is PlaybackStatus.Waiting -> showMessage(
                getString(describe(status)),
                // Do not tell the viewer to wait for something a person has to fix.
                listOfNotNull(
                    getString(R.string.status_retry_in, status.seconds),
                    getString(R.string.status_no_action).takeUnless { needsPerson(status) },
                ).joinToString("\n"),
            )
        }
        updateKeepScreenOn()
    }

    /** The message before it stays until the code can be read, so that no half of the screen is empty. */
    private fun showBinding() = app.background.execute {
        val card = app.bindingCard()
        runOnUiThread {
            if (controller?.status != PlaybackStatus.NeedsSetup) return@runOnUiThread
            if (card == null) {
                binding.visibility = View.GONE
                return@runOnUiThread showKeystoreSilent()
            }
            findViewById<TextView>(R.id.binding_code).text = card.checkCode
            findViewById<ImageView>(R.id.binding_qr).apply {
                setImageBitmap(card.code)
                contentDescription = card.url
            }
            message.visibility = View.GONE
            binding.visibility = View.VISIBLE
        }
    }

    /** The television may well be bound, so this must not ask anybody to bind it. */
    private fun showKeystoreSilent() =
        showMessage(getString(R.string.status_keystore), getString(R.string.status_keystore_help))

    private fun needsPerson(status: PlaybackStatus.Waiting): Boolean = when (status.failure) {
        Failure.UNAUTHORIZED, Failure.TLS -> true
        Failure.CLOCK -> status.failingForMs > CLOCK_PATIENCE_MS
        else -> false
    }

    private fun describe(status: PlaybackStatus.Waiting): Int = when (status.failure) {
        Failure.NETWORK -> R.string.failure_network
        Failure.SERVER -> R.string.failure_server
        Failure.UNAUTHORIZED -> R.string.failure_account
        Failure.RATE_LIMITED -> R.string.failure_busy
        Failure.CLOCK ->
            if (needsPerson(status)) R.string.failure_clock_long else R.string.failure_clock
        Failure.TLS -> R.string.failure_tls
        Failure.STALE_ASSET, Failure.BEHIND_LIVE, Failure.STUCK, Failure.DECODER, Failure.OTHER ->
            R.string.failure_stalled
    }

    private fun showMessage(title: String, detail: String) {
        messageTitle.text = title
        messageDetail.text = detail
        messageDetail.visibility = if (detail.isEmpty()) View.GONE else View.VISIBLE
        message.visibility = View.VISIBLE
    }

    /**
     * Stays on during outages too: the screensaver would stop this activity and
     * with it the automatic retries. Only a television without a binding may sleep.
     */
    private fun updateKeepScreenOn() {
        if (controller?.status == PlaybackStatus.NeedsSetup && !maintenance.isOpen) {
            window.clearFlags(WindowManager.LayoutParams.FLAG_KEEP_SCREEN_ON)
        } else {
            window.addFlags(WindowManager.LayoutParams.FLAG_KEEP_SCREEN_ON)
        }
    }

    private companion object {
        const val CLOCK_PATIENCE_MS = 10 * 60_000L
        var newest: WeakReference<MainActivity>? = null

        /** Only a person can help, and there is nothing that the menu could interrupt. */
        val UNWATCHABLE = setOf(PlaybackStatus.NeedsSetup, PlaybackStatus.KeystoreSilent)
        val CONFIRM_KEYS = setOf(KeyEvent.KEYCODE_DPAD_CENTER, KeyEvent.KEYCODE_ENTER)

        /** Left to the system; BACK arrives through the back dispatcher. */
        val SYSTEM_KEYS = setOf(
            KeyEvent.KEYCODE_BACK,
            KeyEvent.KEYCODE_VOLUME_UP,
            KeyEvent.KEYCODE_VOLUME_DOWN,
            KeyEvent.KEYCODE_VOLUME_MUTE,
            KeyEvent.KEYCODE_POWER,
            KeyEvent.KEYCODE_SLEEP,
            KeyEvent.KEYCODE_WAKEUP,
        )
    }
}
