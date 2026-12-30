package io.github.bitterorange.livelauncher

import io.github.bitterorange.livelauncher.config.AesGcmCipher
import io.github.bitterorange.livelauncher.config.KeySource
import io.github.bitterorange.livelauncher.config.SecretCipher
import io.github.bitterorange.livelauncher.network.AuthGate
import io.github.bitterorange.livelauncher.recovery.CrashGuard
import java.util.concurrent.Executor
import javax.crypto.KeyGenerator
import javax.crypto.SecretKey

/** Robolectric has no Android Keystore, so tests keep the key in memory. */
class MemoryKeys : KeySource {
    var key: SecretKey? = null
    var loadError: Exception? = null

    override fun existing(): SecretKey? {
        loadError?.let { throw it }
        return key
    }

    override fun create(): SecretKey = KeyGenerator.getInstance("AES").run {
        init(256)
        generateKey()
    }.also {
        key = it
        loadError = null
    }
}

class MemoryGateStore(var state: AuthGate.State? = null) : AuthGate.Store {
    override fun load() = state
    override fun save(state: AuthGate.State) {
        this.state = state
    }
}

class MemoryCrashStore(override var unfinishedStarts: Int = 0) : CrashGuard.Store

class TestApp : App() {
    val keys = MemoryKeys()

    override fun installCrashHandler() = Unit
    override fun createCipher(): SecretCipher = AesGcmCipher(keys)
    override fun createExecutor(): Executor = Executor(Runnable::run)
}
