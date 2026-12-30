package io.github.bitterorange.livelauncher

import android.app.Application
import android.os.Handler
import android.os.Looper
import android.os.SystemClock
import io.github.bitterorange.livelauncher.config.ConfigStore
import io.github.bitterorange.livelauncher.config.KeystoreCipher
import io.github.bitterorange.livelauncher.config.SecretCipher
import io.github.bitterorange.livelauncher.config.ServerConfig
import io.github.bitterorange.livelauncher.network.AuthGate
import io.github.bitterorange.livelauncher.player.PlaybackController
import io.github.bitterorange.livelauncher.recovery.AppState
import io.github.bitterorange.livelauncher.recovery.CrashGuard
import io.github.bitterorange.livelauncher.recovery.CrashHandler
import java.io.File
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

    override fun onCreate() {
        super.onCreate()
        installCrashHandler()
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

    protected open fun createCipher(): SecretCipher = KeystoreCipher()

    protected open fun createExecutor(): Executor = Executors.newSingleThreadExecutor()

    protected open fun createController(gate: AuthGate) = PlaybackController(
        context = this,
        gate = gate,
        loadConfig = { configStore.load() },
        background = background,
        audioPreference = { state.audio },
        onHealthy = { crashGuard.markFinished() },
    )
}
