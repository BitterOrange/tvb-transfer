package io.github.bitterorange.livelauncher.config

import android.security.keystore.KeyGenParameterSpec
import android.security.keystore.KeyPermanentlyInvalidatedException
import android.security.keystore.KeyProperties
import java.security.GeneralSecurityException
import java.security.KeyStore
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

/** AES-256-GCM with a non-exportable Android Keystore key. */
class KeystoreCipher(private val alias: String = "live-launcher-config-v1") : SecretCipher {
    override fun seal(plaintext: ByteArray, context: ByteArray): SealedSecret = try {
        seal(plaintext, context, existingKey() ?: createKey())
    } catch (_: KeyPermanentlyInvalidatedException) {
        seal(plaintext, context, createKey())
    }

    private fun seal(plaintext: ByteArray, context: ByteArray, key: SecretKey): SealedSecret {
        val cipher = Cipher.getInstance(TRANSFORMATION)
        cipher.init(Cipher.ENCRYPT_MODE, key)
        cipher.updateAAD(context)
        return SealedSecret(cipher.iv, cipher.doFinal(plaintext))
    }

    override fun open(secret: SealedSecret, context: ByteArray): ByteArray {
        val key = existingKey() ?: throw SecretLostException()
        try {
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

    private fun existingKey(): SecretKey? {
        val store = KeyStore.getInstance(PROVIDER).apply { load(null) }
        // containsAlias separates "no key" from a keystore that is not answering.
        if (!store.containsAlias(alias)) return null
        return store.getKey(alias, null) as? SecretKey
    }

    private fun createKey(): SecretKey {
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
        const val TRANSFORMATION = "AES/GCM/NoPadding"
        const val TAG_BITS = 128
    }
}
