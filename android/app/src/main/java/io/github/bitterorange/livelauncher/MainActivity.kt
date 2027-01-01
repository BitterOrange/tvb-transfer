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
import androidx.activity.ComponentActivity
import androidx.activity.OnBackPressedCallback
import androidx.annotation.OptIn
import androidx.media3.common.C
import androidx.media3.common.util.UnstableApi
import androidx.media3.ui.PlayerView
import io.github.bitterorange.livelauncher.player.PlaybackController
import io.github.bitterorange.livelauncher.player.PlaybackStatus
import io.github.bitterorange.livelauncher.recovery.CrashGuard
import io.github.bitterorange.livelauncher.ui.BindingScreen
import io.github.bitterorange.livelauncher.ui.Copy
import io.github.bitterorange.livelauncher.ui.FailKind
import io.github.bitterorange.livelauncher.ui.HiddenSequence
import io.github.bitterorange.livelauncher.ui.MaintenancePanel
import io.github.bitterorange.livelauncher.ui.Prompt
import io.github.bitterorange.livelauncher.ui.PromptLayer
import io.github.bitterorange.livelauncher.ui.PromptModel
import io.github.bitterorange.livelauncher.ui.QualityFade
import io.github.bitterorange.livelauncher.ui.Signal
import io.github.bitterorange.livelauncher.ui.figure.HoldRingView
import java.lang.ref.WeakReference

/**
 * The home screen: video, one large prompt above it, and the hidden maintenance pages.
 * Extras of incoming intents are ignored, since any app may start this activity.
 */
@OptIn(UnstableApi::class)
class MainActivity : ComponentActivity() {
    private val app get() = application as App
    private val handler = Handler(Looper.getMainLooper())
    private val sequence = HiddenSequence(SystemClock::uptimeMillis)

    private val model = PromptModel()
    private lateinit var promptLayer: PromptLayer
    private lateinit var bindingScreen: BindingScreen
    private lateinit var holdRing: HoldRingView
    private lateinit var maintenance: MaintenancePanel
    private var playerView: PlayerView? = null
    private var qualityFade: QualityFade? = null
    private var controller: PlaybackController? = null
    private var started = false

    /** The binding that the viewer was already told about. */
    private var boundAt = C.TIME_UNSET

    /** Between onStart and onResume, when nobody has seen a frame yet. HOME arrives in this time. */
    private var returning = false
    private var holdPending = false

    private val playbackListener = PlaybackController.Listener(::showPlayback)
    private val openMaintenance = Runnable {
        cancelHold()
        handler.removeCallbacks(leaveSafeMode)
        maintenance.open()
        updateKeepScreenOn()
    }
    private val reconsider = Runnable { show(model.tick(SystemClock.elapsedRealtime())) }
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
        val copy = Copy(resources) { app.state.elderCopy }
        promptLayer = PromptLayer(findViewById(R.id.root), copy, { app.state.loader }, app::animationsEnabled)
        bindingScreen = BindingScreen(findViewById(R.id.binding), copy, app::animationsEnabled)
        holdRing = findViewById(R.id.hold_ring)
        holdRing.animationsEnabled = app::animationsEnabled
        // The prompt shows the same mark below the start window, which therefore needs no animation.
        splashScreen.setOnExitAnimationListener { view ->
            view.remove()
            promptLayer.handOff()
        }
        maintenance = MaintenancePanel(this, findViewById(R.id.maintenance), copy)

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
        returning = true
        registerReceiver(clockReceiver, IntentFilter(Intent.ACTION_TIME_CHANGED), RECEIVER_NOT_EXPORTED)
        if (maintenance.isOpen) {
            // Time in standby counts, so a page left open does not greet the viewer.
            val left = maintenance.idleLimitMs - (SystemClock.elapsedRealtime() - lastMaintenanceUse)
            if (left <= 0) maintenance.close(animated = false) else handler.postDelayed(idleClose, left)
        }
        if (app.crashGuard.safeMode) {
            present(Signal.SafeMode)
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
        present(Signal.Blank)
    }

    override fun onDestroy() {
        // A recreated activity shares its task with this one, which it must not finish.
        if (newest?.get() === this) newest = null
        maintenance.close(animated = false)
        super.onDestroy()
    }

    override fun onNewIntent(intent: Intent) {
        super.onNewIntent(intent)
        // HOME was pressed. Playback that is running stays untouched.
        closeMaintenance(animated = !returning)
    }

    override fun onResume() {
        super.onResume()
        returning = false
    }

    override fun onWindowFocusChanged(hasFocus: Boolean) {
        super.onWindowFocusChanged(hasFocus)
        if (!hasFocus) cancelHold()
    }

    /** Null in safe mode, so that opening a page never starts the player. */
    fun controllerOrNull(): PlaybackController? = controller

    fun closeMaintenance(animated: Boolean = true) {
        handler.removeCallbacks(idleClose)
        val wasOpen = maintenance.isOpen
        maintenance.close(animated)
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

    /** Back to the home screen of the television, for as long as that is another app. */
    fun leave() {
        closeMaintenance()
        finishAndRemoveTask()
    }

    /** What is below the menu changes at once, before anybody sees it. */
    fun onWordingChanged() = reconsider.run()

    fun onLoaderChosen() = promptLayer.onLoaderChosen()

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
            if (event.keyCode !in ARROW_KEYS) return super.dispatchKeyEvent(event)
            if (event.action == KeyEvent.ACTION_DOWN) maintenance.onArrow(event.keyCode)
            return true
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
                holdRing.start(event.downTime)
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
        holdRing.stop()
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
                setShutterBackgroundColor(getColor(R.color.bg))
                setShowBuffering(PlayerView.SHOW_BUFFERING_NEVER)
                setKeepContentOnPlayerReset(true)
            }.also(video::addView)
            qualityFade = QualityFade(video, { playerView?.videoSurfaceView })
        }
        boundAt = current.boundAt
        current.addListener(playbackListener)
        current.start(this)
        showPlayback()
    }

    private fun showPlayback() {
        val current = controller ?: return
        playerView?.let { if (it.player !== current.player) it.player = current.player }
        qualityFade?.attach(current.player)
        if (boundAt != current.boundAt) {
            boundAt = current.boundAt
            model.bound(SystemClock.elapsedRealtime())
        }
        when (val status = current.status) {
            PlaybackStatus.Idle -> present(Signal.Blank)
            PlaybackStatus.Starting -> present(Signal.Starting)
            PlaybackStatus.Connecting -> present(Signal.Opening(buffering = false))
            PlaybackStatus.Buffering -> present(Signal.Opening(buffering = true))
            PlaybackStatus.Playing -> present(Signal.Playing(current.stalledSince.takeIf { it != C.TIME_UNSET }))
            PlaybackStatus.NeedsSetup -> askForBinding()
            PlaybackStatus.KeystoreSilent -> present(Signal.KeyTrouble)
            is PlaybackStatus.Waiting ->
                present(Signal.Waiting(FailKind.of(status.failure, status.failingForMs), status.seconds))
        }
        updateKeepScreenOn()
    }

    /** The prompt before it stays until the code can be read, so that no half of the screen is empty. */
    private fun askForBinding() = app.background.execute {
        val card = app.bindingCard()
        runOnUiThread {
            if (!started || controller?.status != PlaybackStatus.NeedsSetup) return@runOnUiThread
            // Without a card the television may well be bound, so nobody must be asked to bind it.
            if (card == null) return@runOnUiThread present(Signal.KeyTrouble)
            bindingScreen.fill(card)
            present(Signal.Binding)
        }
    }

    private fun present(signal: Signal) = show(model.present(signal, SystemClock.elapsedRealtime()))

    private fun show(prompt: Prompt) {
        promptLayer.show(prompt)
        bindingScreen.show(prompt.binding, prompt.cut)
        handler.removeCallbacks(reconsider)
        prompt.nextAtMs?.let { handler.postDelayed(reconsider, it - SystemClock.elapsedRealtime()) }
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
        var newest: WeakReference<MainActivity>? = null

        /** Only a person can help, and there is nothing that the menu could interrupt. */
        val UNWATCHABLE = setOf(PlaybackStatus.NeedsSetup, PlaybackStatus.KeystoreSilent)
        val CONFIRM_KEYS = setOf(KeyEvent.KEYCODE_DPAD_CENTER, KeyEvent.KEYCODE_ENTER)

        val ARROW_KEYS = setOf(
            KeyEvent.KEYCODE_DPAD_UP,
            KeyEvent.KEYCODE_DPAD_DOWN,
            KeyEvent.KEYCODE_DPAD_LEFT,
            KeyEvent.KEYCODE_DPAD_RIGHT,
        )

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
