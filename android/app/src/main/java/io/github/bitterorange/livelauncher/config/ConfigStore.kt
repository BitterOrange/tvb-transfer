package io.github.bitterorange.livelauncher.config

import android.util.AtomicFile
import java.io.File
import java.io.FileNotFoundException
import java.util.Base64
import org.json.JSONException
import org.json.JSONObject

sealed interface StoredConfig {
    /** Nothing was ever configured, or the password is gone for good. */
    data object Missing : StoredConfig

    /** Storage or keystore did not answer; try again later and keep the data. */
    class Unavailable(val cause: Exception) : StoredConfig

    class Ready(val config: ServerConfig) : StoredConfig
}

/**
 * Reads the address and password that versions up to 1.3 stored. The way back
 * while devices are being bound: nothing is ever written here. Address and
 * username are bound to the encrypted password as associated data.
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
            StoredConfig.Missing
        } catch (_: JSONException) {
            StoredConfig.Missing
        } catch (_: IllegalArgumentException) {
            StoredConfig.Missing
        } catch (_: ConfigException) {
            StoredConfig.Missing
        } catch (error: Exception) {
            StoredConfig.Unavailable(error)
        }
    }

    private fun context(url: String, username: String) = "$url\n$username".toByteArray()
    private fun decode(text: String): ByteArray = Base64.getDecoder().decode(text)

    private companion object {
        const val URL = "url"
        const val USERNAME = "username"
        const val IV = "iv"
        const val PASSWORD = "sealed_password"
    }
}
