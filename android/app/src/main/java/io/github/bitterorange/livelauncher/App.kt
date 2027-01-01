package io.github.bitterorange.livelauncher

import android.animation.ValueAnimator
import android.app.Application
import android.os.SystemClock
import androidx.annotation.OptIn
import androidx.media3.common.util.Log
import androidx.media3.common.util.UnstableApi
import io.github.bitterorange.livelauncher.config.ConfigStore
import io.github.bitterorange.livelauncher.config.AesGcmCipher
import io.github.bitterorange.livelauncher.config.AndroidKeySource
import io.github.bitterorange.livelauncher.config.SecretCipher
import io.github.bitterorange.livelauncher.device.AndroidKeyPairSource
import io.github.bitterorange.livelauncher.device.DeviceKey
import io.github.bitterorange.livelauncher.device.DeviceSession
import io.github.bitterorange.livelauncher.device.KeyPairSource
import io.github.bitterorange.livelauncher.network.AuthGate
import io.github.bitterorange.livelauncher.player.PlaybackController
import io.github.bitterorange.livelauncher.recovery.AppState
import io.github.bitterorange.livelauncher.recovery.CrashGuard
import io.github.bitterorange.livelauncher.recovery.CrashHandler
import io.github.bitterorange.livelauncher.config.StoredConfig
import io.github.bitterorange.livelauncher.home.HomeSetup
import io.github.bitterorange.livelauncher.home.HomeSetupService
import io.github.bitterorange.livelauncher.ui.BindingCard
import java.io.File
import java.io.IOException
import java.net.InetAddress
import java.util.concurrent.Executor
import java.util.concurrent.Executors
import okhttp3.HttpUrl
import okhttp3.HttpUrl.Companion.toHttpUrl
import okhttp3.OkHttpClient

/** How this television gets its programme. */
enum class Binding { BOUND, PASSWORD, UNBOUND }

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

    /** The server that was chosen when the app was built. */
    val origin: HttpUrl = "https://${BuildConfig.ORIGIN}/".toHttpUrl()
    val deviceKey by lazy { DeviceKey(createKeyPairSource()) }
    val controller by lazy {
        val gate = AuthGate(state.gate, SystemClock::elapsedRealtime)
        val http = createHttpClient()
        PlaybackController(
            context = this,
            gate = gate,
            session = DeviceSession(origin, deviceKey, gate, http, SystemClock::elapsedRealtime),
            bound = state::bound,
            passwordFails = state::passwordFails,
            loadConfig = { configStore.load() },
            background = background,
            audioPreference = { state.audio },
            baseClient = http,
        )
    }

    /** Reads the keystore, so not on the main thread. */
    fun binding(): Binding = when {
        state.bound -> Binding.BOUND
        !state.passwordFails && configStore.load() is StoredConfig.Ready -> Binding.PASSWORD
        else -> Binding.UNBOUND
    }

    @Volatile private var card: BindingCard? = null

    /** Null while the keystore does not answer. Not on the main thread. */
    fun bindingCard(): BindingCard? = try {
        val identity = deviceKey.identity()
        card?.takeIf { it.identity === identity }
            ?: BindingCard(origin, identity, resources.displayMetrics.density).also { card = it }
    } catch (_: Exception) {
        null
    }

    /** The running "set as default home screen", if any. Main thread only. */
    internal var homeSetup: HomeSetup? = null
        private set

    /** Null without a home network. Call only while the activity is in front. */
    internal fun openHomeSetup(): HomeSetup? {
        homeSetup?.let { if (it.reuse()) return it }
        val setup = try {
            HomeSetup(this, ::homeAddress, { binding() != Binding.UNBOUND }) {
                homeSetup = null
                HomeSetupService.stop()
            }
        } catch (_: IOException) {
            return null
        }
        homeSetup = setup
        HomeSetupService.start(this)
        return setup
    }

    protected open fun homeAddress(): InetAddress? = HomeSetup.homeAddress(this)

    /** Everything that moves on the screen asks this first. */
    open fun animationsEnabled(): Boolean = ValueAnimator.areAnimatorsEnabled()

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

    protected open fun installCrashHandler() {
        Thread.setDefaultUncaughtExceptionHandler(CrashHandler(crashNote, BuildConfig.VERSION_NAME))
    }

    protected open fun createCipher(): SecretCipher = AesGcmCipher(AndroidKeySource())

    protected open fun createExecutor(): Executor = Executors.newSingleThreadExecutor()

    protected open fun createKeyPairSource(): KeyPairSource = AndroidKeyPairSource()

    protected open fun createHttpClient() = OkHttpClient()
}
