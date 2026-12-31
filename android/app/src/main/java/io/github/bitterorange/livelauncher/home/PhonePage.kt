package io.github.bitterorange.livelauncher.home

import java.io.BufferedInputStream
import java.io.Closeable
import java.io.FilterInputStream
import java.io.IOException
import java.io.InputStream
import java.net.Inet4Address
import java.net.InetAddress
import java.net.InetSocketAddress
import java.net.ServerSocket
import java.net.Socket
import java.net.SocketException
import java.net.URLDecoder
import java.security.MessageDigest
import java.security.SecureRandom
import java.util.concurrent.ArrayBlockingQueue
import java.util.concurrent.RejectedExecutionException
import java.util.concurrent.ThreadPoolExecutor
import java.util.concurrent.TimeUnit

/** What the page asks for. */
internal sealed interface PhoneRequest {
    data object Page : PhoneRequest
    data object Status : PhoneRequest
    data class Action(val name: String, val fields: Map<String, String>) : PhoneRequest
}

/**
 * A tiny web server for one page in the home network, which exists only while
 * somebody sets up the television. The random path is the permission: whoever
 * knows it has seen the television's screen. No password ever passes through.
 */
internal class PhonePage(address: InetAddress, private val answer: (PhoneRequest) -> String?) : Closeable {
    private val token = ByteArray(8).also(SecureRandom()::nextBytes).joinToString("") { "%02x".format(it) }
    private val listener = ServerSocket().apply { bind(InetSocketAddress(address, 0), 16) }
    private val workers = ThreadPoolExecutor(4, 4, 5, TimeUnit.SECONDS, ArrayBlockingQueue(16))

    val url = "http://${address.hostAddress}:${listener.localPort}/$token/"

    init {
        workers.allowCoreThreadTimeOut(true)
        Thread(::accept, "phone-page").apply { isDaemon = true }.start()
    }

    override fun close() {
        listener.close()
        workers.shutdown()
    }

    private fun accept() {
        while (true) {
            val socket = try {
                listener.accept()
            } catch (_: SocketException) {
                return
            } catch (_: IOException) {
                continue
            }
            try {
                workers.execute { socket.use { runCatching { serve(it) } } }
            } catch (_: RejectedExecutionException) {
                socket.close()
            }
        }
    }

    private fun serve(socket: Socket) {
        socket.soTimeout = 5_000
        val input = Limited(BufferedInputStream(socket.inputStream))
        val (method, path) = line(input).split(' ').also { if (it.size != 3) return reply(socket, 400, "") }
        val parts = path.split('/')
        val known = parts.size == 3 && MessageDigest.isEqual(parts[1].toByteArray(), token.toByteArray())
        if (!known) return reply(socket, 404, "")
        var length = 0
        for (i in 0..MAX_HEADERS) {
            val header = line(input)
            if (header.isEmpty()) break
            if (i == MAX_HEADERS) return reply(socket, 400, "")
            if (header.startsWith("content-length:", ignoreCase = true)) {
                length = header.substringAfter(':').trim().toIntOrNull() ?: return reply(socket, 400, "")
            }
        }
        if (length !in 0..MAX_BODY) return reply(socket, 400, "")
        val request = when {
            method == "GET" && parts[2] == "" -> PhoneRequest.Page
            method == "GET" && parts[2] == "status" -> PhoneRequest.Status
            method == "POST" -> PhoneRequest.Action(parts[2], form(input, length))
            else -> return reply(socket, 404, "")
        }
        val body = answer(request) ?: return reply(socket, 404, "")
        reply(socket, 200, body, if (request == PhoneRequest.Page) "text/html" else "application/json")
    }

    /** The read timeout alone would let a slow visitor keep a worker for ever. */
    private class Limited(input: InputStream) : FilterInputStream(input) {
        private val end = System.nanoTime() + MAX_NANOS

        override fun read(): Int = check { super.read() }
        override fun read(bytes: ByteArray, offset: Int, count: Int): Int = check { super.read(bytes, offset, count) }

        private inline fun check(read: () -> Int): Int {
            if (System.nanoTime() - end > 0) throw IOException("too slow")
            return read()
        }
    }

    private fun line(input: InputStream): String {
        val text = StringBuilder()
        while (true) {
            when (val next = input.read()) {
                -1 -> throw IOException("closed")
                '\n'.code -> return text.trimEnd('\r').toString()
                else -> text.append(next.toChar())
            }
            if (text.length > MAX_LINE) throw IOException("too long")
        }
    }

    private fun form(input: InputStream, length: Int): Map<String, String> {
        val body = ByteArray(length)
        var done = 0
        while (done < length) {
            val count = input.read(body, done, length - done)
            if (count < 0) throw IOException("closed")
            done += count
        }
        return String(body).split('&').filter { '=' in it }.associate {
            it.substringBefore('=') to URLDecoder.decode(it.substringAfter('='), "UTF-8")
        }
    }

    private fun reply(socket: Socket, status: Int, body: String, type: String = "text/plain") {
        val bytes = body.toByteArray()
        val head = "HTTP/1.1 $status -\r\nContent-Type: $type; charset=utf-8\r\nContent-Length: ${bytes.size}\r\n" +
            "Cache-Control: no-store\r\nReferrer-Policy: no-referrer\r\nX-Frame-Options: DENY\r\n" +
            "Content-Security-Policy: default-src 'none'; style-src 'unsafe-inline'; script-src 'unsafe-inline'; connect-src 'self'\r\n" +
            "Connection: close\r\n\r\n"
        socket.outputStream.run {
            write(head.toByteArray() + bytes)
            flush()
        }
    }

    companion object {
        private const val MAX_LINE = 4096
        private const val MAX_HEADERS = 64
        private const val MAX_BODY = 1024
        private const val MAX_NANOS = 10_000_000_000

        /** Only addresses of a home network; the page must not face the internet. */
        fun isUsable(address: InetAddress) = address is Inet4Address && address.isSiteLocalAddress
    }
}
