package io.github.bitterorange.livelauncher.network

import io.github.bitterorange.livelauncher.config.ServerConfig
import java.io.IOException
import java.util.concurrent.TimeUnit
import okhttp3.Credentials
import okhttp3.Interceptor
import okhttp3.OkHttpClient
import okhttp3.Response

/** A playlist pointed somewhere other than the configured server. */
class ForeignOriginException : IOException("request outside the configured server was blocked")

/**
 * Adds the account to requests for the configured origin and blocks everything
 * else before a connection is made. Failures are IOExceptions because OkHttp
 * rethrows other exceptions on its own threads, which would crash the launcher.
 */
class AuthInterceptor(private val config: ServerConfig, private val gate: AuthGate) : Interceptor {
    private val authorization = Credentials.basic(config.username, config.password, Charsets.UTF_8)

    override fun intercept(chain: Interceptor.Chain): Response {
        val request = chain.request()
        if (!config.sameOrigin(request.url)) throw ForeignOriginException()
        gate.check()
        val response = chain.proceed(request.newBuilder().header("Authorization", authorization).build())
        when {
            response.code == 401 -> gate.onUnauthorized()
            response.code == 429 -> gate.onRateLimited(response.header("Retry-After")?.trim()?.toLongOrNull())
            response.isSuccessful -> gate.onAccepted()
        }
        return response
    }
}

object RelayHttp {
    /** [base] lets tests trust a temporary certificate authority. */
    fun client(config: ServerConfig, gate: AuthGate, base: OkHttpClient = OkHttpClient()): OkHttpClient =
        base.newBuilder()
            .addInterceptor(AuthInterceptor(config, gate))
            .followRedirects(false)
            .followSslRedirects(false)
            .connectTimeout(8, TimeUnit.SECONDS)
            // The relay answers only once it holds the complete segment.
            .readTimeout(30, TimeUnit.SECONDS)
            // Finds connections that died while the device was asleep.
            .pingInterval(15, TimeUnit.SECONDS)
            .build()
}
