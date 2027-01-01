package io.github.bitterorange.livelauncher.device

import io.github.bitterorange.livelauncher.network.AuthGate
import io.github.bitterorange.livelauncher.network.GateClosedException
import io.github.bitterorange.livelauncher.network.RelayHttp
import io.github.bitterorange.livelauncher.network.retryAfterSeconds
import java.io.IOException
import java.io.InterruptedIOException
import java.util.concurrent.ExecutionException
import java.util.concurrent.FutureTask
import okhttp3.HttpUrl
import okhttp3.OkHttpClient
import okhttp3.Request
import okhttp3.Response
import org.json.JSONException
import org.json.JSONObject

/** The server does not know this television, or has no login for devices at all. */
class NotBoundException : IOException("this device is not bound")

/** A temporary keystore error; the key is kept. */
class KeyUnavailableException(cause: Throwable) : IOException("the keystore did not answer", cause)

/** Any other refusal, including a success without a usable answer. */
class DeviceAnswerException(val code: Int) : IOException("unexpected answer to the device login")

/**
 * Trades signatures of the device key for short-lived tokens. Knows nothing
 * about playback and never repeats anything by itself.
 */
class DeviceSession(
    val origin: HttpUrl,
    private val key: DeviceKey,
    private val gate: AuthGate,
    baseClient: OkHttpClient,
    private val now: () -> Long,
) {
    private class Token(val value: String, val renewAt: Long)

    private val client = RelayHttp.deviceClient(baseClient)
    @Volatile private var current: Token? = null

    /** The request that is under way, if any. Guarded by this. */
    private var running: FutureTask<Token>? = null

    val token: String? get() = current?.value

    val isRenewalDue: Boolean get() = current.let { it == null || now() >= it.renewAt }

    val keystoreBusyMs: Long get() = key.busyMs

    /** The Authorization header for playback, see [io.github.bitterorange.livelauncher.network.Login]. */
    fun authorization(rejected: String?): String {
        val old = rejected?.removePrefix(BEARER)
        return BEARER + ((if (old == null) token else null) ?: renew(old))
    }

    /**
     * Returns a token other than [rejected]. Blocks; whoever asks at the same
     * time shares one request and its result. Throws only IOExceptions.
     */
    fun renew(rejected: String?): String {
        var own: FutureTask<Token>? = null
        val task = synchronized(this) {
            token?.let { if (it != rejected) return it }
            running ?: FutureTask(::request).also {
                running = it
                own = it
            }
        }
        own?.let {
            it.run()
            finish(it)
        }
        return result(task).value
    }

    /** Leaves a request that may hang on a connection from before standby to itself. */
    @Synchronized
    fun abandon() {
        running = null
    }

    @Synchronized
    private fun finish(task: FutureTask<Token>) {
        if (running !== task) return
        running = null
        try {
            current = result(task)
        } catch (_: NotBoundException) {
            current = null
        } catch (_: IOException) {
            // The old token may still work.
        }
    }

    private fun result(task: FutureTask<Token>): Token = try {
        task.get()
    } catch (error: ExecutionException) {
        throw error.cause as? IOException ?: IOException(error.cause)
    } catch (_: InterruptedException) {
        Thread.currentThread().interrupt()
        throw InterruptedIOException()
    }

    private fun request(): Token {
        // A rejected password is no reason to wait here, a rate limit is.
        if (gate.limitedMs() > 0) throw GateClosedException(AuthGate.Reason.RATE_LIMITED)
        val nonce = ask("challenge", null).secret("nonce")
        val proof = try {
            key.sign { message(origin.host, it.id, nonce) }
        } catch (error: Exception) {
            throw KeyUnavailableException(error)
        }
        val askedAt = now()
        val identity = proof.identity
        val answer = ask("token", "TVB-Device ${identity.id}.${identity.key}.$nonce.${base64Url(proof.signature)}")
        val seconds = answer.optLong("renew_after", DEFAULT_RENEW_S).coerceIn(MIN_RENEW_S, MAX_RENEW_S)
        return Token(answer.secret("token"), askedAt + seconds * 1000)
    }

    private fun ask(name: String, authorization: String?): JSONObject {
        val request = Request.Builder().url(origin.newBuilder().encodedPath("/device/$name").build())
        authorization?.let { request.header("Authorization", it) }
        client.newCall(request.build()).execute().use { response ->
            if (response.code != 200) throw refusal(response)
            return try {
                JSONObject(response.peekBody(MAX_ANSWER_BYTES).string())
            } catch (_: JSONException) {
                throw DeviceAnswerException(200)
            }
        }
    }

    private fun refusal(response: Response): IOException {
        val challenge = response.headers("WWW-Authenticate").firstOrNull { it.startsWith("TVB-Device", ignoreCase = true) }
        return when (response.code) {
            // Servers without the device login ask for a password or know no such page.
            401 -> if (challenge == null || "unknown_device" in challenge) NotBoundException() else DeviceAnswerException(401)
            404 -> NotBoundException()
            429 -> {
                gate.onRateLimited(response.retryAfterSeconds())
                GateClosedException(AuthGate.Reason.RATE_LIMITED)
            }
            else -> DeviceAnswerException(response.code)
        }
    }

    /** Both values go into a header, where OkHttp does not accept every character. */
    private fun JSONObject.secret(name: String): String =
        (opt(name) as? String)?.takeIf(SECRET::matches) ?: throw DeviceAnswerException(200)

    companion object {
        private const val BEARER = "Bearer "
        private const val DEFAULT_RENEW_S = 1800L
        private const val MIN_RENEW_S = 60L
        private const val MAX_RENEW_S = 86_400L
        private const val MAX_ANSWER_BYTES = 4096L
        private val SECRET = Regex("[A-Za-z0-9_-]{1,512}")

        /** Binds a signature to its purpose, the server, the device and the moment. */
        internal fun message(host: String, id: String, nonce: String) = "tvb-transfer/device-token/v1\n$host\n$id\n$nonce"
    }
}
