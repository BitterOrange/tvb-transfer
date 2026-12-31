package io.github.bitterorange.livelauncher

import android.content.Context
import android.os.Looper
import androidx.annotation.OptIn
import androidx.media3.common.C
import androidx.media3.common.util.UnstableApi
import androidx.media3.exoplayer.ExoPlayer
import androidx.media3.exoplayer.RenderersFactory
import androidx.media3.test.utils.FakeRenderer
import io.github.bitterorange.livelauncher.config.ServerConfig
import io.github.bitterorange.livelauncher.config.StoredConfig
import io.github.bitterorange.livelauncher.network.AuthGate
import io.github.bitterorange.livelauncher.player.Failure
import io.github.bitterorange.livelauncher.player.PlaybackController
import io.github.bitterorange.livelauncher.player.PlaybackStatus
import java.util.concurrent.CopyOnWriteArrayList
import java.util.concurrent.Executor
import javax.crypto.Cipher
import javax.crypto.spec.IvParameterSpec
import javax.crypto.spec.SecretKeySpec
import okhttp3.Credentials
import okhttp3.OkHttpClient
import okhttp3.mockwebserver.Dispatcher
import okhttp3.mockwebserver.MockResponse
import okhttp3.mockwebserver.MockWebServer
import okhttp3.mockwebserver.RecordedRequest
import okhttp3.tls.HandshakeCertificates
import okhttp3.tls.HeldCertificate
import okio.Buffer
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.Shadows.shadowOf
import java.time.Duration

/** Real ExoPlayer and OkHttp against an HTTPS server that behaves like the relay. */
@OptIn(UnstableApi::class)
@RunWith(RobolectricTestRunner::class)
class PlaybackTest {
    private val password = "示例-密码-not-latin1"
    private val expected = Credentials.basic("viewer", password, Charsets.UTF_8)
    private val key = ByteArray(16) { it.toByte() }
    private val seen = CopyOnWriteArrayList<RecordedRequest>()

    /** Changes with a relay restart, which invalidates every signed address. */
    @Volatile private var signature = "a"
    @Volatile private var override: (RecordedRequest) -> MockResponse? = { null }

    private val server = MockWebServer()
    private val foreign = MockWebServer()
    private lateinit var baseClient: OkHttpClient
    private lateinit var controller: PlaybackController
    private val gate = AuthGate(MemoryGateStore(), android.os.SystemClock::elapsedRealtime) { 0 }
    private val owner = Any()

    @Before
    fun setUp() {
        val certificate = HeldCertificate.Builder().addSubjectAlternativeName("localhost").build()
        val tls = HandshakeCertificates.Builder()
            .heldCertificate(certificate).addTrustedCertificate(certificate.certificate).build()
        for (each in listOf(server, foreign)) each.useHttps(tls.sslSocketFactory(), false)
        baseClient = OkHttpClient.Builder().sslSocketFactory(tls.sslSocketFactory(), tls.trustManager).build()
        server.dispatcher = object : Dispatcher() {
            override fun dispatch(request: RecordedRequest): MockResponse {
                seen += request
                return override(request) ?: relay(request)
            }
        }
        server.start()
        foreign.start()
        controller = controller(password)
    }

    @After
    fun tearDown() {
        controller.stop(owner)
        server.shutdown()
        foreign.shutdown()
    }

    private fun controller(password: String) = PlaybackController(
        context = RuntimeEnvironment.getApplication(),
        gate = gate,
        loadConfig = { StoredConfig.Ready(ServerConfig(server.url("/hls/live.m3u8"), "viewer", password)) },
        background = Executor(Runnable::run),
        audioPreference = { null },
        baseClient = baseClient,
        buildPlayer = ::fakePlayer,
    )

    @Test
    fun aStillPictureIsNotProgress() {
        controller.start(owner)
        waitUntil("playback") { controller.status == PlaybackStatus.Playing }
        // Another app takes the sound for good while the live window moves on.
        val manager = RuntimeEnvironment.getApplication().getSystemService(android.media.AudioManager::class.java)
        val request = shadowOf(manager).lastAudioFocusRequest
        shadowOf(manager).setNextFocusRequestResponse(android.media.AudioManager.AUDIOFOCUS_REQUEST_FAILED)
        val listener = request.listener
        listener.onAudioFocusChange(android.media.AudioManager.AUDIOFOCUS_LOSS_TRANSIENT)
        val interruptedAt = android.os.SystemClock.elapsedRealtime()
        waitUntil("twenty seconds", stepMs = 200) { android.os.SystemClock.elapsedRealtime() - interruptedAt > 20_000 }
        assertEquals("a short interruption is tolerated", PlaybackStatus.Playing, controller.status)
        shadowOf(manager).setNextFocusRequestResponse(android.media.AudioManager.AUDIOFOCUS_REQUEST_GRANTED)
        waitUntil("focus to be taken back", stepMs = 500) {
            controller.player?.let { it.isPlaying } == true && controller.status == PlaybackStatus.Playing
        }
    }

    @Test
    fun aHungKeystoreIsReportedAndEndsTheProcess() {
        var hung = 0
        val waiting = PlaybackController(
            context = RuntimeEnvironment.getApplication(), gate = gate, loadConfig = { StoredConfig.Missing },
            background = Executor { }, audioPreference = { null }, onHung = { hung++ },
        )
        waiting.start(owner)
        assertEquals(PlaybackStatus.Starting, waiting.status)
        shadowOf(Looper.getMainLooper()).idleFor(Duration.ofSeconds(29))
        assertEquals(0, hung)
        shadowOf(Looper.getMainLooper()).idleFor(Duration.ofSeconds(2))
        assertTrue(hung > 0)
        waiting.stop(owner)
    }

    private fun fakePlayer(context: Context): ExoPlayer = ExoPlayer.Builder(
        context,
        RenderersFactory { _, _, _, _, _ -> arrayOf(FakeRenderer(C.TRACK_TYPE_VIDEO), FakeRenderer(C.TRACK_TYPE_AUDIO)) },
    ).build()

    private fun relay(request: RecordedRequest): MockResponse {
        if (request.getHeader("Authorization") != expected) return MockResponse().setResponseCode(401)
        val url = request.requestUrl!!
        if (url.encodedPath == "/hls/asset") {
            if (url.queryParameter("sig") != signature) return MockResponse().setResponseCode(403)
            val body = if (url.queryParameter("u") == "key") key else segment()
            return MockResponse().setBody(Buffer().write(body))
        }
        val body = when (url.encodedPath) {
            "/hls/live.m3u8" -> """
                #EXTM3U
                #EXT-X-STREAM-INF:BANDWIDTH=128000
                /hls/playlist/0.m3u8?start=1700000000000
            """
            "/hls/playlist/0.m3u8" -> buildString {
                appendLine("#EXTM3U\n#EXT-X-VERSION:3\n#EXT-X-TARGETDURATION:8\n#EXT-X-MEDIA-SEQUENCE:100")
                appendLine("#EXT-X-START:TIME-OFFSET=2.000000,PRECISE=YES")
                appendLine("#EXT-X-KEY:METHOD=AES-128,URI=\"/hls/asset?u=key&sig=$signature\",IV=0x${"0".repeat(32)}")
                for (i in 100..105) appendLine("#EXTINF:8.0,\n/hls/asset?u=$i&sig=$signature")
            }
            else -> return MockResponse().setResponseCode(404)
        }
        return MockResponse().setBody(body.trimIndent())
    }

    /** Eight seconds of ADTS AAC frames, encrypted like the live stream. */
    private fun segment(): ByteArray {
        val payload = ByteArray(16)
        val size = payload.size + 7
        // AAC-LC, 44.1 kHz, stereo.
        val header = byteArrayOf(
            0xFF.toByte(), 0xF1.toByte(), 0x50, (0x80 or (size shr 11)).toByte(),
            (size shr 3).toByte(), ((size and 7 shl 5) or 0x1F).toByte(), 0xFC.toByte(),
        )
        val frame = header + payload
        val plain = Buffer().apply { repeat(8 * 44_100 / 1024) { write(frame) } }.readByteArray()
        return Cipher.getInstance("AES/CBC/PKCS5Padding").run {
            init(Cipher.ENCRYPT_MODE, SecretKeySpec(key, "AES"), IvParameterSpec(ByteArray(16)))
            doFinal(plain)
        }
    }

    /** Lets network threads work while the fake clock advances. */
    private fun waitUntil(what: String, stepMs: Long = 20, condition: () -> Boolean) {
        val deadline = System.nanoTime() + 15_000_000_000
        while (!condition()) {
            check(System.nanoTime() < deadline) { "timed out waiting for $what; ${controller.status} ${controller.lastErrorSummary}" }
            Thread.sleep(5)
            shadowOf(Looper.getMainLooper()).idleFor(Duration.ofMillis(stepMs))
        }
    }

    private fun masterRequests() = seen.count { it.path == "/hls/live.m3u8" }
    private fun kind() = (controller.status as? PlaybackStatus.Waiting)?.failure

    @Test
    fun sendsTheAccountWithMasterChildKeyAndSegment() {
        controller.start(owner)
        waitUntil("playback") { controller.status == PlaybackStatus.Playing }
        val paths = seen.map { it.path!! }
        assertTrue(paths.any { it == "/hls/live.m3u8" })
        assertTrue(paths.any { it.startsWith("/hls/playlist/0.m3u8?start=") })
        assertTrue(paths.any { it.startsWith("/hls/asset?u=key") })
        assertTrue(paths.any { it.startsWith("/hls/asset?u=100") })
        assertTrue(seen.all { it.getHeader("Authorization") == expected })
        assertTrue("the relay's start point is honoured", controller.player!!.currentPosition in 2_000..12_000)
    }

    @Test
    fun wrongPasswordAsksTheServerOnceHoweverOftenHomeIsPressed() {
        controller = controller("wrong")
        controller.start(owner)
        waitUntil("401") { kind() == Failure.UNAUTHORIZED }
        repeat(10) {
            controller.ensurePlaying() // HOME
            controller.stop(owner) // Sleep and wake.
            controller.start(owner)
            shadowOf(Looper.getMainLooper()).idleFor(Duration.ofSeconds(4))
        }
        assertEquals(1, seen.size)
        waitUntil("the second try", stepMs = 500) { seen.size == 2 }
        assertTrue(android.os.SystemClock.elapsedRealtime() >= 60_000)
    }

    @Test
    fun savingTheRightPasswordEndsTheWait() {
        controller = controller("wrong")
        controller.start(owner)
        waitUntil("401") { kind() == Failure.UNAUTHORIZED }
        controller.stop(owner)
        controller = controller(password)
        gate.onCredentialsChanged()
        controller.start(owner)
        controller.onConfigSaved()
        waitUntil("playback") { controller.status == PlaybackStatus.Playing }
    }

    @Test
    fun honoursRetryAfter() {
        override = { MockResponse().setResponseCode(429).setHeader("Retry-After", "30") }
        controller.start(owner)
        waitUntil("429") { kind() == Failure.RATE_LIMITED }
        assertEquals(1, seen.size)
        assertTrue((controller.status as PlaybackStatus.Waiting).seconds in 25..30)
        override = { null }
        waitUntil("recovery", stepMs = 200) { controller.status == PlaybackStatus.Playing }
        assertEquals(2, masterRequests())
    }

    @Test
    fun recoversFromARelayRestart() {
        controller.start(owner)
        waitUntil("playback") { controller.status == PlaybackStatus.Playing }
        // Reject every address signed before the next master, as a new process
        // would. A late request of the stopped player may be among them.
        controller.stop(owner)
        override = {
            if (it.path!!.startsWith("/hls/asset") && masterRequests() == 2) MockResponse().setResponseCode(403) else null
        }
        controller.start(owner)
        waitUntil("recovery") { controller.status == PlaybackStatus.Playing }
        assertEquals("a fresh master after the 403", 3, masterRequests())
    }

    @Test
    fun retriesServerErrorsAndExplainsThem() {
        override = { MockResponse().setResponseCode(502) }
        controller.start(owner)
        waitUntil("502", stepMs = 200) { kind() == Failure.SERVER }
        override = { null }
        waitUntil("recovery", stepMs = 200) { controller.status == PlaybackStatus.Playing }
    }

    @Test
    fun neverContactsAnotherServer() {
        val address = foreign.url("/stolen.m3u8").toString()
        override = {
            if (it.path != "/hls/live.m3u8") null
            else MockResponse().setBody("#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=1\n$address\n")
        }
        controller.start(owner)
        waitUntil("the refusal", stepMs = 200) { controller.status is PlaybackStatus.Waiting }
        assertEquals(0, foreign.requestCount)
    }

    @Test
    fun doesNotFollowRedirects() {
        override = { MockResponse().setResponseCode(302).setHeader("Location", foreign.url("/")) }
        controller.start(owner)
        waitUntil("the refusal", stepMs = 200) { controller.status is PlaybackStatus.Waiting }
        assertEquals(0, foreign.requestCount)
    }

    @Test
    fun anOldActivityStoppingLateDoesNotStopTheNewOne() {
        val newer = Any()
        controller.start(owner)
        controller.start(newer)
        controller.stop(owner)
        waitUntil("playback") { controller.status == PlaybackStatus.Playing }
        assertNotNull(controller.player)
        controller.stop(newer)
        assertEquals(PlaybackStatus.Idle, controller.status)
        assertEquals(null, controller.player)
    }

    @Test
    fun rebuildsAfterFortyFiveSecondsWithoutProgress() {
        override = { if (it.path!!.startsWith("/hls/asset?u=1")) MockResponse().setSocketPolicy(okhttp3.mockwebserver.SocketPolicy.NO_RESPONSE) else null }
        controller.start(owner)
        waitUntil("the segment request") { seen.any { it.path!!.startsWith("/hls/asset?u=1") } }
        waitUntil("the watchdog", stepMs = 500) { kind() == Failure.STUCK }
        override = { null }
        waitUntil("recovery", stepMs = 200) { controller.status == PlaybackStatus.Playing }
    }
}
