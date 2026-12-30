package io.github.bitterorange.livelauncher.config

import android.util.JsonReader
import android.util.JsonToken
import java.io.IOException
import java.io.StringReader
import java.nio.ByteBuffer
import java.nio.charset.CharacterCodingException
import java.nio.charset.CodingErrorAction
import okhttp3.HttpUrl
import okhttp3.HttpUrl.Companion.toHttpUrlOrNull

/** Playback address and account. [toString] never reveals the account. */
class ServerConfig(val url: HttpUrl, val username: String, val password: String) {
    fun sameOrigin(other: HttpUrl): Boolean = url.sameOriginAs(other)

    override fun toString(): String = "ServerConfig(redacted)"
}

fun HttpUrl.sameOriginAs(other: HttpUrl): Boolean =
    scheme == other.scheme && host == other.host && port == other.port

/** Why a configuration was rejected. Names are safe to show and to report over adb. */
enum class ConfigProblem {
    TOO_LARGE,
    NOT_JSON,
    UNKNOWN_FIELD,
    DUPLICATE_FIELD,
    MISSING_FIELD,
    BAD_URL,
    NOT_HTTPS,
    URL_HAS_ACCOUNT,
    URL_HAS_QUERY,
    BAD_USERNAME,
    BAD_PASSWORD,
}

class ConfigException(val problem: ConfigProblem) : Exception(problem.name)

object ConfigParser {
    const val MAX_BYTES = 8 * 1024
    private const val DEFAULT_PATH = "/hls/live.m3u8"

    // Limits enforced by the relay's Basic authentication.
    private const val MAX_USERNAME_BYTES = 64
    private const val MAX_PASSWORD_BYTES = 1024

    /** Parses `{"url": ..., "username": ..., "password": ...}` strictly. */
    fun parseJson(bytes: ByteArray): ServerConfig {
        if (bytes.size > MAX_BYTES) throw ConfigException(ConfigProblem.TOO_LARGE)
        val values = HashMap<String, String>()
        try {
            val text = Charsets.UTF_8.newDecoder()
                .onMalformedInput(CodingErrorAction.REPORT)
                .onUnmappableCharacter(CodingErrorAction.REPORT)
                .decode(ByteBuffer.wrap(bytes)).toString().removePrefix("\uFEFF")
            JsonReader(StringReader(text)).use { reader ->
                reader.beginObject()
                while (reader.hasNext()) {
                    val name = reader.nextName()
                    if (name !in FIELDS) throw ConfigException(ConfigProblem.UNKNOWN_FIELD)
                    if (name in values) throw ConfigException(ConfigProblem.DUPLICATE_FIELD)
                    if (reader.peek() != JsonToken.STRING) throw ConfigException(ConfigProblem.NOT_JSON)
                    values[name] = reader.nextString()
                }
                reader.endObject()
                if (reader.peek() != JsonToken.END_DOCUMENT) throw ConfigException(ConfigProblem.NOT_JSON)
            }
        } catch (_: CharacterCodingException) {
            throw ConfigException(ConfigProblem.NOT_JSON)
        } catch (_: IOException) {
            throw ConfigException(ConfigProblem.NOT_JSON)
        } catch (_: IllegalStateException) {
            throw ConfigException(ConfigProblem.NOT_JSON)
        }
        return create(
            values["url"] ?: throw ConfigException(ConfigProblem.MISSING_FIELD),
            values["username"] ?: throw ConfigException(ConfigProblem.MISSING_FIELD),
            values["password"] ?: throw ConfigException(ConfigProblem.MISSING_FIELD),
        )
    }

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

    private val FIELDS = setOf("url", "username", "password")
}
