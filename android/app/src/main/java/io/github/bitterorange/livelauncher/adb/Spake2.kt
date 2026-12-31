package io.github.bitterorange.livelauncher.adb

import java.math.BigInteger
import java.nio.ByteBuffer
import java.nio.ByteOrder
import java.security.MessageDigest
import java.security.SecureRandom

/**
 * SPAKE2 over edwards25519, as in BoringSSL and thus in adb pairing. Both sides
 * prove that they know the same code without revealing it.
 *
 * BigInteger does not hide timing. That is acceptable for a code that is valid
 * once, shown for a minute, and used within this device.
 */
internal class Spake2(
    private val client: Boolean,
    private val myName: ByteArray,
    private val theirName: ByteArray,
    password: ByteArray,
    random: SecureRandom = SecureRandom(),
) {
    private val passwordHash = sha512(password)

    /** A multiple of eight with the same effect on points of the main group. */
    private val passwordScalar = littleEndian(passwordHash).mod(ORDER).let { scalar ->
        generateSequence(scalar) { it + ORDER }.first { it.toInt() and 7 == 0 }
    }
    private val secret = BigInteger(512, random).mod(ORDER).shiftLeft(3).mod(TWO_256)

    val message: ByteArray = (BASE * secret + (if (client) M else N) * passwordScalar).encode()

    /** The shared key, or an exception if the message is not a point. */
    fun process(theirs: ByteArray): ByteArray {
        val peer = Point.decode(theirs) + (if (client) N else M) * passwordScalar.negate().mod(ORDER * EIGHT)
        val shared = (peer * secret).encode()
        val digest = MessageDigest.getInstance("SHA-512")
        val transcript = if (client) {
            listOf(myName, theirName, message, theirs)
        } else {
            listOf(theirName, myName, theirs, message)
        }
        for (part in transcript + listOf(shared, passwordHash)) {
            digest.update(ByteBuffer.allocate(8).order(ByteOrder.LITTLE_ENDIAN).putLong(part.size.toLong()).array())
            digest.update(part)
        }
        return digest.digest()
    }

    /** In extended coordinates: x = X/Z, y = Y/Z, x*y = T/Z. */
    private class Point(val x: BigInteger, val y: BigInteger, val z: BigInteger, val t: BigInteger) {
        operator fun plus(other: Point): Point {
            val a = (y - x) * (other.y - other.x) % P
            val b = (y + x) * (other.y + other.x) % P
            val c = t * D2 % P * other.t % P
            val d = z * other.z.shiftLeft(1) % P
            val e = b - a
            val f = d - c
            val g = d + c
            val h = b + a
            return Point((e * f).mod(P), (g * h).mod(P), (f * g).mod(P), (e * h).mod(P))
        }

        operator fun times(scalar: BigInteger): Point {
            var result = ZERO
            for (bit in scalar.bitLength() - 1 downTo 0) {
                result += result
                if (scalar.testBit(bit)) result += this
            }
            return result
        }

        fun encode(): ByteArray {
            val inverse = z.modInverse(P)
            val affineX = (x * inverse).mod(P)
            var bits = (y * inverse).mod(P)
            if (affineX.testBit(0)) bits = bits.setBit(255)
            val big = bits.toByteArray()
            return ByteArray(32) { i -> big.getOrElse(big.size - 1 - i) { 0 } }
        }

        companion object {
            fun decode(bytes: ByteArray): Point {
                require(bytes.size == 32) { "not a point" }
                val bits = littleEndian(bytes)
                val y = bits.clearBit(255)
                require(y < P) { "not a point" }
                val square = y * y % P
                val ratio = (square - BigInteger.ONE) * (D * square + BigInteger.ONE).modInverse(P)
                var x = ratio.modPow((P + BigInteger.valueOf(3)).shiftRight(3), P)
                if ((x * x - ratio).mod(P).signum() != 0) x = x * ROOT_OF_MINUS_ONE % P
                require((x * x - ratio).mod(P).signum() == 0) { "not a point" }
                if (x.testBit(0) != bits.testBit(255)) x = (P - x).mod(P)
                return Point(x, y, BigInteger.ONE, x * y % P)
            }
        }
    }

    private companion object {
        val EIGHT: BigInteger = BigInteger.valueOf(8)
        val TWO_256: BigInteger = BigInteger.ONE.shiftLeft(256)
        val P: BigInteger = BigInteger.ONE.shiftLeft(255) - BigInteger.valueOf(19)
        val ORDER: BigInteger = BigInteger.ONE.shiftLeft(252) + BigInteger("27742317777372353535851937790883648493")
        val D: BigInteger = (BigInteger.valueOf(-121665) * BigInteger.valueOf(121666).modInverse(P)).mod(P)
        val D2: BigInteger = D.shiftLeft(1).mod(P)
        val ROOT_OF_MINUS_ONE: BigInteger =
            BigInteger.TWO.modPow((P - BigInteger.ONE).shiftRight(2), P)
        val ZERO = Point(BigInteger.ZERO, BigInteger.ONE, BigInteger.ONE, BigInteger.ZERO)
        val BASE = point("5866666666666666666666666666666666666666666666666666666666666666")

        // Fixed by the protocol; made from public seeds, see BoringSSL's spake25519.
        val M = point("5ada7e4bf6ddd9adb6626d32131c6b5c51a1e347a3478f53cfcf441b88eed12e")
        val N = point("10e3df0ae37d8e7a99b5fe74b44672103dbddcbd06af680d71329a11693bc778")

        fun point(hex: String) = Point.decode(hex.chunked(2).map { it.toInt(16).toByte() }.toByteArray())
        fun littleEndian(bytes: ByteArray) = BigInteger(1, bytes.reversedArray())
        fun sha512(bytes: ByteArray): ByteArray = MessageDigest.getInstance("SHA-512").digest(bytes)
    }
}
