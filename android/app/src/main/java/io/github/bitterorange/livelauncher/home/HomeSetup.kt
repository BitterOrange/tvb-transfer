package io.github.bitterorange.livelauncher.home

import android.content.Context
import android.net.ConnectivityManager
import android.net.NetworkCapabilities
import android.os.Handler
import android.os.Looper
import io.github.bitterorange.livelauncher.R
import io.github.bitterorange.livelauncher.adb.AdbConnection
import io.github.bitterorange.livelauncher.adb.AdbKey
import io.github.bitterorange.livelauncher.adb.AdbPorts
import io.github.bitterorange.livelauncher.adb.LocalAdb
import io.github.bitterorange.livelauncher.adb.WrongCodeException
import java.io.IOException
import java.net.InetAddress
import java.util.concurrent.Executors
import org.json.JSONObject

/**
 * One visit to "set as default home screen": the phone page, the search for the
 * pairing port, and the connection to adb. It ends by itself.
 */
internal class HomeSetup(
    private val context: Context,
    private val findAddress: () -> InetAddress?,
    private val isConfigured: () -> Boolean,
    private val onEnd: () -> Unit,
) {
    private enum class Step { PAIR, CHOOSE, DONE }

    /** How the phone frames the sentence. */
    private enum class Kind { INFO, OK, FAIL }

    private val main = Handler(Looper.getMainLooper())
    private val worker = Executors.newSingleThreadExecutor()
    private val timeout = Runnable { end() }

    // Guarded by this.
    private var step = Step.PAIR
    private var busy = false
    private var risk = false
    private var kind = Kind.INFO
    private var text: String? = null
    private var ended = false

    private var key: AdbKey? = null
    private var connection: AdbConnection? = null
    private val address = findAddress() ?: throw IOException("no home network")
    private val page: PhonePage
    private val ports: AdbPorts

    val url: String get() = page.url

    /** What the phone shows, for the television as well: the phone may have lost the connection. */
    val message: String
        @Synchronized get() = text ?: context.getString(if (ports.pairing.isEmpty()) R.string.home_waiting else R.string.home_code)

    /** The last answer, if there was one, for the page that follows this one. */
    val result: String? @Synchronized get() = text

    /** True while an action of the phone is running. */
    val isBusy: Boolean @Synchronized get() = busy

    /** False once the television has moved to another address, where no phone finds this page. */
    val isReachable: Boolean
        @Synchronized get() = busy || address == findAddress()

    /** Throws an IOException without a home network. */
    init {
        page = PhonePage(address, ::answer)
        ports = AdbPorts(context)
        main.postDelayed(timeout, LIMIT_MS)
    }

    /** The page is opened again. False if this session is of no more use; it then ends. */
    fun reuse(): Boolean {
        val useful = synchronized(this) { busy || !ended && step != Step.DONE } && isReachable
        main.removeCallbacks(timeout)
        if (useful) main.postDelayed(timeout, LIMIT_MS) else end()
        return useful
    }

    /** The viewer went back to the programme. A change that is running gets finished. */
    @Synchronized
    fun finishSoon() {
        main.removeCallbacks(timeout)
        // The phone still has to learn the result.
        if (busy || step == Step.DONE) main.postDelayed(timeout, LINGER_MS) else main.post(timeout)
    }

    private fun end() {
        synchronized(this) {
            if (ended) return
            if (busy) {
                main.postDelayed(timeout, LINGER_MS)
                return
            }
            ended = true
        }
        main.removeCallbacks(timeout)
        page.close()
        ports.close()
        worker.execute { drop() }
        worker.shutdown()
        onEnd()
    }

    private fun answer(request: PhoneRequest): String? {
        if (request == PhoneRequest.Page) {
            return context.resources.openRawResource(R.raw.phone_page).use { String(it.readBytes()) }
                .replace("{{DISABLE}}", HomeSwitch.DISABLE_COMMAND).replace("{{RESTORE}}", HomeSwitch.RESTORE_COMMAND)
        }
        if (request is PhoneRequest.Action) {
            when (request.name) {
                "pair" -> {
                    val code = request.fields["code"].orEmpty()
                    if (CODE.matches(code)) begin(Step.PAIR, R.string.home_pairing) { pair(code) }
                }
                "disable" -> begin(Step.CHOOSE, R.string.home_working) { disable(request.fields["risk"] == "1") }
                "restore" -> begin(Step.CHOOSE, R.string.home_working) { restore() }
                else -> return null
            }
        }
        return status()
    }

    @Synchronized
    private fun status(): String =
        JSONObject().put("step", step.name.lowercase()).put("busy", busy).put("risk", risk)
            .put("kind", kind.name.lowercase()).put("text", message).toString()

    /** Only one action runs at a time, and only in the step that offers it. */
    @Synchronized
    private fun begin(expected: Step, message: Int, action: () -> Unit) {
        if (ended || busy || step != expected) return
        busy = true
        risk = false
        kind = Kind.INFO
        text = context.getString(message)
        worker.execute {
            try {
                action()
            } catch (error: Exception) {
                // Names only: messages may contain addresses.
                drop()
                val name = error.javaClass.simpleName
                show(Step.PAIR, context.getString(if (expected == Step.PAIR) R.string.home_pair_failed else R.string.home_lost, name), Kind.FAIL)
            }
        }
    }

    @Synchronized
    private fun show(next: Step, message: String?, kind: Kind, atRisk: Boolean = false) {
        step = next
        text = message
        this.kind = kind
        risk = atRisk
        busy = false
    }

    private fun show(next: Step, message: Int, kind: Kind, atRisk: Boolean = false) =
        show(next, context.getString(message), kind, atRisk)

    private fun pair(code: String) {
        drop()
        // The system announces the port a moment after it shows the code.
        for (attempt in 1..FIND_ATTEMPTS) if (ports.pairing.isEmpty()) Thread.sleep(500)
        val candidates = ports.pairing
        // Without a fixed text the page tells when the window has been found.
        if (candidates.isEmpty()) return show(Step.PAIR, null, Kind.INFO)
        val fresh = AdbKey()
        val failures = candidates.map { port ->
            try {
                LocalAdb.pair(port, code, fresh)
                null
            } catch (error: IOException) {
                error
            }
        }
        if (null !in failures) {
            if (failures.any { it is WrongCodeException }) return show(Step.PAIR, R.string.home_wrong_code, Kind.FAIL)
            throw failures.first()!!
        }
        key = fresh
        val open = connect() ?: return show(Step.PAIR, R.string.home_connect_failed, Kind.FAIL)
        val switch = HomeSwitch(context.packageName, open::shell)
        when {
            switch.isHalfDone() -> show(Step.CHOOSE, R.string.home_half_done, Kind.FAIL)
            switch.isStockDisabled() -> show(Step.CHOOSE, R.string.home_stock_disabled, Kind.INFO)
            else -> show(Step.CHOOSE, R.string.home_stock_enabled, Kind.INFO)
        }
    }

    /** adbd announces its port again after it has learned a key, so try for a while. */
    private fun connect(): AdbConnection? {
        val known = key ?: return null
        for (attempt in 1..CONNECT_ATTEMPTS) {
            if (attempt > 1) Thread.sleep(1_000)
            for (port in ports.connect) {
                runCatching { LocalAdb.connect(port, known) }.onSuccess {
                    connection = it
                    return it
                }
            }
        }
        return null
    }

    private fun disable(acceptWifiRisk: Boolean) {
        if (!isConfigured()) return show(Step.CHOOSE, R.string.home_not_configured, Kind.FAIL)
        change(R.string.home_disabled) { it.disable(acceptWifiRisk) }
    }

    private fun restore() = change(R.string.home_restored) { it.restore() }

    private fun change(success: Int, action: (HomeSwitch) -> Unit) {
        try {
            action(HomeSwitch(context.packageName) { command ->
                // Changing the network or the setup wizard may cut the connection.
                try {
                    (connection ?: throw IOException("not connected")).shell(command)
                } catch (_: IOException) {
                    connection?.close()
                    connection = null
                    (connect() ?: throw IOException("not connected")).shell(command)
                }
            })
            drop()
            show(Step.DONE, success, Kind.OK)
        } catch (error: SwitchException) {
            show(
                Step.CHOOSE,
                when (error.problem) {
                    SwitchProblem.NOT_A_LAUNCHER -> R.string.home_not_launcher
                    SwitchProblem.UNKNOWN_DEVICE -> R.string.home_unknown_device
                    SwitchProblem.WIFI_AT_RISK -> R.string.home_wifi
                    SwitchProblem.FAILED -> R.string.home_failed
                    SwitchProblem.FAILED_AND_STUCK -> R.string.home_stuck
                },
                Kind.FAIL,
                atRisk = error.problem == SwitchProblem.WIFI_AT_RISK,
            )
        }
    }

    /** Forgets the key and with it the permission. */
    private fun drop() {
        runCatching { connection?.close() }
        connection = null
        key = null
    }

    companion object {
        private const val LIMIT_MS = 15 * 60_000L
        private const val LINGER_MS = 60_000L
        private const val CONNECT_ATTEMPTS = 15
        private const val FIND_ATTEMPTS = 8
        private val CODE = Regex("[0-9]{6}")

        fun homeAddress(context: Context): InetAddress? {
            val manager = context.getSystemService(ConnectivityManager::class.java)
            // The address of a VPN would be useless to the phone.
            @Suppress("DEPRECATION")
            val networks = (listOfNotNull(manager.activeNetwork) + manager.allNetworks).distinct().filter {
                val able = manager.getNetworkCapabilities(it) ?: return@filter false
                able.hasCapability(NetworkCapabilities.NET_CAPABILITY_NOT_VPN) &&
                    (able.hasTransport(NetworkCapabilities.TRANSPORT_WIFI) || able.hasTransport(NetworkCapabilities.TRANSPORT_ETHERNET))
            }
            return networks.flatMap { manager.getLinkProperties(it)?.linkAddresses.orEmpty() }.map { it.address }
                .firstOrNull(PhonePage::isUsable)
        }
    }
}
