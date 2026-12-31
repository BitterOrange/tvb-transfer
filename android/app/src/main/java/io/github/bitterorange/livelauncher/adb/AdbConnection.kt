package io.github.bitterorange.livelauncher.adb

import android.net.ssl.SSLSockets
import java.io.Closeable
import java.io.DataInputStream
import java.io.IOException
import java.io.OutputStream
import java.net.InetAddress
import java.net.InetSocketAddress
import java.net.Socket
import java.nio.ByteBuffer
import java.nio.ByteOrder
import java.security.GeneralSecurityException
import java.util.concurrent.Executors
import java.util.concurrent.TimeUnit
import javax.crypto.Cipher
import javax.crypto.Mac
import javax.crypto.spec.GCMParameterSpec
import javax.crypto.spec.SecretKeySpec
import javax.net.ssl.SSLSocket

/** adbd refused the code. */
internal class WrongCodeException : IOException("wrong pairing code")

/** Speaks to the adb daemon of this very device, and to nothing else. */
internal object LocalAdb {
    private const val TIMEOUT_MS = 10_000
    private const val DEADLINE_S = 40L
    private val clock = Executors.newSingleThreadScheduledExecutor { Thread(it, "adb-deadline").apply { isDaemon = true } }

    /** The read timeout alone would let a slow peer go on for ever. */
    internal fun <T> limited(socket: Socket, action: () -> T): T {
        val deadline = clock.schedule({ socket.close() }, DEADLINE_S, TimeUnit.SECONDS)
        try {
            return action()
        } finally {
            deadline.cancel(false)
        }
    }

    /** Makes adbd trust [key]. The code is the one shown in the system settings. */
    fun pair(port: Int, code: String, key: AdbKey) {
        open(port).use { plain ->
            limited(plain) {
                val socket = secure(plain, key)
                val exported = SSLSockets.exportKeyingMaterial(socket, "adb-label\u0000", null, 64)
                    ?: throw IOException("no keying material")
                Pairing(code.toByteArray() + exported).run(DataInputStream(socket.inputStream), socket.outputStream, key)
            }
        }
    }

    fun connect(port: Int, key: AdbKey): AdbConnection {
        val plain = open(port)
        try {
            return limited(plain) { AdbConnection(plain) { secure(it, key) } }
        } catch (error: Throwable) {
            plain.close()
            throw error
        }
    }

    private fun open(port: Int) = Socket().apply {
        soTimeout = TIMEOUT_MS
        tcpNoDelay = true
        connect(InetSocketAddress(InetAddress.getByAddress(byteArrayOf(127, 0, 0, 1)), port), TIMEOUT_MS)
    }

    private fun secure(plain: Socket, key: AdbKey): SSLSocket =
        (key.tls.socketFactory.createSocket(plain, "127.0.0.1", plain.port, true) as SSLSocket).apply {
            enabledProtocols = arrayOf("TLSv1.3")
            startHandshake()
        }
}

/** The exchange inside the TLS connection to the pairing port. */
internal class Pairing(password: ByteArray, private val client: Boolean = true) {
    private val spake = if (client) Spake2(true, CLIENT, SERVER, password) else Spake2(false, SERVER, CLIENT, password)

    /** Returns what the other side says about itself. */
    fun run(input: DataInputStream, output: OutputStream, key: AdbKey): ByteArray {
        send(output, SPAKE2_MESSAGE, spake.message)
        val secret = try {
            derive(spake.process(receive(input, SPAKE2_MESSAGE)))
        } catch (error: IllegalArgumentException) {
            throw IOException(error)
        }
        val info = ByteArray(PEER_INFO_SIZE) // The first byte, 0, announces an RSA key.
        key.publicKeyLine.copyInto(info, 1)
        send(output, PEER_INFO, crypt(Cipher.ENCRYPT_MODE, secret, info))
        // With a wrong code adbd cannot read ours and hangs up, or we cannot read its answer.
        val answer = try {
            receive(input, PEER_INFO)
        } catch (_: IOException) {
            throw WrongCodeException()
        }
        return try {
            crypt(Cipher.DECRYPT_MODE, secret, answer)
        } catch (_: GeneralSecurityException) {
            throw WrongCodeException()
        }
    }

    private fun send(output: OutputStream, type: Int, payload: ByteArray) {
        val header = ByteBuffer.allocate(6).put(1).put(type.toByte()).putInt(payload.size).array()
        output.write(header + payload)
        output.flush()
    }

    private fun receive(input: DataInputStream, type: Int): ByteArray {
        val version = input.readUnsignedByte()
        val actual = input.readUnsignedByte()
        val size = input.readInt()
        if (version != 1 || actual != type || size !in 1..2 * PEER_INFO_SIZE) throw IOException("unexpected answer")
        return ByteArray(size).also(input::readFully)
    }

    /** HKDF-SHA256 without salt; one block is enough. */
    private fun derive(material: ByteArray): ByteArray {
        fun hmac(key: ByteArray, data: ByteArray) =
            Mac.getInstance("HmacSHA256").apply { init(SecretKeySpec(key, "HmacSHA256")) }.doFinal(data)
        return hmac(hmac(ByteArray(32), material), "adb pairing_auth aes-128-gcm key".toByteArray() + 1).copyOf(16)
    }

    /** Each direction sends one message, so the counter in the nonce stays 0. */
    private fun crypt(mode: Int, secret: ByteArray, data: ByteArray): ByteArray =
        Cipher.getInstance("AES/GCM/NoPadding").run {
            init(mode, SecretKeySpec(secret, "AES"), GCMParameterSpec(128, ByteArray(12)))
            doFinal(data)
        }

    private companion object {
        const val SPAKE2_MESSAGE = 0
        const val PEER_INFO = 1
        const val PEER_INFO_SIZE = 8192
        val CLIENT = "adb pair client\u0000".toByteArray()
        val SERVER = "adb pair server\u0000".toByteArray()
    }
}

/** A minimal adb host: one command at a time. */
internal class AdbConnection(private val plain: Socket, secure: (Socket) -> Socket) : Closeable {
    private var socket = plain
    private var input = DataInputStream(plain.getInputStream())
    private var nextId = 1

    init {
        send(CNXN, VERSION, MAX_PAYLOAD, "host::\u0000".toByteArray())
        var answer = receive()
        if (answer.command == STLS) {
            send(STLS, TLS_VERSION, 0)
            socket = secure(plain)
            input = DataInputStream(socket.getInputStream())
            answer = receive()
        }
        // A daemon that does not know our key asks for a signature instead.
        if (answer.command != CNXN) throw IOException("adb refused the connection")
    }

    /** Runs a command and returns its output and exit code. */
    fun shell(command: String): ShellResult = LocalAdb.limited(plain) { run(command) }

    private fun run(command: String): ShellResult {
        val id = nextId++
        // The plain shell service has no exit code of its own.
        send(OPEN, id, 0, "shell:($command) 2>&1; echo \"$EXIT\$?\"\u0000".toByteArray())
        val output = StringBuilder()
        while (true) {
            val message = receive()
            if (message.second != id) continue // Left over from an earlier command.
            when (message.command) {
                WRTE -> {
                    output.append(String(message.payload))
                    if (output.length > MAX_OUTPUT) throw IOException("too much output")
                    send(OKAY, id, message.first)
                }
                CLSE -> {
                    send(CLSE, id, message.first)
                    val text = output.toString()
                    val code = text.substringAfterLast(EXIT, "").trim().toIntOrNull()
                        ?: throw IOException("the command was cut off")
                    return ShellResult(code, text.substringBeforeLast(EXIT).trim())
                }
            }
        }
    }

    override fun close() = socket.close()

    private class Message(val command: Int, val first: Int, val second: Int, val payload: ByteArray)

    private fun send(command: Int, first: Int, second: Int, payload: ByteArray = ByteArray(0)) {
        val header = ByteBuffer.allocate(HEADER + payload.size).order(ByteOrder.LITTLE_ENDIAN)
            .putInt(command).putInt(first).putInt(second).putInt(payload.size)
            .putInt(payload.sumOf { it.toInt() and 0xFF }).putInt(command.inv()).put(payload)
        socket.getOutputStream().run {
            write(header.array())
            flush()
        }
    }

    private fun receive(): Message {
        val header = ByteBuffer.wrap(ByteArray(HEADER).also(input::readFully)).order(ByteOrder.LITTLE_ENDIAN)
        val command = header.getInt()
        val first = header.getInt()
        val second = header.getInt()
        val size = header.getInt()
        header.getInt()
        if (header.getInt() != command.inv() || size !in 0..MAX_PAYLOAD) throw IOException("not an adb message")
        return Message(command, first, second, ByteArray(size).also(input::readFully))
    }

    private companion object {
        const val HEADER = 24
        const val VERSION = 0x01000001
        const val TLS_VERSION = 0x01000000
        const val MAX_PAYLOAD = 256 * 1024
        const val MAX_OUTPUT = 1024 * 1024
        const val EXIT = "live-launcher-exit="
        const val CNXN = 0x4e584e43
        const val STLS = 0x534c5453
        const val OPEN = 0x4e45504f
        const val OKAY = 0x59414b4f
        const val WRTE = 0x45545257
        const val CLSE = 0x45534c43
    }
}

internal class ShellResult(val code: Int, val output: String)
