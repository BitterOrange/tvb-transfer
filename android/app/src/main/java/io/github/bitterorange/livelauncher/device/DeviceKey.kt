package io.github.bitterorange.livelauncher.device

import android.os.SystemClock
import android.security.KeyStoreException
import android.security.keystore.KeyGenParameterSpec
import android.security.keystore.KeyPermanentlyInvalidatedException
import android.security.keystore.KeyProperties
import java.nio.ByteBuffer
import java.security.KeyPair
import java.security.KeyPairGenerator
import java.security.KeyStore
import java.security.MessageDigest
import java.security.PrivateKey
import java.security.ProviderException
import java.security.Signature
import java.security.spec.ECGenParameterSpec
import java.util.Base64
import java.util.Locale

internal fun base64Url(bytes: ByteArray): String = Base64.getUrlEncoder().withoutPadding().encodeToString(bytes)

/** The public side of the device key, made from its DER SubjectPublicKeyInfo. */
class DeviceIdentity(publicKey: ByteArray) {
    val key: String = base64Url(publicKey)
    val id: String = base64Url(sha256(publicKey))

    /** Six digits that a person compares between the television and the phone. */
    val checkCode: String = "%06d".format(
        Locale.ROOT,
        java.lang.Long.remainderUnsigned(ByteBuffer.wrap(sha256("tvb-transfer/check-code/v1\n$id".toByteArray())).long, 1_000_000),
    )

    private fun sha256(bytes: ByteArray) = MessageDigest.getInstance("SHA-256").digest(bytes)
}

/** Where the device key lives; replaced by a key in memory in tests. */
interface KeyPairSource {
    /** Null only if there is no key. Throws if the keystore cannot tell. */
    fun existing(): KeyPair?

    /** Replaces an existing key. */
    fun create(): KeyPair
}

/**
 * The key that proves which television this is. A lost key is replaced, which
 * makes this an unknown device again. Every other error is temporary and passed
 * on, because a new key would undo the binding. Not for the main thread.
 */
class DeviceKey(private val source: KeyPairSource, private val now: () -> Long = SystemClock::uptimeMillis) {
    class Proof(val identity: DeviceIdentity, val signature: ByteArray)

    @Volatile private var known: DeviceIdentity? = null
    @Volatile private var busySince = IDLE

    /** How long the keystore has been working on one answer. Standby does not count. */
    val busyMs: Long get() = busySince.let { if (it == IDLE) 0 else now() - it }

    /** Makes the key on first use. */
    fun identity(): DeviceIdentity = known ?: work { identify(load()) }

    /** Signs the text that [message] makes for the identity in use. */
    fun sign(message: (DeviceIdentity) -> String): Proof = work {
        try {
            prove(load(), message)
        } catch (error: Exception) {
            if (!isLost(error)) throw error
            prove(source.create(), message)
        }
    }

    private fun load(): KeyPair {
        val stored = try {
            source.existing()
        } catch (error: Exception) {
            if (!isLost(error)) throw error
            null
        }
        return stored ?: source.create()
    }

    private fun prove(pair: KeyPair, message: (DeviceIdentity) -> String): Proof {
        val identity = identify(pair)
        val signature = Signature.getInstance("SHA384withECDSA").run {
            initSign(pair.private)
            update(message(identity).toByteArray())
            sign()
        }
        return Proof(identity, signature)
    }

    private fun identify(pair: KeyPair) = DeviceIdentity(pair.public.encoded).also { known = it }

    @Synchronized
    private fun <T> work(action: () -> T): T {
        busySince = now()
        try {
            return action()
        } finally {
            busySince = IDLE
        }
    }

    private companion object {
        const val IDLE = -1L
        val LOST_CODES = setOf(KeyStoreException.ERROR_KEY_CORRUPTED, KeyStoreException.ERROR_KEY_DOES_NOT_EXIST)

        fun isLost(error: Throwable) = generateSequence(error) { it.cause }.take(16).any {
            it is KeyPermanentlyInvalidatedException || it is KeyStoreException && it.numericErrorCode in LOST_CODES
        }
    }
}

/** One non-exportable Android Keystore key. */
class AndroidKeyPairSource(private val alias: String = "live-launcher-device-v1") : KeyPairSource {
    override fun existing(): KeyPair? {
        val store = KeyStore.getInstance(PROVIDER).apply { load(null) }
        // As in AndroidKeySource, only getKey() tells a missing key from a failure.
        val key = store.getKey(alias, null) as? PrivateKey ?: return null
        val certificate = store.getCertificate(alias) ?: throw ProviderException("no certificate")
        return KeyPair(certificate.publicKey, key)
    }

    override fun create(): KeyPair = try {
        create("secp384r1")
    } catch (error: Exception) {
        val transient = generateSequence<Throwable>(error) { it.cause }.take(16)
            .any { it is KeyStoreException && it.isTransientFailure }
        if (transient) throw error
        create("secp256r1") // This device cannot make the larger key.
    }

    private fun create(curve: String): KeyPair {
        val spec = KeyGenParameterSpec.Builder(alias, KeyProperties.PURPOSE_SIGN)
            .setAlgorithmParameterSpec(ECGenParameterSpec(curve))
            .setDigests(KeyProperties.DIGEST_SHA384)
            .build()
        return KeyPairGenerator.getInstance(KeyProperties.KEY_ALGORITHM_EC, PROVIDER).run {
            initialize(spec)
            generateKeyPair()
        }
    }

    private companion object {
        const val PROVIDER = "AndroidKeyStore"
    }
}
