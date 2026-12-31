package io.github.bitterorange.livelauncher

import io.github.bitterorange.livelauncher.adb.AdbConnection
import io.github.bitterorange.livelauncher.adb.AdbKey
import io.github.bitterorange.livelauncher.adb.Pairing
import io.github.bitterorange.livelauncher.adb.Spake2
import io.github.bitterorange.livelauncher.adb.WrongCodeException
import java.io.DataInputStream
import java.net.InetAddress
import java.net.ServerSocket
import java.net.Socket
import java.nio.ByteBuffer
import java.nio.ByteOrder
import java.util.Base64
import java.util.concurrent.CompletableFuture
import java.util.concurrent.ExecutionException
import org.junit.Assert.assertArrayEquals
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertThrows
import org.junit.Assert.assertTrue
import org.junit.Test

class AdbTest {
    private fun <T> connected(server: (Socket) -> T, client: (Socket) -> Unit): T {
        ServerSocket(0, 1, InetAddress.getLoopbackAddress()).use { listener ->
            val served = CompletableFuture.supplyAsync { listener.accept().use(server) }
            Socket(listener.inetAddress, listener.localPort).use(client)
            return served.get()
        }
    }

    @Test
    fun bothSidesOfSpakeAgreeOnlyWithTheSamePassword() {
        val names = "client".toByteArray() to "server".toByteArray()
        val client = Spake2(true, names.first, names.second, "123456".toByteArray())
        val server = Spake2(false, names.second, names.first, "123456".toByteArray())
        assertArrayEquals(client.process(server.message), server.process(client.message))
        val other = Spake2(false, names.second, names.first, "123457".toByteArray())
        assertFalse(client.process(other.message).contentEquals(other.process(client.message)))
        assertThrows(IllegalArgumentException::class.java) { client.process(ByteArray(32) { -1 }) }
    }

    @Test
    fun pairingHandsOverTheKey() {
        val key = AdbKey()
        val received = connected(
            { Pairing("482913".toByteArray(), client = false).run(DataInputStream(it.inputStream), it.outputStream, AdbKey()) },
            { Pairing("482913".toByteArray()).run(DataInputStream(it.inputStream), it.outputStream, key) },
        )
        assertEquals(8192, received.size)
        assertEquals(0, received[0].toInt())
        assertEquals(String(key.publicKeyLine), String(received, 1, key.publicKeyLine.size))
        val encoded = String(key.publicKeyLine).substringBefore(' ')
        assertEquals(524, Base64.getDecoder().decode(encoded).size)
    }

    @Test
    fun wrongCodeIsRecognised() {
        assertThrows(ExecutionException::class.java) {
            connected(
                { Pairing("111111".toByteArray(), client = false).run(DataInputStream(it.inputStream), it.outputStream, AdbKey()) },
                {
                    assertThrows(WrongCodeException::class.java) {
                        Pairing("222222".toByteArray()).run(DataInputStream(it.inputStream), it.outputStream, AdbKey())
                    }
                },
            )
        }
    }

    @Test
    fun shellReturnsOutputAndExitCode() {
        val daemon = { socket: Socket ->
            val input = DataInputStream(socket.inputStream)
            fun send(command: String, first: Int, second: Int, text: String) = socket.outputStream.write(
                ByteBuffer.allocate(24 + text.length).order(ByteOrder.LITTLE_ENDIAN).put(command.toByteArray())
                    .putInt(first).putInt(second).putInt(text.length).putInt(text.sumOf { it.code })
                    .putInt(ByteBuffer.wrap(command.toByteArray()).order(ByteOrder.LITTLE_ENDIAN).getInt().inv())
                    .put(text.toByteArray()).array(),
            )
            fun receive(): String {
                val header = ByteArray(24).also(input::readFully)
                val size = ByteBuffer.wrap(header).order(ByteOrder.LITTLE_ENDIAN).getInt(12)
                return String(header, 0, 4) + String(ByteArray(size).also(input::readFully))
            }
            val seen = mutableListOf(receive())
            send("CNXN", 0x01000001, 4096, "device::")
            seen += receive()
            send("OKAY", 7, 1, "")
            send("WRTE", 7, 1, "new state: disabled\nlive-launcher-")
            seen += receive()
            send("WRTE", 7, 1, "exit=3\n")
            seen += receive()
            send("CLSE", 7, 1, "")
            seen
        }
        val seen = connected(daemon) { socket ->
            val result = AdbConnection(socket) { error("no TLS expected") }.shell("pm disable x")
            assertEquals(3, result.code)
            assertEquals("new state: disabled", result.output)
        }
        assertTrue(seen[1], seen[1].startsWith("OPENshell:(pm disable x) 2>&1;"))
        assertEquals(listOf("OKAY", "OKAY"), seen.drop(2))
    }
}
