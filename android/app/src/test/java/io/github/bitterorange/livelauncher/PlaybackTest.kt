package io.github.bitterorange.livelauncher

import android.content.Context
import android.os.Looper
import android.os.SystemClock
import androidx.annotation.OptIn
import androidx.media3.common.C
import androidx.media3.common.Player
import androidx.media3.common.util.UnstableApi
import androidx.media3.exoplayer.ExoPlayer
import androidx.media3.exoplayer.RenderersFactory
import androidx.media3.test.utils.FakeRenderer
import io.github.bitterorange.livelauncher.config.ServerConfig
import io.github.bitterorange.livelauncher.config.StoredConfig
import io.github.bitterorange.livelauncher.device.DeviceKey
import io.github.bitterorange.livelauncher.device.DeviceSession
import io.github.bitterorange.livelauncher.network.AuthGate
import io.github.bitterorange.livelauncher.player.Failure
import io.github.bitterorange.livelauncher.player.PlaybackController
import io.github.bitterorange.livelauncher.player.PlaybackStatus
import java.util.concurrent.CopyOnWriteArrayList
import java.util.concurrent.CountDownLatch
import java.util.concurrent.Executor
import java.util.concurrent.TimeUnit
import javax.crypto.Cipher
import javax.crypto.spec.IvParameterSpec
import javax.crypto.spec.SecretKeySpec
import okhttp3.Credentials
import okhttp3.OkHttpClient
import okhttp3.mockwebserver.Dispatcher
import okhttp3.mockwebserver.MockResponse
import okhttp3.mockwebserver.MockWebServer
import okhttp3.mockwebserver.RecordedRequest
import okhttp3.mockwebserver.SocketPolicy
import okhttp3.tls.HandshakeCertificates
import okhttp3.tls.HeldCertificate
import okio.Buffer
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.Shadows.shadowOf
import java.time.Duration
import java.security.UnrecoverableKeyException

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

    /** Null for a relay from before the device login. */
    @Volatile private var login: FakeDeviceLogin? = null

    /** The playlist moves on with the clock, for tests that play for minutes. */
    @Volatile private var moving = false
    private var bound = false
    private var passwordFails = false
    private var hung = 0
    private val pairs = MemoryKeyPairs()
    private lateinit var session: DeviceSession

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

    private fun controller(password: String) =
        controller { StoredConfig.Ready(ServerConfig(server.url("/hls/live.m3u8"), "viewer", password)) }

    private fun controller(background: Executor = Executor(Runnable::run), loadConfig: () -> StoredConfig): PlaybackController {
        session = DeviceSession(server.url("/"), DeviceKey(pairs), gate, baseClient, SystemClock::elapsedRealtime)
        return PlaybackController(
            context = RuntimeEnvironment.getApplication(),
            gate = gate,
            session = session,
            bound = ::bound,
            passwordFails = ::passwordFails,
            loadConfig = loadConfig,
            background = background,
            audioPreference = { null },
            baseClient = baseClient,
            buildPlayer = ::fakePlayer,
            onHung = { hung++ },
        )
    }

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
        var loading = false
        controller = controller(Executor { loading = true }) { StoredConfig.Missing }
        controller.start(owner)
        assertEquals(PlaybackStatus.Starting, controller.status)
        waitUntil("the old configuration", stepMs = 1) { loading }
        pass(29)
        assertEquals(0, hung)
        pass(2)
        assertTrue(hung > 0)
    }

    @Test
    fun aHungSignatureEndsTheProcessButASlowServerDoesNot() {
        login = FakeDeviceLogin(server.hostName)
        val release = CountDownLatch(1)
        override = {
            if (it.path == "/device/challenge") release.await(20, TimeUnit.SECONDS)
            null
        }
        val signing = CountDownLatch(1)
        val answer = CountDownLatch(1)
        pairs.before = {
            signing.countDown()
            answer.await(20, TimeUnit.SECONDS)
        }
        controller = controller { StoredConfig.Missing }
        controller.start(owner)
        waitUntil("the question", stepMs = 1) { seen.isNotEmpty() }
        pass(60)
        assertEquals("waiting for the network is no reason to restart", 0, hung)
        release.countDown()
        assertTrue(signing.await(10, TimeUnit.SECONDS))
        pass(28)
        assertEquals(0, hung)
        pass(4)
        assertTrue(hung > 0)
        answer.countDown()
        waitUntil("the binding screen") { controller.status == PlaybackStatus.NeedsSetup }
    }

    private fun fakePlayer(context: Context): ExoPlayer = ExoPlayer.Builder(
        context,
        RenderersFactory { _, _, _, _, _ -> arrayOf(FakeRenderer(C.TRACK_TYPE_VIDEO), FakeRenderer(C.TRACK_TYPE_AUDIO)) },
    ).build()

    private fun relay(request: RecordedRequest): MockResponse {
        val url = request.requestUrl!!
        login?.let { if (url.encodedPath.startsWith("/device/")) return it.answer(request) }
        val accepted = request.getHeader("Authorization") == expected || login?.accepts(request) == true
        if (!accepted) return FakeDeviceLogin.BASIC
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
                val first = 100 + if (moving) SystemClock.elapsedRealtime() / 8_000 else 0
                appendLine("#EXTM3U\n#EXT-X-VERSION:3\n#EXT-X-TARGETDURATION:8\n#EXT-X-MEDIA-SEQUENCE:$first")
                appendLine("#EXT-X-START:TIME-OFFSET=2.000000,PRECISE=YES")
                appendLine("#EXT-X-KEY:METHOD=AES-128,URI=\"/hls/asset?u=key&sig=$signature\",IV=0x${"0".repeat(32)}")
                for (i in first..first + 5) appendLine("#EXTINF:8.0,\n/hls/asset?u=$i&sig=$signature")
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

    private fun pass(seconds: Long) = shadowOf(Looper.getMainLooper()).idleFor(Duration.ofSeconds(seconds))
    private fun played() = seen.filter { it.path!!.startsWith("/hls/") }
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
        assertTrue(played().all { it.getHeader("Authorization") == expected })
        assertTrue("the relay's start point is honoured", controller.player!!.currentPosition in 2_000..12_000)
    }

    @Test
    fun wrongPasswordAsksTheServerOnceHoweverOftenHomeIsPressed() {
        controller = controller("wrong")
        controller.start(owner)
        waitUntil("401") { controller.status == PlaybackStatus.NeedsSetup }
        repeat(10) {
            controller.ensurePlaying() // HOME
            controller.stop(owner) // Sleep and wake.
            controller.start(owner)
            shadowOf(Looper.getMainLooper()).idleFor(Duration.ofSeconds(4))
        }
        assertEquals(1, played().size)
        waitUntil("the second try", stepMs = 500) { played().size == 2 }
        assertTrue(android.os.SystemClock.elapsedRealtime() >= 60_000)
    }

    @Test
    fun honoursRetryAfter() {
        override = {
            if (it.path == "/hls/live.m3u8") MockResponse().setResponseCode(429).setHeader("Retry-After", "30") else null
        }
        controller.start(owner)
        waitUntil("429") { kind() == Failure.RATE_LIMITED }
        assertEquals(1, played().size)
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

    @Test
    fun aStallIsReportedBeforeTheStatusChanges() {
        moving = true
        controller.start(owner)
        waitUntil("playback") { controller.status == PlaybackStatus.Playing }
        assertEquals(C.TIME_UNSET, controller.stalledSince)
        val shown = ArrayList<Pair<PlaybackStatus, Boolean>>()
        controller.addListener { shown += controller.status to (controller.stalledSince != C.TIME_UNSET) }
        override = {
            if (it.path!!.startsWith("/hls/asset")) MockResponse().setSocketPolicy(SocketPolicy.NO_RESPONSE) else null
        }
        waitUntil("the stall", stepMs = 200) { controller.stalledSince != C.TIME_UNSET }
        assertEquals(PlaybackStatus.Playing to true, shown.last())
        val since = controller.stalledSince
        assertTrue(SystemClock.elapsedRealtime() - since <= 200)
        waitUntil("the status", stepMs = 200) { controller.status != PlaybackStatus.Playing }
        assertEquals(PlaybackStatus.Buffering, controller.status)
        assertTrue(SystemClock.elapsedRealtime() - since in 2_000..6_000)
        assertEquals("only while the status says that it plays", C.TIME_UNSET, controller.stalledSince)
        waitUntil("the failure", stepMs = 500) { controller.status is PlaybackStatus.Waiting }
        assertEquals(C.TIME_UNSET, controller.stalledSince)
        override = { null }
        waitUntil("recovery", stepMs = 200) { controller.status == PlaybackStatus.Playing }
        assertEquals(C.TIME_UNSET, controller.stalledSince)
        assertTrue(shown.none { (status, stalled) -> stalled && status != PlaybackStatus.Playing })
    }

    /** Otherwise the prompt would hide a picture whose sound is already there. */
    @Test
    fun aSlowStartPlaysAsSoonAsThereIsAPicture() {
        val release = CountDownLatch(1)
        override = {
            if (it.path == "/hls/live.m3u8") release.await(10, TimeUnit.SECONDS)
            null
        }
        controller.start(owner)
        waitUntil("more than four seconds", stepMs = 100) { SystemClock.elapsedRealtime() > 8_000 }
        assertEquals(PlaybackStatus.Buffering, controller.status)
        var atFirstPicture: PlaybackStatus? = null
        controller.player!!.addListener(object : Player.Listener {
            override fun onPlaybackStateChanged(playbackState: Int) {
                if (playbackState == Player.STATE_READY && atFirstPicture == null) atFirstPicture = controller.status
            }
        })
        release.countDown()
        waitUntil("a picture") { atFirstPicture != null }
        assertEquals(PlaybackStatus.Playing, atFirstPicture)
    }

    @Test
    fun aStallEndsWithThePictureOrWithStandby() {
        moving = true
        controller.start(owner)
        waitUntil("playback") { controller.status == PlaybackStatus.Playing }
        fun stall() {
            controller.player!!.seekTo(0) // What has been played is no longer loaded.
            waitUntil("the stall", stepMs = 1) { controller.stalledSince != C.TIME_UNSET }
            assertEquals(PlaybackStatus.Playing, controller.status)
        }
        stall()
        waitUntil("the picture", stepMs = 1) { controller.stalledSince == C.TIME_UNSET }
        assertEquals(PlaybackStatus.Playing, controller.status)
        stall()
        controller.stop(owner)
        assertEquals(C.TIME_UNSET, controller.stalledSince)
    }

    /** Otherwise the loader would vanish and come back. */
    @Test
    fun aStallGoesOnThroughAnImmediateRestartOfTheStream() {
        moving = true
        controller.start(owner)
        waitUntil("playback") { controller.status == PlaybackStatus.Playing }
        override = {
            if (it.path!!.startsWith("/hls/asset") && masterRequests() == 1) MockResponse().setResponseCode(403) else null
        }
        controller.player!!.seekTo(0) // What has been played is no longer loaded.
        waitUntil("the stall", stepMs = 1) { controller.stalledSince != C.TIME_UNSET }
        val since = controller.stalledSince
        var ended = false
        controller.addListener { ended = ended || controller.stalledSince != since }
        waitUntil("the fresh master", stepMs = 1) { masterRequests() == 2 }
        assertFalse(ended)
        assertEquals(PlaybackStatus.Playing, controller.status)
        waitUntil("the picture", stepMs = 1) { controller.stalledSince == C.TIME_UNSET }
    }

    /** The screen says "bound" when the stream is opened after the binding screen. */
    private fun watchTheEndOfBinding() {
        var last = controller.status
        controller.addListener {
            val status = controller.status
            if (last == PlaybackStatus.NeedsSetup && status != last && status != PlaybackStatus.Playing) {
                assertTrue("$status", status == PlaybackStatus.Connecting || status == PlaybackStatus.Buffering)
                assertTrue("only a binding leads from the binding screen to $status", bound)
                openedAfterBinding++
            }
            last = status
        }
    }
    private var openedAfterBinding = 0

    @Test
    fun onlyABindingOpensTheStreamFromTheBindingScreen() {
        val login = revokedWithARefusedPassword()
        watchTheEndOfBinding()
        val until = SystemClock.elapsedRealtime() + 200_000
        waitUntil("some tries of the old password", stepMs = 500) { SystemClock.elapsedRealtime() >= until }
        assertEquals(0, openedAfterBinding)
        login.bound += id
        waitUntil("playback", stepMs = 200) { controller.status == PlaybackStatus.Playing }
        assertEquals(1, openedAfterBinding)
    }

    // The device login. [id] is bound where a test says so.

    private val id by lazy { DeviceKey(pairs).identity().id }
    private fun withLogin(vararg ids: String) = FakeDeviceLogin(server.hostName).also {
        it.bound += ids
        login = it
        moving = true
    }

    @Test
    fun aBoundTelevisionNeedsNoPassword() {
        withLogin(id)
        controller = controller { error("the old password is not needed") }
        controller.start(owner)
        waitUntil("playback") { controller.status == PlaybackStatus.Playing }
        assertTrue(bound)
        assertTrue(played().all { it.getHeader("Authorization") == "Bearer ${session.token}" })
        assertTrue(played().any { it.path!!.startsWith("/hls/asset?u=key") })
        controller.stop(owner)
        controller.start(owner)
        waitUntil("playback again") { controller.status == PlaybackStatus.Playing }
        assertEquals("the token is still good", 1, login!!.asked.get())
    }

    @Test
    fun anUnknownTelevisionAsksUntilItIsBound() {
        val login = withLogin()
        controller = controller { StoredConfig.Missing }
        controller.start(owner)
        waitUntil("the binding screen") { controller.status == PlaybackStatus.NeedsSetup }
        fun askedWithin(seconds: Int): Int {
            val before = login.asked.get()
            repeat(seconds) {
                pass(1)
                Thread.sleep(30) // For the network threads.
                assertEquals("the screen never flickers", PlaybackStatus.NeedsSetup, controller.status)
            }
            return login.asked.get() - before
        }
        assertTrue(askedWithin(60) in 4..6)
        pass(15 * 60)
        assertTrue("less often later", askedWithin(180) in 2..3)
        controller.stop(owner)
        val before = login.asked.get()
        pass(600)
        assertEquals("nothing runs in standby", before, login.asked.get())
        controller.start(owner)
        waitUntil("the binding screen again") { controller.status == PlaybackStatus.NeedsSetup }
        assertEquals(0, gate.remainingMs())
        login.bound += id
        waitUntil("playback", stepMs = 200) { controller.status == PlaybackStatus.Playing }
        assertTrue(bound)
        assertEquals(setOf(id), login.seen.toSet())
    }

    @Test
    fun theOldPasswordPlaysUntilTheTokenTakesOver() {
        val login = withLogin()
        controller.start(owner)
        waitUntil("playback") { controller.status == PlaybackStatus.Playing }
        assertFalse(bound)
        assertTrue(played().all { it.getHeader("Authorization") == expected })
        val player = controller.player
        waitUntil("more questions", stepMs = 200) { login.asked.get() == 3 }
        assertTrue(SystemClock.elapsedRealtime() >= 120_000)
        assertEquals("unknown devices never close the gate", 0, gate.remainingMs())
        assertEquals("playback goes on", 1, masterRequests())
        login.bound += id
        waitUntil("the token", stepMs = 200) {
            assertEquals("the picture stays", PlaybackStatus.Playing, controller.status)
            masterRequests() == 2
        }
        assertTrue(bound)
        assertEquals("Bearer ${session.token}", seen.last { it.path == "/hls/live.m3u8" }.getHeader("Authorization"))
        assertEquals(player, controller.player)
        waitUntil("progress with the token") { played().last().getHeader("Authorization") == "Bearer ${session.token}" }
        assertEquals(PlaybackStatus.Playing, controller.status)
    }

    /** A server that does not answer the question must not hold up the picture. */
    @Test
    fun aHangingQuestionDoesNotTouchTheOldPassword() {
        withLogin()
        controller.start(owner)
        waitUntil("playback") { controller.status == PlaybackStatus.Playing }
        val release = CountDownLatch(1)
        val asked = CountDownLatch(1)
        override = {
            if (it.path!!.startsWith("/device/")) {
                asked.countDown()
                release.await(10, TimeUnit.SECONDS)
                MockResponse().setResponseCode(503)
            } else null
        }
        waitUntil("the question", stepMs = 200) { asked.count == 0L }
        val before = played().size
        waitUntil("more playlists", stepMs = 200) { played().size > before + 3 }
        assertEquals(PlaybackStatus.Playing, controller.status)
        assertEquals(1, masterRequests())
        release.countDown()
    }

    @Test
    fun anOpenBindingPageMakesTheOldPasswordAskOften() {
        val login = withLogin()
        controller.start(owner)
        waitUntil("playback with the password") { controller.status == PlaybackStatus.Playing }
        fun askedWithin(seconds: Int): Int {
            val before = login.asked.get()
            repeat(seconds) {
                controller.expectBinding()
                pass(1)
                Thread.sleep(30) // For the network threads.
            }
            return login.asked.get() - before
        }
        assertEquals(C.TIME_UNSET, controller.boundAt)
        assertTrue(askedWithin(60) in 4..6)
        login.bound += id
        askedWithin(12)
        assertTrue(bound)
        val since = controller.boundAt
        assertTrue(since != C.TIME_UNSET)
        val asked = login.asked.get()
        askedWithin(60)
        assertEquals("nothing is left to wait for", asked, login.asked.get())
        assertEquals(since, controller.boundAt)
    }

    @Test
    fun aTokenEndsTheWaitOfARefusedPassword() {
        val login = withLogin()
        controller = controller("wrong")
        controller.start(owner)
        waitUntil("the second refusal", stepMs = 200) { played().size == 2 && gate.remainingMs() > 0 }
        assertTrue("the gate would stay closed for long", gate.remainingMs() > 100_000)
        login.bound += id
        val boundAt = SystemClock.elapsedRealtime()
        waitUntil("playback", stepMs = 200) { controller.status == PlaybackStatus.Playing }
        assertTrue(SystemClock.elapsedRealtime() - boundAt < 60_000)
        assertTrue(bound)
    }

    /** The owner has disabled the old accounts after the change to bound televisions. */
    private fun revokedWithARefusedPassword(): FakeDeviceLogin {
        val login = withLogin(id)
        override = { if (it.getHeader("Authorization") == expected) FakeDeviceLogin.BASIC else null }
        controller.start(owner)
        waitUntil("playback") { controller.status == PlaybackStatus.Playing }
        revoke()
        waitUntil("the binding screen", stepMs = 200) { controller.status == PlaybackStatus.NeedsSetup }
        assertFalse(bound)
        return login
    }

    @Test
    fun aRevokedTelevisionWithARefusedPasswordShowsTheBindingScreen() {
        val login = revokedWithARefusedPassword()
        fun passwords() = played().count { it.getHeader("Authorization") == expected }
        assertEquals(1, passwords())
        assertTrue(passwordFails)
        val shown = CopyOnWriteArrayList<PlaybackStatus>()
        controller.addListener { shown += controller.status }
        fun askedWithin(seconds: Int): Int {
            val before = login.asked.get()
            val until = SystemClock.elapsedRealtime() + seconds * 1000
            waitUntil("$seconds s", stepMs = 500) { SystemClock.elapsedRealtime() >= until }
            return login.asked.get() - before
        }
        val asked = askedWithin(200)
        assertTrue("$asked", asked in 10..21)
        assertTrue("as often as the gate allows, ${passwords()}", passwords() in 2..3)
        assertEquals("one message all the time", setOf<PlaybackStatus>(PlaybackStatus.NeedsSetup), shown.toSet())
        pass(15 * 60) // Too fast for a request that is under way, which may look stuck.
        waitUntil("the binding screen", stepMs = 200) { controller.status == PlaybackStatus.NeedsSetup }
        val later = askedWithin(180)
        assertTrue("less often later, $later", later in 2..5)
        login.bound += id
        waitUntil("playback", stepMs = 200) { controller.status == PlaybackStatus.Playing }
        assertTrue(bound)
    }

    @Test
    fun anAcceptedPasswordEndsTheBindingScreen() {
        revokedWithARefusedPassword()
        override = { null }
        waitUntil("playback", stepMs = 200) { controller.status == PlaybackStatus.Playing }
        assertEquals(expected, played().last().getHeader("Authorization"))
        assertFalse(bound)
        waitUntil("a moving picture") { !passwordFails }
    }

    @Test
    fun aRateLimitCountsAlsoWhileThePasswordIsRefused() {
        withLogin(id)
        gate.onUnauthorized() // For longer than the rate limit.
        override = {
            if (it.path == "/device/token") MockResponse().setResponseCode(429).setHeader("Retry-After", "40") else null
        }
        controller.start(owner)
        waitUntil("429") { kind() == Failure.RATE_LIMITED }
        val before = login!!.asked.get()
        val until = SystemClock.elapsedRealtime() + 35_000
        waitUntil("35 s", stepMs = 500) { SystemClock.elapsedRealtime() >= until }
        assertEquals(before, login!!.asked.get())
        override = { null }
        waitUntil("playback", stepMs = 200) { controller.status == PlaybackStatus.Playing }
    }

    @Test
    fun anUnreadablePasswordDoesNotHideTheBindingScreen() {
        val login = withLogin()
        controller = controller { StoredConfig.Unavailable(UnrecoverableKeyException("damaged")) }
        val shown = CopyOnWriteArrayList<PlaybackStatus>()
        controller.addListener { shown += controller.status }
        controller.start(owner)
        waitUntil("the binding screen", stepMs = 200) { controller.status == PlaybackStatus.NeedsSetup }
        val until = SystemClock.elapsedRealtime() + 120_000
        waitUntil("two minutes", stepMs = 500) { SystemClock.elapsedRealtime() >= until }
        assertEquals(listOf(PlaybackStatus.Starting, PlaybackStatus.NeedsSetup), shown.distinct())
        login.bound += id
        waitUntil("playback", stepMs = 200) { controller.status == PlaybackStatus.Playing }
    }

    /** The address from before the update belongs to another server, which has been switched off. */
    private fun withAnOldAddress(): ServerConfig {
        val config = ServerConfig(foreign.url("/hls/live.m3u8"), "viewer", password)
        controller = controller { StoredConfig.Ready(config) }
        return config
    }

    @Test
    fun anOldAddressThatIsGoneDoesNotHideTheBindingScreen() {
        val login = withLogin()
        withAnOldAddress()
        foreign.shutdown()
        controller.start(owner)
        waitUntil("the message") { kind() == Failure.NETWORK }
        waitUntil("the binding screen", stepMs = 200) { controller.status == PlaybackStatus.NeedsSetup }
        assertTrue("${SystemClock.elapsedRealtime()}", SystemClock.elapsedRealtime() < 150_000)
        assertTrue(passwordFails)
        val shown = CopyOnWriteArrayList<PlaybackStatus>()
        controller.addListener { shown += controller.status }
        val until = SystemClock.elapsedRealtime() + 200_000
        waitUntil("some tries of the old address", stepMs = 500) { SystemClock.elapsedRealtime() >= until }
        assertEquals("one message all the time", setOf<PlaybackStatus>(PlaybackStatus.NeedsSetup), shown.toSet())
        login.bound += id
        val boundAt = SystemClock.elapsedRealtime()
        waitUntil("playback", stepMs = 50) { controller.status == PlaybackStatus.Playing }
        assertTrue(SystemClock.elapsedRealtime() - boundAt < 30_000)
    }

    /** What the old address leads to after five minutes with this answer to everything. */
    private fun withAnOldAddressThatAnswers(code: Int): PlaybackStatus {
        withLogin()
        withAnOldAddress()
        foreign.dispatcher = object : Dispatcher() {
            override fun dispatch(request: RecordedRequest) = MockResponse().setResponseCode(code)
        }
        controller.start(owner)
        waitUntil("five minutes", stepMs = 500) {
            SystemClock.elapsedRealtime() > 300_000 && controller.status != PlaybackStatus.Connecting
        }
        return controller.status
    }

    @Test
    fun anOldAddressWithAnotherOwnerDoesNotHideTheBindingScreen() =
        assertEquals(PlaybackStatus.NeedsSetup, withAnOldAddressThatAnswers(403))

    @Test
    fun anOldAddressWithoutASignalIsNotReportedAsAMissingBinding() =
        assertEquals(Failure.SERVER, (withAnOldAddressThatAnswers(502) as? PlaybackStatus.Waiting)?.failure)

    @Test
    fun aHomeWithoutNetworkIsNotReportedAsAMissingBinding() {
        withLogin()
        withAnOldAddress()
        override = { MockResponse().setSocketPolicy(SocketPolicy.DISCONNECT_AT_START) }
        foreign.shutdown()
        val shown = CopyOnWriteArrayList<PlaybackStatus>()
        controller.addListener { shown += controller.status }
        controller.start(owner)
        waitUntil("the message") { kind() == Failure.NETWORK }
        val until = SystemClock.elapsedRealtime() + 200_000
        waitUntil("some tries", stepMs = 500) { SystemClock.elapsedRealtime() >= until }
        assertFalse(shown.contains(PlaybackStatus.NeedsSetup))
        assertTrue("no storm, ${seen.size}", seen.size < 60)
    }

    @Test
    fun aRestartDuringTheWaitShowsTheBindingScreenAtOnce() {
        withLogin()
        gate.onUnauthorized() // By the old password, before the process ended.
        controller.start(owner)
        waitUntil("the binding screen") { controller.status == PlaybackStatus.NeedsSetup }
        assertTrue(played().isEmpty())
        assertTrue(gate.remainingMs() > 50_000)
    }

    @Test
    fun troubleBeforeTheFirstBindingUsesTheOldPassword() {
        override = { if (it.path!!.startsWith("/device/")) MockResponse().setResponseCode(503) else null }
        controller.start(owner)
        waitUntil("playback") { controller.status == PlaybackStatus.Playing }
        assertFalse(bound)
    }

    @Test
    fun aBoundTelevisionWaitsInsteadOfUsingTheOldPassword() {
        bound = true
        withLogin(id)
        override = { if (it.path!!.startsWith("/device/")) MockResponse().setResponseCode(503) else null }
        controller.start(owner)
        waitUntil("the message") { kind() == Failure.SERVER }
        assertTrue("codes only", controller.lastErrorSummary == "SERVER / DeviceAnswerException / 503")
        assertTrue(played().isEmpty())
        override = { null }
        waitUntil("recovery", stepMs = 200) { controller.status == PlaybackStatus.Playing }
        assertTrue(bound)
    }

    @Test
    fun withoutAnyLoginTroubleIsExplained() {
        withLogin()
        server.shutdown()
        controller = controller { StoredConfig.Missing }
        controller.start(owner)
        waitUntil("the message") { kind() == Failure.NETWORK }
    }

    @Test
    fun aRateLimitOfTheQuestionStopsEverything() {
        withLogin(id)
        override = {
            if (it.path == "/device/token") MockResponse().setResponseCode(429).setHeader("Retry-After", "40") else null
        }
        controller.start(owner)
        waitUntil("429") { kind() == Failure.RATE_LIMITED }
        val before = seen.size
        repeat(30) {
            controller.ensurePlaying() // HOME
            controller.stop(owner) // Sleep and wake.
            controller.start(owner)
            pass(1)
        }
        assertEquals(before, seen.size)
        override = { null }
        waitUntil("playback", stepMs = 200) { controller.status == PlaybackStatus.Playing }
    }

    @Test
    fun renewsInTimeWithoutTouchingPlayback() {
        val login = withLogin(id).apply { renewAfter = 100 }
        controller.start(owner)
        waitUntil("playback") { controller.status == PlaybackStatus.Playing }
        val first = session.token
        waitUntil("the renewal", stepMs = 200) { session.token != first }
        assertTrue(SystemClock.elapsedRealtime() in 100_000..110_000)
        override = { if (it.path!!.startsWith("/device/")) MockResponse().setResponseCode(503) else null }
        val second = session.token
        seen.clear()
        val until = SystemClock.elapsedRealtime() + 200_000
        waitUntil("some failures", stepMs = 200) { SystemClock.elapsedRealtime() > until }
        assertTrue("${seen.count { it.path == "/device/challenge" }}", seen.count { it.path == "/device/challenge" } in 2..4)
        assertEquals(second, session.token)
        assertEquals(PlaybackStatus.Playing, controller.status)
        assertEquals(0, masterRequests())
        login.valid.clear()
        waitUntil("the end of the old token", stepMs = 200) { kind() == Failure.SERVER }
        override = { null }
        waitUntil("recovery", stepMs = 200) { controller.status == PlaybackStatus.Playing }
    }

    @Test
    fun aRestartedServerForgetsTokensUnnoticed() {
        val login = withLogin(id)
        controller.start(owner)
        waitUntil("playback") { controller.status == PlaybackStatus.Playing }
        login.valid.clear()
        val before = login.asked.get()
        waitUntil("the renewal", stepMs = 200) { login.asked.get() > before }
        waitUntil("more playlists", stepMs = 200) { login.accepts(played().last()) }
        assertEquals(PlaybackStatus.Playing, controller.status)
        assertEquals(1, masterRequests())
        assertEquals(before + 1, login.asked.get())
        assertEquals(0, gate.remainingMs())
    }

    private fun revoke() {
        login!!.bound.clear()
        login!!.valid.clear()
    }

    @Test
    fun aRevokedTelevisionShowsTheBindingScreen() {
        withLogin(id)
        controller = controller { StoredConfig.Missing }
        controller.start(owner)
        waitUntil("playback") { controller.status == PlaybackStatus.Playing }
        revoke()
        waitUntil("the binding screen", stepMs = 200) { controller.status == PlaybackStatus.NeedsSetup }
        assertTrue("soon, not after the buffer has run out", SystemClock.elapsedRealtime() < 60_000)
        assertEquals(null, controller.player)
        assertFalse(bound)
        login!!.bound += id
        waitUntil("playback again", stepMs = 200) { controller.status == PlaybackStatus.Playing }
    }

    @Test
    fun aRevokedTelevisionGoesBackToItsOldPassword() {
        withLogin(id)
        controller.start(owner)
        waitUntil("playback") { controller.status == PlaybackStatus.Playing }
        revoke()
        waitUntil("the old password", stepMs = 200) { played().last().getHeader("Authorization") == expected }
        waitUntil("playback", stepMs = 200) { controller.status == PlaybackStatus.Playing }
        assertFalse(bound)
    }

    @Test
    fun aBusyKeystoreIsAskedAgainAndKeepsTheKey() {
        withLogin(id)
        pairs.error = UnrecoverableKeyException("busy")
        controller = controller { StoredConfig.Missing }
        controller.start(owner)
        waitUntil("some tries", stepMs = 200) { login!!.asked.get() == 3 }
        assertEquals(PlaybackStatus.Starting, controller.status)
        pairs.error = null
        waitUntil("playback", stepMs = 200) { controller.status == PlaybackStatus.Playing }
        assertEquals(1, pairs.made)
    }

    @Test
    fun aSilentKeystoreIsNotReportedAsAMissingBinding() {
        withLogin(id)
        bound = true
        pairs.error = UnrecoverableKeyException("busy")
        val shown = CopyOnWriteArrayList<PlaybackStatus>()
        controller.addListener { shown += controller.status }
        controller.start(owner)
        waitUntil("the message", stepMs = 200) { controller.status == PlaybackStatus.KeystoreSilent }
        pass(120)
        assertEquals(listOf(PlaybackStatus.Starting, PlaybackStatus.KeystoreSilent), shown.distinct())
        assertTrue(bound)
        pairs.error = null
        waitUntil("playback", stepMs = 200) { controller.status == PlaybackStatus.Playing }
        assertFalse(shown.contains(PlaybackStatus.NeedsSetup))
    }

    @Test
    fun aKeystoreThatFailsLaterIsReportedToo() {
        val login = withLogin(id)
        controller.start(owner)
        waitUntil("playback") { controller.status == PlaybackStatus.Playing }
        pairs.error = UnrecoverableKeyException("busy")
        login.valid.clear() // The relay was restarted.
        waitUntil("the message", stepMs = 200) { controller.status == PlaybackStatus.KeystoreSilent }
        assertTrue(bound)
        pairs.error = null
        waitUntil("playback", stepMs = 200) { controller.status == PlaybackStatus.Playing }
    }

    /** From now on the keystore works on its answer until the result is counted down. */
    private fun hangTheKeystore() = CountDownLatch(1).also { answer ->
        pairs.before = { answer.await(30, TimeUnit.SECONDS) }
    }

    @Test
    fun aHangingKeyDoesNotHoldUpTheOldPassword() {
        val login = withLogin(id)
        val answer = hangTheKeystore()
        controller.start(owner)
        waitUntil("playback") { controller.status == PlaybackStatus.Playing }
        assertTrue("${SystemClock.elapsedRealtime()}", SystemClock.elapsedRealtime() < 15_000)
        assertTrue(played().all { it.getHeader("Authorization") == expected })
        val until = SystemClock.elapsedRealtime() + 60_000
        waitUntil("a minute", stepMs = 200) { SystemClock.elapsedRealtime() > until }
        assertEquals("the picture is worth more than the key", 0, hung)
        assertEquals(PlaybackStatus.Playing, controller.status)
        assertEquals(1, login.asked.get())
        answer.countDown()
        waitUntil("the token", stepMs = 200) { bound && controller.status == PlaybackStatus.Playing }
        waitUntil("progress with the token") { login.accepts(played().last()) }
    }

    @Test
    fun aHangingRenewalDoesNotEndAMovingPicture() {
        val login = withLogin(id).apply { renewAfter = 60 }
        controller = controller { StoredConfig.Missing }
        controller.start(owner)
        waitUntil("playback") { controller.status == PlaybackStatus.Playing }
        val answer = hangTheKeystore()
        waitUntil("the renewal", stepMs = 200) { login.asked.get() == 2 }
        val until = SystemClock.elapsedRealtime() + 60_000
        waitUntil("a minute", stepMs = 200) { SystemClock.elapsedRealtime() > until }
        assertEquals(PlaybackStatus.Playing, controller.status)
        assertEquals(0, hung)
        login.valid.clear()
        waitUntil("the end, since nothing plays without the key", stepMs = 200) { hung > 0 }
        answer.countDown()
    }

    @Test
    fun aBoundTelevisionWithAHangingKeyNeedsANewProcess() {
        bound = true
        withLogin(id)
        val answer = hangTheKeystore()
        controller.start(owner)
        waitUntil("the end of the process", stepMs = 200) { hung > 0 }
        assertTrue(played().isEmpty())
        assertTrue(bound)
        answer.countDown()
    }

    @Test
    fun anAnswerAfterStandbyIsIgnored() {
        withLogin()
        val release = CountDownLatch(1)
        val answered = CountDownLatch(1)
        override = {
            if (it.path == "/device/challenge" && login!!.asked.get() == 0) {
                login!!.asked.incrementAndGet()
                release.await(30, TimeUnit.SECONDS)
                answered.countDown()
                FakeDeviceLogin.UNKNOWN
            } else null
        }
        controller = controller { StoredConfig.Missing }
        controller.start(owner)
        waitUntil("the question") { login!!.asked.get() == 1 }
        controller.stop(owner)
        login!!.bound += id
        val shown = CopyOnWriteArrayList<PlaybackStatus>()
        controller.addListener { shown += controller.status }
        controller.start(owner)
        waitUntil("playback while the old question is still open") { controller.status == PlaybackStatus.Playing }
        assertTrue("the old question holds up nothing", shown.none { it is PlaybackStatus.Waiting })
        assertEquals(1, release.count)
        release.countDown()
        assertTrue(answered.await(10, TimeUnit.SECONDS))
        val until = SystemClock.elapsedRealtime() + 5_000
        waitUntil("five seconds") {
            assertEquals(PlaybackStatus.Playing, controller.status)
            SystemClock.elapsedRealtime() > until
        }
        assertEquals(1, masterRequests())
        assertTrue(bound)
    }
}
