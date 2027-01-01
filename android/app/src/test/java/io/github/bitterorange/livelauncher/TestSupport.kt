package io.github.bitterorange.livelauncher

import io.github.bitterorange.livelauncher.config.AesGcmCipher
import io.github.bitterorange.livelauncher.config.KeySource
import io.github.bitterorange.livelauncher.config.SecretCipher
import io.github.bitterorange.livelauncher.device.DeviceIdentity
import io.github.bitterorange.livelauncher.device.KeyPairSource
import io.github.bitterorange.livelauncher.network.AuthGate
import io.github.bitterorange.livelauncher.recovery.CrashGuard
import java.io.File
import java.net.InetAddress
import java.security.KeyFactory
import java.security.KeyPair
import java.security.KeyPairGenerator
import java.security.Signature
import java.security.spec.ECGenParameterSpec
import java.security.spec.X509EncodedKeySpec
import java.util.Base64
import java.util.UUID
import java.util.concurrent.ConcurrentHashMap
import java.util.concurrent.CopyOnWriteArrayList
import java.util.concurrent.Executor
import java.util.concurrent.atomic.AtomicInteger
import javax.crypto.Cipher
import javax.crypto.KeyGenerator
import javax.crypto.SecretKey
import okhttp3.Dispatcher
import okhttp3.OkHttpClient
import okhttp3.Protocol
import okhttp3.Response
import okhttp3.ResponseBody.Companion.toResponseBody
import okhttp3.mockwebserver.MockResponse
import okhttp3.mockwebserver.RecordedRequest
import org.json.JSONObject
import org.robolectric.android.util.concurrent.InlineExecutorService

/** Robolectric has no Android Keystore, so tests keep the key in memory. */
class MemoryKeys : KeySource {
    var key: SecretKey? = null
    var loadError: Exception? = null

    override fun existing(): SecretKey? {
        loadError?.let { throw it }
        return key
    }

    /** Writes the file that versions up to 1.3 left behind. */
    fun storeConfig(directory: File, url: String, username: String, password: String) {
        val cipher = Cipher.getInstance("AES/GCM/NoPadding")
        cipher.init(Cipher.ENCRYPT_MODE, KeyGenerator.getInstance("AES").generateKey().also { key = it })
        cipher.updateAAD("$url\n$username".toByteArray())
        val sealed = cipher.doFinal(password.toByteArray())
        val base64 = Base64.getEncoder()
        val record = JSONObject().put("url", url).put("username", username)
            .put("iv", base64.encodeToString(cipher.iv)).put("sealed_password", base64.encodeToString(sealed))
        File(directory, "server.json").writeText(record.toString())
    }
}

/** The device key without a keystore. */
class MemoryKeyPairs : KeyPairSource {
    var pair: KeyPair? = null
    var made = 0
    @Volatile var error: Exception? = null

    /** Runs before every answer, on the thread that asks. */
    @Volatile var before: () -> Unit = {}

    override fun existing(): KeyPair? {
        before()
        error?.let { throw it }
        return pair
    }

    override fun create(): KeyPair = KeyPairGenerator.getInstance("EC").run {
        initialize(ECGenParameterSpec("secp384r1"))
        generateKeyPair()
    }.also {
        pair = it
        made++
    }
}

/** The device login of the relay, as strict as the real one about everything the app sends. */
class FakeDeviceLogin(private val host: String) {
    val bound: MutableSet<String> = ConcurrentHashMap.newKeySet()
    val valid: MutableSet<String> = ConcurrentHashMap.newKeySet()
    val asked = AtomicInteger()
    @Volatile var renewAfter = 1800

    /** Ids of all devices that asked for a token. */
    val seen = CopyOnWriteArrayList<String>()
    private val nonces: MutableSet<String> = ConcurrentHashMap.newKeySet()

    fun answer(request: RecordedRequest): MockResponse = when (request.path) {
        "/device/challenge" -> {
            asked.incrementAndGet()
            val nonce = UUID.randomUUID().toString().also(nonces::add)
            MockResponse().setBody("""{"nonce":"$nonce"}""")
        }
        "/device/token" -> token(request.getHeader("Authorization")!!)
        else -> MockResponse().setResponseCode(404)
    }

    private fun token(header: String): MockResponse {
        val (id, key, nonce, signature) = header.removePrefix("TVB-Device ").split('.')
        seen += id
        if (!nonces.remove(nonce)) return MockResponse().setResponseCode(400)
        if (id !in bound) return UNKNOWN
        if (!verify(key, host, id, nonce, signature)) return MockResponse().setResponseCode(400)
        val token = UUID.randomUUID().toString().also(valid::add)
        return MockResponse().setBody("""{"token":"$token","renew_after":$renewAfter,"expires_in":${renewAfter * 2}}""")
    }

    /** Whether a playback request carries a token that is still good. */
    fun accepts(request: RecordedRequest) = request.getHeader("Authorization")?.removePrefix("Bearer ") in valid

    companion object {
        val UNKNOWN: MockResponse
            get() = MockResponse().setResponseCode(401).setHeader("WWW-Authenticate", "TVB-Device error=\"unknown_device\"")

        /** What a relay without the device login answers. */
        val BASIC: MockResponse
            get() = MockResponse().setResponseCode(401).setHeader("WWW-Authenticate", "Basic realm=\"x\"")

        fun verify(key: String, host: String, id: String, nonce: String, signature: String): Boolean {
            val spki = Base64.getUrlDecoder().decode(key)
            if (DeviceIdentity(spki).id != id) return false
            return Signature.getInstance("SHA384withECDSA").run {
                initVerify(KeyFactory.getInstance("EC").generatePublic(X509EncodedKeySpec(spki)))
                update("tvb-transfer/device-token/v1\n$host\n$id\n$nonce".toByteArray())
                verify(Base64.getUrlDecoder().decode(signature))
            }
        }
    }
}

class MemoryGateStore(var state: AuthGate.State? = null) : AuthGate.Store {
    override fun load() = state
    override fun save(state: AuthGate.State) {
        this.state = state
    }
}

class MemoryCrashStore(override var unfinishedStarts: Int = 0) : CrashGuard.Store

class TestApp : App() {
    val keys = MemoryKeys()
    val pairs = MemoryKeyPairs()
    var answer = 404
    var body = ""

    /** Off, so that every change is complete at once. */
    var animated = false

    /** For the phone page. Null is no home network. */
    var home: InetAddress? = null

    override fun homeAddress() = home
    override fun animationsEnabled() = animated
    override fun installCrashHandler() = Unit
    override fun createCipher(): SecretCipher = AesGcmCipher(keys)
    override fun createExecutor(): Executor = Executor(Runnable::run)
    override fun createKeyPairSource(): KeyPairSource = pairs

    /** Answers every request at once with [answer] and [body], never from the network. */
    override fun createHttpClient() = OkHttpClient.Builder()
        .dispatcher(Dispatcher(InlineExecutorService()))
        .addInterceptor { chain ->
            Response.Builder().request(chain.request()).protocol(Protocol.HTTP_1_1).message("")
                .code(answer).body(body.toResponseBody()).build()
        }
        .build()
}
