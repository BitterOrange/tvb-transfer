package io.github.bitterorange.livelauncher.config

import okhttp3.HttpUrl
import okhttp3.HttpUrl.Companion.toHttpUrlOrNull

/** Playback address and account. [toString] never reveals the account. */
class ServerConfig(val url: HttpUrl, val username: String, val password: String) {
    override fun toString(): String = "ServerConfig(redacted)"
}

/** Why a stored configuration was rejected. */
enum class ConfigProblem {
    BAD_URL,
    NOT_HTTPS,
    URL_HAS_ACCOUNT,
    URL_HAS_QUERY,
    BAD_USERNAME,
    BAD_PASSWORD,
}

class ConfigException(val problem: ConfigProblem) : Exception(problem.name)

object ConfigParser {
    private const val DEFAULT_PATH = "/hls/live.m3u8"

    // Limits enforced by the relay's Basic authentication.
    private const val MAX_USERNAME_BYTES = 64
    private const val MAX_PASSWORD_BYTES = 1024

    fun create(url: String, username: String, password: String): ServerConfig =
        ServerConfig(parseUrl(url), checkUsername(username), checkPassword(password))

    fun parseUrl(raw: String): HttpUrl {
        val url = raw.trim().toHttpUrlOrNull() ?: throw ConfigException(ConfigProblem.BAD_URL)
        if (url.scheme != "https") throw ConfigException(ConfigProblem.NOT_HTTPS)
        if (url.username.isNotEmpty() || url.password.isNotEmpty()) {
            throw ConfigException(ConfigProblem.URL_HAS_ACCOUNT)
        }
        if (url.query != null || url.fragment != null) throw ConfigException(ConfigProblem.URL_HAS_QUERY)
        return when (url.encodedPath) {
            // The legacy entry only redirects, and redirects are disabled.
            "/", "/live.m3u8" -> url.newBuilder().encodedPath(DEFAULT_PATH).build()
            else -> url
        }
    }

    private fun checkUsername(value: String): String {
        val valid = value.isNotEmpty() && ':' !in value && value.none { it.isISOControl() } &&
            value.toByteArray().size <= MAX_USERNAME_BYTES
        if (!valid) throw ConfigException(ConfigProblem.BAD_USERNAME)
        return value
    }

    private fun checkPassword(value: String): String {
        val valid = value.isNotEmpty() && value.none { it.isISOControl() } &&
            value.toByteArray().size <= MAX_PASSWORD_BYTES
        if (!valid) throw ConfigException(ConfigProblem.BAD_PASSWORD)
        return value
    }
}
