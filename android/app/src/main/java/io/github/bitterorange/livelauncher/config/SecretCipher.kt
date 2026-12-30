package io.github.bitterorange.livelauncher.config

import android.security.keystore.KeyGenParameterSpec
import android.security.keystore.KeyPermanentlyInvalidatedException
import android.security.keystore.KeyProperties
import java.security.GeneralSecurityException
import java.security.KeyStore
import java.security.ProviderException
import javax.crypto.AEADBadTagException
import javax.crypto.Cipher
import javax.crypto.KeyGenerator
import javax.crypto.SecretKey
import javax.crypto.spec.GCMParameterSpec

class SealedSecret(val iv: ByteArray, val ciphertext: ByteArray)

/** The stored secret can never be opened again; it has to be entered anew. */
class SecretLostException(cause: Throwable? = null) : GeneralSecurityException("stored secret is unusable", cause)

/**
 * Seals the playback password. Anything other than [SecretLostException] thrown
 * by [open] is treated as temporary, and the stored data is kept.
 */
interface SecretCipher {
    fun seal(plaintext: ByteArray, context: ByteArray): SealedSecret
    fun open(secret: SealedSecret, context: ByteArray): ByteArray
}

/** Where the encryption key lives; replaced by a key in memory in tests. */
interface KeySource {
    /** Null only if there is no key. Throws if the keystore cannot tell. */
    fun existing(): SecretKey?

    /** Replaces an existing key. */
    fun create(): SecretKey
}

/** AES-256-GCM. */
class AesGcmCipher(private val keys: KeySource) : SecretCipher {
    override fun seal(plaintext: ByteArray, context: ByteArray): SealedSecret {
        try {
            keys.existing()?.let { return seal(plaintext, context, it) }
        } catch (_: GeneralSecurityException) {
            // Whatever is wrong with the old key, new data deserves a new one.
        } catch (_: ProviderException) {
        }
        return seal(plaintext, context, keys.create())
    }

    private fun seal(plaintext: ByteArray, context: ByteArray, key: SecretKey): SealedSecret {
        val cipher = Cipher.getInstance(TRANSFORMATION)
        cipher.init(Cipher.ENCRYPT_MODE, key)
        cipher.updateAAD(context)
        return SealedSecret(cipher.iv, cipher.doFinal(plaintext))
    }

    override fun open(secret: SealedSecret, context: ByteArray): ByteArray {
        try {
            val key = keys.existing() ?: throw SecretLostException()
            val cipher = Cipher.getInstance(TRANSFORMATION)
            cipher.init(Cipher.DECRYPT_MODE, key, GCMParameterSpec(TAG_BITS, secret.iv))
            cipher.updateAAD(context)
            return cipher.doFinal(secret.ciphertext)
        } catch (error: AEADBadTagException) {
            throw SecretLostException(error)
        } catch (error: KeyPermanentlyInvalidatedException) {
            throw SecretLostException(error)
        }
    }

    private companion object {
        const val TRANSFORMATION = "AES/GCM/NoPadding"
        const val TAG_BITS = 128
    }
}

/** One non-exportable Android Keystore key. */
class AndroidKeySource(private val alias: String = "live-launcher-config-v1") : KeySource {
    // Not containsAlias(): it also answers false when the keystore has failed,
    // while getKey() returns null only for a missing key and throws otherwise.
    override fun existing(): SecretKey? =
        KeyStore.getInstance(PROVIDER).apply { load(null) }.getKey(alias, null) as? SecretKey

    override fun create(): SecretKey {
        val spec = KeyGenParameterSpec.Builder(
            alias,
            KeyProperties.PURPOSE_ENCRYPT or KeyProperties.PURPOSE_DECRYPT,
        )
            .setKeySize(256)
            .setBlockModes(KeyProperties.BLOCK_MODE_GCM)
            .setEncryptionPaddings(KeyProperties.ENCRYPTION_PADDING_NONE)
            .build()
        return KeyGenerator.getInstance(KeyProperties.KEY_ALGORITHM_AES, PROVIDER).run {
            init(spec)
            generateKey()
        }
    }

    private companion object {
        const val PROVIDER = "AndroidKeyStore"
    }
}
