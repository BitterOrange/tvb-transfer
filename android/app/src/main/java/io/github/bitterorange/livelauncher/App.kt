package io.github.bitterorange.livelauncher

import android.app.Application
import android.os.Handler
import android.os.Looper
import android.os.SystemClock
import androidx.annotation.OptIn
import androidx.media3.common.util.Log
import androidx.media3.common.util.UnstableApi
import io.github.bitterorange.livelauncher.config.ConfigStore
import io.github.bitterorange.livelauncher.config.AesGcmCipher
import io.github.bitterorange.livelauncher.config.AndroidKeySource
import io.github.bitterorange.livelauncher.config.SecretCipher
import io.github.bitterorange.livelauncher.config.ServerConfig
import io.github.bitterorange.livelauncher.network.AuthGate
import io.github.bitterorange.livelauncher.player.PlaybackController
import io.github.bitterorange.livelauncher.recovery.AppState
import io.github.bitterorange.livelauncher.recovery.CrashGuard
import io.github.bitterorange.livelauncher.recovery.CrashHandler
import io.github.bitterorange.livelauncher.config.StoredConfig
import io.github.bitterorange.livelauncher.home.HomeSetup
import io.github.bitterorange.livelauncher.home.HomeSetupService
import java.io.File
import java.io.IOException
import java.util.concurrent.Executor
import java.util.concurrent.Executors

/**
 * Process-wide objects. Everything heavier than plain preferences is created on
 * first use, so that safe mode never touches the keystore, network or player.
 */
open class App : Application() {
    val crashNote: File by lazy { File(noBackupFilesDir, "last-crash.txt") }
    val state by lazy { AppState(this) }
    val crashGuard by lazy { CrashGuard(state.crashes) }
    val configStore by lazy { ConfigStore(noBackupFilesDir, createCipher()) }
    val background: Executor by lazy { createExecutor() }

    private val gateDelegate = lazy { AuthGate(state.gate, SystemClock::elapsedRealtime) }
    private val controllerDelegate = lazy { createController(gateDelegate.value) }
    val controller: PlaybackController by controllerDelegate

    /** The running "set as default home screen", if any. Main thread only. */
    internal var homeSetup: HomeSetup? = null
        private set

    /** Null without a home network. Call only while the activity is in front. */
    internal fun openHomeSetup(): HomeSetup? {
        homeSetup?.let { if (it.reuse()) return it }
        val address = HomeSetup.homeAddress(this) ?: return null
        val setup = try {
            HomeSetup(this, address, { configStore.load() is StoredConfig.Ready }) {
                homeSetup = null
                HomeSetupService.stop()
            }
        } catch (_: IOException) {
            return null // The network went away at this moment.
        }
        homeSetup = setup
        HomeSetupService.start(this)
        return setup
    }

    override fun onCreate() {
        super.onCreate()
        silenceMediaLogs()
        installCrashHandler()
    }

    /** Media3 logs whole exceptions, whose messages name the server. */
    @OptIn(UnstableApi::class)
    private fun silenceMediaLogs() {
        if (!BuildConfig.DEBUG) Log.setLogLevel(Log.LOG_LEVEL_OFF)
    }

    /** Called from the setup form and from the adb provider, on any thread but main. */
    fun saveConfig(config: ServerConfig) {
        configStore.save(config)
        Handler(Looper.getMainLooper()).post {
            gateDelegate.value.onCredentialsChanged()
            // Creating the player is the activity's decision (safe mode).
            if (controllerDelegate.isInitialized()) controller.onConfigSaved()
        }
    }

    protected open fun installCrashHandler() {
        Thread.setDefaultUncaughtExceptionHandler(CrashHandler(crashNote, BuildConfig.VERSION_NAME))
    }

    protected open fun createCipher(): SecretCipher = AesGcmCipher(AndroidKeySource())

    protected open fun createExecutor(): Executor = Executors.newSingleThreadExecutor()

    protected open fun createController(gate: AuthGate) = PlaybackController(
        context = this,
        gate = gate,
        loadConfig = { configStore.load() },
        background = background,
        audioPreference = { state.audio },
    )
}
