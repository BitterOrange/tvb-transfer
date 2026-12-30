package io.github.bitterorange.livelauncher

import io.github.bitterorange.livelauncher.config.SealedSecret
import io.github.bitterorange.livelauncher.config.SecretCipher
import io.github.bitterorange.livelauncher.config.SecretLostException
import io.github.bitterorange.livelauncher.network.AuthGate
import io.github.bitterorange.livelauncher.recovery.CrashGuard
import java.security.KeyStoreException
import java.util.concurrent.Executor
import javax.crypto.AEADBadTagException
import javax.crypto.Cipher
import javax.crypto.KeyGenerator
import javax.crypto.SecretKey
import javax.crypto.spec.GCMParameterSpec

/** Robolectric has no Android Keystore, so tests use the same cipher with a key in memory. */
class MemoryCipher : SecretCipher {
    var key: SecretKey = newKey()
    var unavailable = false

    override fun seal(plaintext: ByteArray, context: ByteArray): SealedSecret {
        val cipher = Cipher.getInstance("AES/GCM/NoPadding")
        cipher.init(Cipher.ENCRYPT_MODE, key)
        cipher.updateAAD(context)
        return SealedSecret(cipher.iv, cipher.doFinal(plaintext))
    }

    override fun open(secret: SealedSecret, context: ByteArray): ByteArray {
        if (unavailable) throw KeyStoreException("busy")
        val cipher = Cipher.getInstance("AES/GCM/NoPadding")
        cipher.init(Cipher.DECRYPT_MODE, key, GCMParameterSpec(128, secret.iv))
        cipher.updateAAD(context)
        try {
            return cipher.doFinal(secret.ciphertext)
        } catch (error: AEADBadTagException) {
            throw SecretLostException(error)
        }
    }

    companion object {
        fun newKey(): SecretKey = KeyGenerator.getInstance("AES").run {
            init(256)
            generateKey()
        }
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
    val cipher = MemoryCipher()

    override fun installCrashHandler() = Unit
    override fun createCipher(): SecretCipher = cipher
    override fun createExecutor(): Executor = Executor(Runnable::run)
}
