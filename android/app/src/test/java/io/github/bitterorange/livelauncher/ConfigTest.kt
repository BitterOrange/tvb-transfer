package io.github.bitterorange.livelauncher

import android.net.Uri
import io.github.bitterorange.livelauncher.config.ConfigException
import io.github.bitterorange.livelauncher.config.ConfigParser
import io.github.bitterorange.livelauncher.config.ConfigProblem
import io.github.bitterorange.livelauncher.config.ConfigStore
import io.github.bitterorange.livelauncher.config.ProvisionProvider
import io.github.bitterorange.livelauncher.config.StoredConfig
import java.io.File
import java.io.FileNotFoundException
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertSame
import org.junit.Assert.assertThrows
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.rules.TemporaryFolder
import org.junit.runner.RunWith
import org.robolectric.Robolectric
import org.robolectric.RobolectricTestRunner

@RunWith(RobolectricTestRunner::class)
class ConfigTest {
    @get:Rule val folder = TemporaryFolder()

    private val good = """{"url":"https://tvb.example.com:8443/hls/live.m3u8","username":"viewer","password":"示例密码-pass"}"""

    private fun problem(json: String): ConfigProblem =
        assertThrows(ConfigException::class.java) { ConfigParser.parseJson(json.toByteArray()) }.problem

    @Test
    fun acceptsStrictJsonWithAndWithoutByteOrderMark() {
        for (text in listOf(good, "\uFEFF$good\r\n")) {
            val config = ConfigParser.parseJson(text.toByteArray())
            assertEquals("https://tvb.example.com:8443/hls/live.m3u8", config.url.toString())
            assertEquals("viewer", config.username)
            assertEquals("示例密码-pass", config.password)
        }
    }

    @Test
    fun rejectsEverythingUnexpected() {
        assertEquals(ConfigProblem.UNKNOWN_FIELD, problem(good.replace("{", """{"extra":"x",""")))
        assertEquals(ConfigProblem.DUPLICATE_FIELD, problem(good.replace("{", """{"username":"x",""")))
        assertEquals(ConfigProblem.MISSING_FIELD, problem("""{"username":"a","password":"b"}"""))
        assertEquals(ConfigProblem.NOT_JSON, problem("$good{}"))
        assertEquals(ConfigProblem.NOT_JSON, problem("[]"))
        assertEquals(ConfigProblem.NOT_JSON, problem(""))
        assertEquals(ConfigProblem.NOT_JSON, problem("""{"url":null}"""))
        assertEquals(ConfigProblem.TOO_LARGE, problem(" ".repeat(ConfigParser.MAX_BYTES + 1)))
        assertEquals(ConfigProblem.BAD_USERNAME, problem(good.replace("viewer", "a:b")))
        assertEquals(ConfigProblem.BAD_PASSWORD, problem(good.replace("示例密码-pass", "")))
    }

    @Test
    fun checksTheAddress() {
        fun urlProblem(url: String) =
            assertThrows(ConfigException::class.java) { ConfigParser.parseUrl(url) }.problem
        assertEquals(ConfigProblem.NOT_HTTPS, urlProblem("http://tvb.example.com/hls/live.m3u8"))
        assertEquals(ConfigProblem.URL_HAS_ACCOUNT, urlProblem("https://a:b@tvb.example.com/"))
        assertEquals(ConfigProblem.URL_HAS_QUERY, urlProblem("https://tvb.example.com/?a=b"))
        assertEquals(ConfigProblem.BAD_URL, urlProblem("tvb.example.com"))
        for (short in listOf("https://tvb.example.com:8443", "https://tvb.example.com:8443/live.m3u8")) {
            assertEquals("https://tvb.example.com:8443/hls/live.m3u8", ConfigParser.parseUrl(short).toString())
        }
    }

    @Test
    fun storesThePasswordEncrypted() {
        val store = ConfigStore(folder.root, MemoryCipher())
        assertSame(StoredConfig.Missing, store.load())
        store.save(ConfigParser.parseJson(good.toByteArray()))
        assertEquals("示例密码-pass", (store.load() as StoredConfig.Ready).config.password)
        for (file in folder.root.walk().filter(File::isFile)) assertFalse(file.readText().contains("示例密码"))
    }

    @Test
    fun keepsDataWhenTheKeystoreIsBusyAndTheAddressWhenTheKeyIsLost() {
        val cipher = MemoryCipher()
        val store = ConfigStore(folder.root, cipher)
        store.save(ConfigParser.parseJson(good.toByteArray()))
        cipher.unavailable = true
        assertTrue(store.load() is StoredConfig.Unavailable)
        cipher.unavailable = false
        assertTrue(store.load() is StoredConfig.Ready)
        cipher.key = MemoryCipher.newKey()
        val lost = store.load() as StoredConfig.PasswordLost
        assertEquals("viewer", lost.username)
        assertEquals("https://tvb.example.com:8443/hls/live.m3u8", lost.url)
    }

    @Test
    fun movingThePasswordToAnotherServerMakesItUnreadable() {
        val store = ConfigStore(folder.root, MemoryCipher())
        store.save(ConfigParser.parseJson(good.toByteArray()))
        val file = File(folder.root, "server.json")
        file.writeText(file.readText().replace("tvb.example.com", "evil.example.org"))
        assertTrue(store.load() is StoredConfig.PasswordLost)
    }

    @Test
    fun providerOnlyAcceptsWritesAndReportsStatusWithoutSecrets() {
        val provider = Robolectric.setupContentProvider(ProvisionProvider::class.java)
        val config = Uri.parse("content://any/config")
        assertThrows(FileNotFoundException::class.java) { provider.openFile(config, "r") }
        assertThrows(FileNotFoundException::class.java) { provider.openFile(Uri.parse("content://any/other"), "w") }
        val status = provider.query(Uri.parse("content://any/status"), null, null, null, null)!!
        status.moveToFirst()
        assertEquals("none", status.getString(0))
        assertEquals("missing", status.getString(1))
        assertEquals(ConfigParser.MAX_BYTES + 1024, ProvisionProvider.readLimited(ByteArray(100_000).inputStream()).size)
    }
}
