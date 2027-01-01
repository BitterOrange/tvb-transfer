package io.github.bitterorange.livelauncher.network

import java.io.IOException
import java.util.concurrent.TimeUnit
import okhttp3.HttpUrl
import okhttp3.Interceptor
import okhttp3.OkHttpClient
import okhttp3.Response

/** A playlist pointed somewhere other than the configured server. */
class ForeignOriginException : IOException("request outside the configured server was blocked")

fun HttpUrl.sameOriginAs(other: HttpUrl): Boolean =
    scheme == other.scheme && host == other.host && port == other.port

internal fun Response.retryAfterSeconds(): Long? = header("Retry-After")?.trim()?.toLongOrNull()

/** Supplies the Authorization header. Runs on network threads and may block; throws only IOExceptions. */
fun interface Login {
    /** [rejected] is a header that the server has just refused. Null if there is no other. */
    fun authorization(rejected: String?): String?
}

/**
 * Adds the login to requests for the configured origin and blocks everything
 * else before a connection is made. Failures are IOExceptions because OkHttp
 * rethrows other exceptions on its own threads, which would crash the launcher.
 */
class AuthInterceptor(private val origin: HttpUrl, private val login: Login, private val gate: AuthGate) : Interceptor {
    override fun intercept(chain: Interceptor.Chain): Response {
        val request = chain.request()
        if (!origin.sameOriginAs(request.url)) throw ForeignOriginException()
        gate.check()
        val first = login.authorization(null)
        var response = chain.proceed(request.newBuilder().header("Authorization", first.orEmpty()).build())
        if (response.code == 401) {
            val second = try {
                login.authorization(first)
            } catch (error: Throwable) {
                response.close()
                throw error
            }
            if (second != null) {
                response.close()
                response = chain.proceed(request.newBuilder().header("Authorization", second).build())
            }
        }
        when {
            response.code == 401 -> gate.onUnauthorized()
            response.code == 429 -> gate.onRateLimited(response.retryAfterSeconds())
            response.isSuccessful -> gate.onAccepted()
        }
        return response
    }
}

object RelayHttp {
    fun client(origin: HttpUrl, login: Login, gate: AuthGate, base: OkHttpClient): OkHttpClient =
        builder(base)
            .addInterceptor(AuthInterceptor(origin, login, gate))
            // The relay answers only once it holds the complete segment.
            .readTimeout(30, TimeUnit.SECONDS)
            .build()

    /** For the device login, whose answers are small and immediate. */
    fun deviceClient(base: OkHttpClient): OkHttpClient = builder(base).callTimeout(15, TimeUnit.SECONDS).build()

    private fun builder(base: OkHttpClient) = base.newBuilder()
        .followRedirects(false)
        .followSslRedirects(false)
        .connectTimeout(8, TimeUnit.SECONDS)
        // Finds dead connections. On a slow link the answer waits behind a whole
        // segment, so a short time would cut downloads that are almost complete.
        .pingInterval(30, TimeUnit.SECONDS)
}
