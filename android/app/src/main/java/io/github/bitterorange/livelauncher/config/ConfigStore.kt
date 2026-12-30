package io.github.bitterorange.livelauncher.config

import android.util.AtomicFile
import java.io.File
import java.io.FileNotFoundException
import java.util.Base64
import org.json.JSONException
import org.json.JSONObject

sealed interface StoredConfig {
    /** Nothing was ever configured. */
    data object Missing : StoredConfig

    /** The password is gone for good, but the address and username are known. */
    class PasswordLost(val url: String, val username: String) : StoredConfig

    /** Storage or keystore did not answer; try again later and keep the data. */
    class Unavailable(val cause: Exception) : StoredConfig

    class Ready(val config: ServerConfig) : StoredConfig
}

/**
 * Keeps one configuration. The address and username are stored readable so that
 * only the password has to be typed again if the keystore key is ever lost; both
 * are bound to the encrypted password as associated data.
 */
class ConfigStore(directory: File, private val cipher: SecretCipher) {
    private val file = AtomicFile(File(directory, "server.json"))

    @Synchronized
    fun load(): StoredConfig {
        val record = try {
            JSONObject(file.readFully().toString(Charsets.UTF_8))
        } catch (_: FileNotFoundException) {
            return StoredConfig.Missing
        } catch (_: JSONException) {
            return StoredConfig.Missing
        } catch (error: Exception) {
            return StoredConfig.Unavailable(error)
        }
        val url = record.optString(URL)
        val username = record.optString(USERNAME)
        return try {
            val secret = SealedSecret(decode(record.getString(IV)), decode(record.getString(PASSWORD)))
            val password = cipher.open(secret, context(url, username)).toString(Charsets.UTF_8)
            StoredConfig.Ready(ConfigParser.create(url, username, password))
        } catch (_: SecretLostException) {
            StoredConfig.PasswordLost(url, username)
        } catch (_: JSONException) {
            StoredConfig.PasswordLost(url, username)
        } catch (_: IllegalArgumentException) {
            StoredConfig.PasswordLost(url, username)
        } catch (_: ConfigException) {
            StoredConfig.PasswordLost(url, username)
        } catch (error: Exception) {
            StoredConfig.Unavailable(error)
        }
    }

    @Synchronized
    fun save(config: ServerConfig) {
        val url = config.url.toString()
        val secret = cipher.seal(config.password.toByteArray(), context(url, config.username))
        val record = JSONObject()
            .put(URL, url)
            .put(USERNAME, config.username)
            .put(IV, encode(secret.iv))
            .put(PASSWORD, encode(secret.ciphertext))
        val stream = file.startWrite()
        try {
            stream.write(record.toString().toByteArray())
            file.finishWrite(stream)
        } catch (error: Exception) {
            file.failWrite(stream)
            throw error
        }
    }

    private fun context(url: String, username: String) = "$url\n$username".toByteArray()
    private fun encode(bytes: ByteArray): String = Base64.getEncoder().encodeToString(bytes)
    private fun decode(text: String): ByteArray = Base64.getDecoder().decode(text)

    private companion object {
        const val URL = "url"
        const val USERNAME = "username"
        const val IV = "iv"
        const val PASSWORD = "sealed_password"
    }
}
