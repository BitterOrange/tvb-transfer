package io.github.bitterorange.livelauncher

import android.security.KeyStoreException
import android.security.keystore.KeyPermanentlyInvalidatedException
import io.github.bitterorange.livelauncher.device.DeviceAnswerException
import io.github.bitterorange.livelauncher.device.DeviceIdentity
import io.github.bitterorange.livelauncher.device.DeviceKey
import io.github.bitterorange.livelauncher.device.DeviceSession
import io.github.bitterorange.livelauncher.device.KeyUnavailableException
import io.github.bitterorange.livelauncher.device.NotBoundException
import io.github.bitterorange.livelauncher.network.AuthGate
import io.github.bitterorange.livelauncher.network.ForeignOriginException
import io.github.bitterorange.livelauncher.network.GateClosedException
import io.github.bitterorange.livelauncher.network.RelayHttp
import java.io.IOException
import java.security.InvalidKeyException
import java.security.ProviderException
import java.security.UnrecoverableKeyException
import java.util.Base64
import java.util.concurrent.CopyOnWriteArrayList
import java.util.concurrent.CountDownLatch
import java.util.concurrent.TimeUnit
import kotlin.concurrent.thread
import okhttp3.OkHttpClient
import okhttp3.Request
import okhttp3.mockwebserver.Dispatcher
import okhttp3.mockwebserver.MockResponse
import okhttp3.mockwebserver.MockWebServer
import okhttp3.mockwebserver.RecordedRequest
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotEquals
import org.junit.Assert.assertNull
import org.junit.Assert.assertThrows
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.util.ReflectionHelpers

@RunWith(RobolectricTestRunner::class)
class DeviceTest {
    private var time = 1_000L
    private val pairs = MemoryKeyPairs()
    private val key = DeviceKey(pairs) { time }
    private val gate = AuthGate(MemoryGateStore(), { time }) { 0 }
    private val server = MockWebServer()
    private val seen = CopyOnWriteArrayList<RecordedRequest>()
    @Volatile private var override: (RecordedRequest) -> MockResponse? = { null }
    private lateinit var login: FakeDeviceLogin
    private lateinit var session: DeviceSession

    @Before
    fun setUp() {
        server.dispatcher = object : Dispatcher() {
            override fun dispatch(request: RecordedRequest): MockResponse {
                seen += request
                override(request)?.let { return it }
                if (request.path!!.startsWith("/device/")) return login.answer(request)
                return if (login.accepts(request)) MockResponse() else INVALID
            }
        }
        server.start()
        login = FakeDeviceLogin(server.hostName.lowercase())
        session = DeviceSession(server.url("/"), key, gate, OkHttpClient()) { time }
    }

    @After
    fun tearDown() = server.shutdown()

    private fun bind() = key.identity().id.also(login.bound::add)
    private fun client() = RelayHttp.client(server.url("/"), session::authorization, gate, OkHttpClient())
    private fun get(client: OkHttpClient, path: String = "/hls/live.m3u8") =
        client.newCall(Request.Builder().url(server.url(path)).build()).execute().use { it.code }
    private fun paths() = seen.map { it.path }

    /** The values that the server's tests use as well. */
    @Test
    fun matchesTheTestVector() {
        val spki = "MHYwEAYHKoZIzj0CAQYFK4EEACIDYgAEKwBSLMXU8HP6no-Zr7Mcphv5sIAk2s63lFXYUggN7TiVLOSr68NhjVhWyf1hsWH8MoEDP74PbXkh3NTDww50lhy2qxbq9_Q9nr5j8gUyt9RW4IETSzeaT6WOCib7aG5P"
        val identity = DeviceIdentity(Base64.getUrlDecoder().decode(spki))
        assertEquals(spki, identity.key)
        assertEquals("92ZTTRAeVa4aosdV0SfuuQR285Rm9g32fRl8c-5GpY0", identity.id)
        assertEquals("629821", identity.checkCode)
        val nonce = "AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8gISIjJCUmJygpKissLS4vMDEyMzQ1Njc"
        assertEquals(
            "tvb-transfer/device-token/v1\ntvb.example.com\n${identity.id}\n$nonce",
            DeviceSession.message("tvb.example.com", identity.id, nonce),
        )
        val signature = "MGYCMQCKJF4ZmXnLfUkkM6hRSVCIygdlRNiGtbl5fccz6DVAE5PqfDGP6-HMUXyLDEGkNN0CMQD5fHlphA0EPIwg1rY8llQt0J4F5yk8HrfUlW9VGN8pegyKx21TlaP2X1xdu_oZoM0"
        assertTrue(FakeDeviceLogin.verify(spki, "tvb.example.com", identity.id, nonce, signature))
        assertFalse(FakeDeviceLogin.verify(spki, "tvb.example.org", identity.id, nonce, signature))
    }

    @Test
    fun aBusyKeystoreNeverCostsTheKey() {
        val id = key.identity().id
        for (error in listOf(UnrecoverableKeyException("busy"), ProviderException("busy"), InvalidKeyException("busy"))) {
            pairs.error = error
            assertThrows(error.javaClass) { key.sign { "x" } }
            assertThrows(error.javaClass) { DeviceKey(pairs).identity() }
            assertThrows(KeyUnavailableException::class.java) { session.renew(null) }
        }
        pairs.error = null
        assertEquals(id, key.sign { it.id }.identity.id)
        assertEquals(1, pairs.made)
        assertEquals(0, key.busyMs)
    }

    @Test
    fun aLostKeyIsReplaced() {
        val first = key.identity().id
        pairs.pair = null
        val second = key.sign { it.id }.identity.id
        pairs.error = InvalidKeyException(KeyPermanentlyInvalidatedException())
        val third = key.sign { it.id }.identity.id
        assertEquals(3, setOf(first, second, third).size)
        assertEquals("the screen shows the key in use", third, key.identity().id)
        assertEquals(3, pairs.made)
    }

    /** Only codes that say so mean a lost key; all others leave it alone. */
    @Test
    fun knowsALostKeyByItsCode() {
        fun keystoreError(code: Int) = ReflectionHelpers.callConstructor(
            KeyStoreException::class.java,
            ReflectionHelpers.ClassParameter.from(Int::class.javaPrimitiveType, code),
            ReflectionHelpers.ClassParameter.from(String::class.java, "x"),
        )
        // The codes of the keystore service: key not found, value corrupted.
        for ((made, code) in listOf(7, 8).withIndex()) {
            pairs.error = null
            key.sign { it.id }
            assertEquals(made + 1, pairs.made)
            pairs.error = InvalidKeyException(keystoreError(code))
            key.sign { it.id }
        }
        val made = pairs.made
        for (code in listOf(2, 3, 4)) { // Locked, not initialised, system error.
            pairs.error = InvalidKeyException(keystoreError(code))
            assertThrows(InvalidKeyException::class.java) { key.sign { it.id } }
        }
        assertEquals(made, pairs.made)
    }

    @Test
    fun requestsForATokenEndInTime() {
        assertEquals(15_000, RelayHttp.deviceClient(OkHttpClient()).callTimeoutMillis)
    }

    @Test
    fun tradesASignatureForAToken() {
        login.renewAfter = 100
        val id = bind()
        assertTrue(session.isRenewalDue)
        val token = session.renew(null)
        assertEquals(token, session.token)
        assertEquals(listOf("/device/challenge", "/device/token"), paths())
        assertNull(seen[0].getHeader("Authorization"))
        assertEquals(listOf(id), login.seen)
        assertEquals("nobody asked for another one", token, session.renew(null))
        time += 99_999
        assertFalse(session.isRenewalDue)
        time++
        assertTrue(session.isRenewalDue)
        assertNotEquals(token, session.renew(token))
        assertFalse(session.isRenewalDue)
    }

    @Test
    fun parallelRefusalsCauseOneRenewal() {
        bind()
        val client = client()
        assertEquals(200, get(client))
        login.valid.clear()
        val refused = CountDownLatch(6)
        override = {
            // Every request is refused before the first renewal gets its answer.
            if (it.path!!.startsWith("/hls") && !login.accepts(it)) refused.countDown()
            if (it.path == "/device/challenge") refused.await(5, TimeUnit.SECONDS)
            null
        }
        seen.clear()
        val codes = CopyOnWriteArrayList<Int>()
        List(6) { thread { codes += get(client, "/hls/asset?u=$it") } }.forEach(Thread::join)
        assertEquals(List(6) { 200 }, codes)
        assertEquals(1, paths().count { it == "/device/token" })
        assertEquals(12, paths().count { it!!.startsWith("/hls/") })
        assertEquals(0, gate.remainingMs())
    }

    @Test
    fun aFailedRenewalIsSharedToo() {
        bind()
        val client = client()
        get(client)
        login.valid.clear()
        val refused = CountDownLatch(4)
        override = {
            if (it.path!!.startsWith("/hls")) refused.countDown()
            if (it.path == "/device/challenge") {
                refused.await(5, TimeUnit.SECONDS)
                Thread.sleep(100)
                FakeDeviceLogin.UNKNOWN
            } else null
        }
        seen.clear()
        val errors = CopyOnWriteArrayList<Throwable>()
        List(4) { thread { runCatching { get(client) }.onFailure(errors::add) } }.forEach(Thread::join)
        assertEquals(4, errors.count { it is NotBoundException })
        assertEquals(1, paths().count { it == "/device/challenge" })
        assertNull(session.token)
        assertEquals("an unknown device is no failed login", 0, gate.remainingMs())
    }

    @Test
    fun aFreshTokenThatIsRefusedClosesTheGate() {
        bind()
        override = { if (it.path!!.startsWith("/hls")) INVALID else null }
        val client = client()
        assertEquals(401, get(client))
        assertEquals(2, paths().count { it == "/hls/live.m3u8" })
        assertEquals(AuthGate.Reason.UNAUTHORIZED, gate.closedReason())
        seen.clear()
        assertThrows(GateClosedException::class.java) { get(client) }
        assertTrue(seen.isEmpty())
    }

    @Test
    fun knowsAServerThatDoesNotKnowThisDevice() {
        val answers = listOf(FakeDeviceLogin.UNKNOWN, FakeDeviceLogin.BASIC, MockResponse().setResponseCode(404))
        for (path in listOf("/device/challenge", "/device/token")) {
            for (answer in answers) {
                override = { if (it.path == path) answer else null }
                assertThrows(NotBoundException::class.java) { session.renew(null) }
            }
        }
        override = { null }
        assertThrows(NotBoundException::class.java) { session.renew(null) }
        assertEquals(0, gate.remainingMs())
    }

    @Test
    fun otherAnswersAreTroubleOfTheServer() {
        bind()
        val answers = listOf(400, 500, 503).map { MockResponse().setResponseCode(it) } +
            listOf("", "[]", "{}", """{"nonce":null}""", """{"nonce":"a\nb"}""", "x".repeat(100_000)).map { MockResponse().setBody(it) } +
            MockResponse().setResponseCode(302).setHeader("Location", server.url("/elsewhere")) +
            MockResponse().setResponseCode(401).setHeader("WWW-Authenticate", "TVB-Device error=\"invalid_token\"")
        for (answer in answers) {
            override = { if (it.path == "/device/challenge") answer else null }
            assertThrows(DeviceAnswerException::class.java) { session.renew(null) }
        }
        assertTrue("redirects are not followed", paths().all { it == "/device/challenge" })
        assertEquals(0, gate.remainingMs())
    }

    @Test
    fun aRateLimitStopsEverybody() {
        bind()
        val client = client()
        get(client)
        override = { if (it.path == "/device/token") MockResponse().setResponseCode(429).setHeader("Retry-After", "20") else null }
        assertThrows(GateClosedException::class.java) { session.renew(session.token) }
        assertEquals(20_000, gate.remainingMs())
        seen.clear()
        assertThrows(GateClosedException::class.java) { session.renew(session.token) }
        assertThrows(GateClosedException::class.java) { get(client) }
        assertTrue(seen.isEmpty())
        time += 20_000
        override = { null }
        assertEquals(200, get(client))
    }

    /** The old password may be refused while the owner binds this television. */
    @Test
    fun aRefusedPasswordDoesNotStopTheQuestion() {
        bind()
        gate.onUnauthorized()
        session.renew(null)
        assertEquals(60_000, gate.remainingMs())
    }

    @Test
    fun sendsTheTokenToItsServerOnly() {
        bind()
        val other = Request.Builder().url("https://tvb.example.org/hls/live.m3u8").build()
        assertThrows(ForeignOriginException::class.java) { client().newCall(other).execute() }
        assertTrue(seen.isEmpty())
    }

    @Test
    fun anAbandonedRequestDoesNotDelayTheNextOne() {
        bind()
        val release = CountDownLatch(1)
        val first = CountDownLatch(1)
        override = {
            if (it.path == "/device/challenge" && first.count == 1L) {
                first.countDown()
                release.await(10, TimeUnit.SECONDS)
            }
            null
        }
        val old = CopyOnWriteArrayList<String>()
        val worker = thread { old += session.renew(null) }
        first.await()
        session.abandon()
        val token = session.renew(null)
        release.countDown()
        worker.join()
        assertNotEquals(old.single(), token)
        assertEquals("a late answer is dropped", token, session.token)
    }

    @Test
    fun throwsOnlyWhatOkHttpCanHandle() {
        pairs.before = { throw IllegalStateException() }
        assertThrows(IOException::class.java) { get(client()) }
    }

    private companion object {
        val INVALID: MockResponse
            get() = MockResponse().setResponseCode(401).setHeader("WWW-Authenticate", "TVB-Device error=\"invalid_token\"")
    }
}
