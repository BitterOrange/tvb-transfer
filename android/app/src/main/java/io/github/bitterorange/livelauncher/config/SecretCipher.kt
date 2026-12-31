package io.github.bitterorange.livelauncher.config

import android.security.keystore.KeyPermanentlyInvalidatedException
import java.security.GeneralSecurityException
import java.security.KeyStore
import javax.crypto.AEADBadTagException
import javax.crypto.Cipher
import javax.crypto.SecretKey
import javax.crypto.spec.GCMParameterSpec

class SealedSecret(val iv: ByteArray, val ciphertext: ByteArray)

/** The stored secret can never be opened again; it has to be entered anew. */
class SecretLostException(cause: Throwable? = null) : GeneralSecurityException("stored secret is unusable", cause)

/**
 * Opens the sealed playback password. Anything other than [SecretLostException]
 * thrown by [open] is treated as temporary.
 */
interface SecretCipher {
    fun open(secret: SealedSecret, context: ByteArray): ByteArray
}

/** Where the encryption key lives; replaced by a key in memory in tests. */
interface KeySource {
    /** Null only if there is no key. Throws if the keystore cannot tell. */
    fun existing(): SecretKey?
}

/** AES-256-GCM. */
class AesGcmCipher(private val keys: KeySource) : SecretCipher {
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

    private companion object {
        const val PROVIDER = "AndroidKeyStore"
    }
}
