package io.github.bitterorange.livelauncher

import android.net.Uri
import io.github.bitterorange.livelauncher.config.AesGcmCipher
import io.github.bitterorange.livelauncher.config.ConfigException
import io.github.bitterorange.livelauncher.config.ConfigParser
import io.github.bitterorange.livelauncher.config.ConfigProblem
import io.github.bitterorange.livelauncher.config.ConfigStore
import io.github.bitterorange.livelauncher.config.ProvisionProvider
import io.github.bitterorange.livelauncher.config.StoredConfig
import java.io.File
import java.io.FileNotFoundException
import java.security.UnrecoverableKeyException
import org.junit.Assert.assertEquals
import org.junit.Assert.assertSame
import org.junit.Assert.assertThrows
import org.junit.Assert.assertTrue
import org.junit.Rule
import org.junit.Test
import org.junit.rules.TemporaryFolder
import org.junit.runner.RunWith
import org.robolectric.Robolectric
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment

@RunWith(RobolectricTestRunner::class)
class ConfigTest {
    @get:Rule val folder = TemporaryFolder()

    private val keys = MemoryKeys()
    private val store by lazy { ConfigStore(folder.root, AesGcmCipher(keys)) }
    private fun write(password: String = "示例密码-pass") =
        keys.storeConfig(folder.root, "https://tvb.example.com:8443/hls/live.m3u8", "viewer", password)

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
    fun readsWhatVersion13Stored() {
        assertSame(StoredConfig.Missing, store.load())
        write()
        val config = (store.load() as StoredConfig.Ready).config
        assertEquals("https://tvb.example.com:8443/hls/live.m3u8", config.url.toString())
        assertEquals("viewer", config.username)
        assertEquals("示例密码-pass", config.password)
        assertEquals("ServerConfig(redacted)", config.toString())
        write("")
        assertSame(StoredConfig.Missing, store.load())
    }

    @Test
    fun tellsABusyKeystoreFromALostKey() {
        write()
        keys.loadError = UnrecoverableKeyException("keystore busy")
        assertTrue(store.load() is StoredConfig.Unavailable)
        keys.loadError = null
        assertTrue(store.load() is StoredConfig.Ready)
        keys.key = null
        assertSame(StoredConfig.Missing, store.load())
    }

    @Test
    fun movingThePasswordToAnotherServerMakesItUnreadable() {
        write()
        val file = File(folder.root, "server.json")
        file.writeText(file.readText().replace("tvb.example.com", "evil.example.org"))
        assertSame(StoredConfig.Missing, store.load())
    }

    @Test
    fun providerReportsTheBindingAndMakesTheKey() {
        val app = RuntimeEnvironment.getApplication() as TestApp
        val provider = Robolectric.setupContentProvider(ProvisionProvider::class.java)
        fun status() = provider.query(Uri.parse("content://any/status"), null, null, null, null)!!.run {
            moveToFirst()
            assertEquals(listOf("state", "device", "check_code"), columnNames.toList())
            List(3, ::getString)
        }
        app.pairs.error = UnrecoverableKeyException("keystore busy")
        assertEquals(listOf("unbound", "", ""), status())
        assertEquals(0, app.pairs.made)
        app.pairs.error = null
        val identity = app.deviceKey.identity()
        assertEquals(listOf("unbound", identity.id, identity.checkCode), status())
        app.keys.storeConfig(app.noBackupFilesDir, "https://tvb.example.com:8443/hls/live.m3u8", "viewer", "x")
        assertEquals("password", status().first())
        app.state.bound = true
        assertEquals("bound", status().first())
        assertEquals(1, app.pairs.made)
        for (mode in listOf("r", "w")) {
            assertThrows(FileNotFoundException::class.java) { provider.openFile(Uri.parse("content://any/config"), mode) }
        }
    }
}
