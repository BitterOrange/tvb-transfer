package io.github.bitterorange.livelauncher.adb

import java.io.ByteArrayInputStream
import java.io.ByteArrayOutputStream
import java.math.BigInteger
import java.net.Socket
import java.nio.ByteBuffer
import java.nio.ByteOrder
import java.security.KeyPairGenerator
import java.security.Principal
import java.security.PrivateKey
import java.security.SecureRandom
import java.security.Signature
import java.security.cert.CertificateFactory
import java.security.cert.X509Certificate
import java.security.interfaces.RSAPublicKey
import java.util.Base64
import javax.net.ssl.SSLContext
import javax.net.ssl.SSLEngine
import javax.net.ssl.X509ExtendedKeyManager
import javax.net.ssl.X509ExtendedTrustManager

/**
 * The identity that adb pairs with. It exists only in memory, so the permission
 * it carries ends with this object at the latest.
 */
internal class AdbKey {
    private val pair = KeyPairGenerator.getInstance("RSA").apply { initialize(2048) }.generateKeyPair()
    private val certificate = selfSigned()

    /** The key in the format of adbkey.pub. */
    val publicKeyLine: ByteArray = run {
        val modulus = (pair.public as RSAPublicKey).modulus
        val word = BigInteger.ONE.shiftLeft(32)
        val buffer = ByteBuffer.allocate(4 + 4 + KEY_BYTES + KEY_BYTES + 4).order(ByteOrder.LITTLE_ENDIAN)
        buffer.putInt(KEY_BYTES / 4)
        buffer.putInt((word - modulus.mod(word).modInverse(word)).toInt())
        buffer.put(littleEndian(modulus))
        buffer.put(littleEndian(BigInteger.ONE.shiftLeft(KEY_BYTES * 8 * 2).mod(modulus)))
        buffer.putInt((pair.public as RSAPublicKey).publicExponent.toInt())
        (Base64.getEncoder().encodeToString(buffer.array()) + " live-launcher\u0000").toByteArray()
    }

    /**
     * Accepts every server certificate, as adb itself does: adbd proves with the
     * pairing code that it is the right one, and only loopback is ever contacted.
     */
    val tls: SSLContext = SSLContext.getInstance("TLSv1.3").apply {
        init(arrayOf(Identity(pair.private, certificate)), arrayOf(AnyServer), SecureRandom())
    }

    private fun littleEndian(number: BigInteger): ByteArray {
        val big = number.toByteArray()
        return ByteArray(KEY_BYTES) { i -> big.getOrElse(big.size - 1 - i) { 0 } }
    }

    private fun selfSigned(): X509Certificate {
        val algorithm = der(0x30, der(0x06, SHA256_WITH_RSA), der(0x05))
        val name = der(0x30, der(0x31, der(0x30, der(0x06, COMMON_NAME), der(0x0C, "Live Launcher".toByteArray()))))
        val body = der(
            0x30,
            der(0xA0, der(0x02, byteArrayOf(2))),
            der(0x02, byteArrayOf(1)),
            algorithm,
            name,
            // The clock of a television may be wrong, so the dates allow everything.
            der(0x30, der(0x17, "700101000000Z".toByteArray()), der(0x18, "20991231235959Z".toByteArray())),
            name,
            pair.public.encoded,
        )
        val signature = Signature.getInstance("SHA256withRSA").run {
            initSign(pair.private)
            update(body)
            sign()
        }
        val whole = der(0x30, body, algorithm, der(0x03, byteArrayOf(0) + signature))
        return CertificateFactory.getInstance("X.509").generateCertificate(ByteArrayInputStream(whole)) as X509Certificate
    }

    private fun der(tag: Int, vararg parts: ByteArray): ByteArray {
        val size = parts.sumOf { it.size }
        val out = ByteArrayOutputStream()
        out.write(tag)
        when {
            size < 0x80 -> out.write(size)
            size < 0x100 -> out.write(byteArrayOf(0x81.toByte(), size.toByte()))
            else -> out.write(byteArrayOf(0x82.toByte(), (size shr 8).toByte(), size.toByte()))
        }
        parts.forEach(out::write)
        return out.toByteArray()
    }

    private class Identity(private val key: PrivateKey, private val certificate: X509Certificate) :
        X509ExtendedKeyManager() {
        override fun getClientAliases(type: String?, issuers: Array<out Principal>?) = arrayOf(ALIAS)
        override fun chooseClientAlias(types: Array<out String>?, issuers: Array<out Principal>?, socket: Socket?) = ALIAS
        override fun chooseEngineClientAlias(types: Array<out String>?, issuers: Array<out Principal>?, engine: SSLEngine?) =
            ALIAS
        override fun getServerAliases(type: String?, issuers: Array<out Principal>?): Array<String>? = null
        override fun chooseServerAlias(type: String?, issuers: Array<out Principal>?, socket: Socket?): String? = null
        override fun getCertificateChain(alias: String?) = arrayOf(certificate)
        override fun getPrivateKey(alias: String?) = key
    }

    @Suppress("CustomX509TrustManager", "TrustAllX509TrustManager")
    private object AnyServer : X509ExtendedTrustManager() {
        override fun checkClientTrusted(chain: Array<out X509Certificate>?, type: String?) = Unit
        override fun checkClientTrusted(chain: Array<out X509Certificate>?, type: String?, socket: Socket?) = Unit
        override fun checkClientTrusted(chain: Array<out X509Certificate>?, type: String?, engine: SSLEngine?) = Unit
        override fun checkServerTrusted(chain: Array<out X509Certificate>?, type: String?) = Unit
        override fun checkServerTrusted(chain: Array<out X509Certificate>?, type: String?, socket: Socket?) = Unit
        override fun checkServerTrusted(chain: Array<out X509Certificate>?, type: String?, engine: SSLEngine?) = Unit
        override fun getAcceptedIssuers(): Array<X509Certificate> = emptyArray()
    }

    private companion object {
        const val ALIAS = "adb"
        const val KEY_BYTES = 256
        val SHA256_WITH_RSA = byteArrayOf(0x2A, 0x86.toByte(), 0x48, 0x86.toByte(), 0xF7.toByte(), 0x0D, 1, 1, 11)
        val COMMON_NAME = byteArrayOf(0x55, 4, 3)
    }
}
