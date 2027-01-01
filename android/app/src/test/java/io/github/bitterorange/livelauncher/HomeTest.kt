package io.github.bitterorange.livelauncher

import android.net.Network
import android.net.nsd.NsdManager
import android.net.nsd.NsdServiceInfo
import android.os.Looper
import io.github.bitterorange.livelauncher.adb.ShellResult
import io.github.bitterorange.livelauncher.home.HomeSetup
import io.github.bitterorange.livelauncher.home.HomeSwitch
import io.github.bitterorange.livelauncher.home.PhonePage
import io.github.bitterorange.livelauncher.home.PhoneRequest
import io.github.bitterorange.livelauncher.home.SwitchException
import io.github.bitterorange.livelauncher.home.SwitchProblem
import java.io.File
import java.io.IOException
import java.net.ConnectException
import java.net.HttpURLConnection
import java.net.InetAddress
import java.net.ServerSocket
import java.net.Socket
import java.net.URL
import java.time.Duration
import java.util.concurrent.CopyOnWriteArrayList
import java.util.concurrent.Executor
import org.json.JSONObject
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertThrows
import org.junit.Assert.assertTrue
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.Shadows.shadowOf
import org.robolectric.annotation.Config
import org.robolectric.annotation.Implementation
import org.robolectric.annotation.Implements

private const val APP = "io.github.bitterorange.livelauncher"
private const val AUDIO = "com.google.android.audioproxy"
private const val WIZARD = "com.google.android.tungsten.setupwraith"
private const val HOME = "com.google.android.apps.tv.launcherx"

/** The few answers of a television that matter here. */
private class FakeTelevision(vararg installed: String) {
    val installed = installed.toSet()
    val disabled = LinkedHashSet<String>()
    val changes = mutableListOf<String>()
    var homes = setOf(APP, HOME)
    var wifiOwner = "android.uid.system:1000"
    var stubborn: String? = null
    var enabling = true

    fun shell(command: String): ShellResult {
        val name = command.substringAfterLast(' ')
        return when {
            command == "pm list packages --user 0" -> packages(installed)
            command == "pm list packages --user 0 -d" -> packages(disabled)
            command.startsWith("cmd package query-activities") -> ShellResult(0, homes.joinToString("\n") { "$it/.Main" })
            command.startsWith("cmd package resolve-activity") ->
                ShellResult(0, if (HOME in disabled && WIZARD !in installed - disabled) "$APP/.MainActivity" else HOME)
            command.startsWith("dumpsys wifi") -> ShellResult(0, "cname=$wifiOwner")
            command.startsWith("pm disable-user --user 0 ") -> {
                changes += "-$name"
                if (name == stubborn) ShellResult(1, "") else ShellResult(0, "").also { disabled += name }
            }
            command.startsWith("pm enable ") -> {
                changes += "+$name"
                if (enabling) ShellResult(0, "").also { disabled -= name } else throw IOException("gone")
            }
            else -> error("unexpected command: $command")
        }
    }

    private fun packages(names: Set<String>) = ShellResult(0, names.joinToString("\n") { "package:$it" })
}

class HomeSwitchTest {
    private fun problem(tv: FakeTelevision, risk: Boolean = false) =
        assertThrows(SwitchException::class.java) { HomeSwitch(APP, tv::shell).disable(risk) }.problem

    @Test
    fun disablesInOrderAndRestoresInReverse() {
        val tv = FakeTelevision(AUDIO, WIZARD, HOME)
        val switch = HomeSwitch(APP, tv::shell)
        assertFalse(switch.isStockDisabled())
        switch.disable(false)
        assertTrue(switch.isStockDisabled())
        switch.restore()
        assertEquals(listOf("-$AUDIO", "-$WIZARD", "-$HOME", "+$HOME", "+$WIZARD", "+$AUDIO"), tv.changes)
        assertTrue(tv.disabled.isEmpty())
    }

    @Test
    fun missingPackagesAreSkipped() {
        val tv = FakeTelevision(HOME)
        HomeSwitch(APP, tv::shell).disable(false)
        assertEquals(listOf("-$HOME"), tv.changes)
    }

    @Test
    fun refusesWithoutTouchingAnything() {
        val unknown = FakeTelevision(WIZARD)
        assertEquals(SwitchProblem.UNKNOWN_DEVICE, problem(unknown))
        val notHome = FakeTelevision(HOME).apply { homes = setOf(HOME) }
        assertEquals(SwitchProblem.NOT_A_LAUNCHER, problem(notHome))
        val wifi = FakeTelevision(WIZARD, HOME).apply { wifiOwner = WIZARD }
        assertEquals(SwitchProblem.WIFI_AT_RISK, problem(wifi))
        assertTrue((unknown.changes + notHome.changes + wifi.changes).isEmpty())
        HomeSwitch(APP, wifi::shell).disable(acceptWifiRisk = true)
        assertEquals(setOf(WIZARD, HOME), wifi.disabled.toSet())
    }

    @Test
    fun aFailureRestoresOnlyWhatThisRunChanged() {
        val tv = FakeTelevision(AUDIO, WIZARD, HOME).apply {
            disabled += AUDIO
            stubborn = HOME
        }
        assertEquals(SwitchProblem.FAILED, problem(tv))
        assertEquals(setOf(AUDIO), tv.disabled.toSet())
    }

    @Test
    fun anotherHomeScreenIsAFailure() {
        val tv = FakeTelevision(HOME)
        val switch = HomeSwitch(APP) { if ("resolve-activity" in it) ShellResult(0, "other.home/.Main") else tv.shell(it) }
        assertEquals(SwitchProblem.FAILED, assertThrows(SwitchException::class.java) { switch.disable(false) }.problem)
        assertTrue(tv.disabled.isEmpty())
    }

    @Test
    fun saysWhenItCouldNotRestore() {
        val tv = FakeTelevision(WIZARD, HOME).apply {
            stubborn = HOME
            enabling = false
        }
        assertEquals(SwitchProblem.FAILED_AND_STUCK, problem(tv))
    }

    /** With the wizard on and the stock home screen off the television may restart for ever. */
    @Test
    fun neverEnablesTheWizardWithoutTheStockHomeScreen() {
        val tv = FakeTelevision(AUDIO, WIZARD, HOME)
        val whole = HomeSwitch(APP, tv::shell)
        whole.disable(false)
        val broken = HomeSwitch(APP) { if (it == "pm enable $HOME") ShellResult(1, "") else tv.shell(it) }
        assertEquals(SwitchProblem.FAILED_AND_STUCK, assertThrows(SwitchException::class.java) { broken.restore() }.problem)
        assertEquals(setOf(AUDIO, WIZARD, HOME), tv.disabled.toSet())
        assertFalse(whole.isHalfDone())
        for (one in listOf(AUDIO, HOME)) {
            tv.disabled.clear()
            tv.disabled += one
            assertTrue(whole.isHalfDone())
        }
        // The stock home screen was off before, so a failure must leave the wizard off.
        val other = HomeSwitch(APP) { if ("resolve-activity" in it) ShellResult(0, "other.home/.Main") else tv.shell(it) }
        assertEquals(SwitchProblem.FAILED_AND_STUCK, assertThrows(SwitchException::class.java) { other.disable(false) }.problem)
        assertTrue(WIZARD in tv.disabled)
        tv.disabled -= HOME
        assertTrue(whole.isHalfDone())
        whole.disable(false)
        assertTrue(whole.isStockDisabled())
    }

    @Test
    fun aLostConnectionWhileRestoringIsNotSilent() {
        val switch = HomeSwitch(APP) { throw IOException("gone") }
        assertEquals(SwitchProblem.FAILED_AND_STUCK, assertThrows(SwitchException::class.java) { switch.restore() }.problem)
    }

    @Test
    fun commandsForAComputer() {
        assertEquals(
            "adb shell \"pm disable-user --user 0 $AUDIO && pm disable-user --user 0 $WIZARD && pm disable-user --user 0 $HOME\"",
            HomeSwitch.DISABLE_COMMAND,
        )
        assertEquals("adb shell \"pm enable $HOME && pm enable $WIZARD && pm enable $AUDIO\"", HomeSwitch.RESTORE_COMMAND)
    }
}

class PhonePageTest {
    private val requests = CopyOnWriteArrayList<PhoneRequest>()
    private val page = PhonePage(InetAddress.getLoopbackAddress()) {
        requests += it
        if (it is PhoneRequest.Action && it.name == "unknown") null else "answer"
    }

    private fun open(url: String, body: String? = null) = (URL(url).openConnection() as HttpURLConnection).apply {
        if (body != null) {
            doOutput = true
            outputStream.use { it.write(body.toByteArray()) }
        }
    }

    @Test
    fun servesOnlyBehindTheRandomPath() = page.use {
        assertEquals("answer", open(page.url).inputStream.reader().readText())
        assertEquals(200, open(page.url + "status").responseCode)
        assertEquals(200, open(page.url + "pair", "code=012345&x=a%20b").responseCode)
        assertEquals(
            listOf(PhoneRequest.Page, PhoneRequest.Status, PhoneRequest.Action("pair", mapOf("code" to "012345", "x" to "a b"))),
            requests.toList(),
        )
        requests.clear()
        val root = page.url.removeSuffix("/").substringBeforeLast('/')
        for (path in listOf("/", "/status", "/0000000000000000/", "/0000000000000000/status", "//status")) {
            assertEquals(path, 404, open(root + path).responseCode)
        }
        assertTrue(requests.isEmpty())
        assertEquals(404, open(page.url + "unknown", "").responseCode)
        assertEquals(404, open(page.url + "other").responseCode)
    }

    @Test
    fun survivesNonsense() = page.use {
        val port = URL(page.url).port
        for (text in listOf("\r\n", "GET\r\n\r\n", "x".repeat(9000), "POST /a/b HTTP/1.1\r\nContent-Length: 99999999\r\n\r\n",
            "POST /a/b HTTP/1.1\r\nContent-Length: -1\r\n\r\n", "GET / HTTP/1.1\r\n" + "a: b\r\n".repeat(100))) {
            runCatching {
                Socket(InetAddress.getLoopbackAddress(), port).use { socket ->
                    socket.outputStream.write(text.toByteArray())
                    socket.shutdownOutput()
                    socket.inputStream.readBytes()
                }
            }
        }
        assertTrue(requests.isEmpty())
        assertEquals(200, open(page.url).responseCode)
    }

    @Test
    fun isGoneAfterClosing() {
        page.close()
        assertThrows(ConnectException::class.java) { open(page.url).responseCode }
    }

    @Test
    fun usesHomeNetworksOnly() {
        val usable = { text: String -> PhonePage.isUsable(InetAddress.getByName(text)) }
        assertTrue(usable("192.168.1.10") && usable("10.0.0.2") && usable("172.16.0.2"))
        assertFalse(usable("203.0.113.5") || usable("100.64.0.1") || usable("127.0.0.1") || usable("169.254.1.1") || usable("fd00::1"))
    }
}

class PhonePageSourceTest {
    private val source = File("src/main/res/raw/phone_page.html").readText()

    @Test
    fun hasTheTwoCommandsAndNothingElseToFill() {
        assertEquals(listOf("{{DISABLE}}", "{{RESTORE}}"), Regex("\\{\\{.*?\\}\\}").findAll(source).map { it.value }.toList())
        assertEquals(2, source.split("{{").size - 1)
    }

    /** The phone may have no other connection, and the page asks in itself instead of with confirm(). */
    @Test
    fun needsNothingElse() {
        for (text in listOf("src=", "href=", "http://", "https://", "url(", "@import", "confirm(", "alert(")) assertFalse(text, text in source)
    }

    @Test
    fun theScriptFindsEveryElement() {
        val ids = Regex("""\bid="(\w+)"""").findAll(source).map { it.groupValues[1] }.toList()
        assertEquals(ids.distinct(), ids)
        val used = Regex("""\$\('(\w+)'\)|data-copy="(\w+)"""").findAll(source).map { it.groupValues[1] + it.groupValues[2] }.toSet()
        assertEquals(emptySet<String>(), used - ids.toSet())
        assertTrue(used.containsAll(listOf("state", "text", "lost", "pair", "choose", "sure", "yes", "no", "c1", "c2")))
    }
}

/** Announces one pairing port of this device, if there is one. */
@Implements(NsdManager::class)
class ShadowPairingPort {
    @Implementation
    fun discoverServices(type: String, protocol: Int, network: Network?, executor: Executor, listener: NsdManager.DiscoveryListener) {
        if (port != 0 && "pairing" in type) listener.onServiceFound(NsdServiceInfo().apply { serviceName = "adb" })
    }

    @Implementation
    fun registerServiceInfoCallback(info: NsdServiceInfo, executor: Executor, callback: NsdManager.ServiceInfoCallback) {
        info.hostAddresses = listOf(InetAddress.getLoopbackAddress())
        info.port = port
        callback.onServiceUpdated(info)
    }

    companion object {
        var port = 0
    }
}

@RunWith(RobolectricTestRunner::class)
@Config(shadows = [ShadowPairingPort::class])
class HomeSetupTest {
    private val app = RuntimeEnvironment.getApplication()

    private fun visit(action: (HomeSetup) -> Unit) {
        var ended = false
        val setup = HomeSetup(app, { InetAddress.getLoopbackAddress() }, { true }, { ended = true })
        try {
            action(setup)
        } finally {
            setup.finishSoon()
            shadowOf(Looper.getMainLooper()).idleFor(Duration.ofMinutes(2))
            ShadowPairingPort.port = 0
        }
        assertTrue(ended)
    }

    private fun HomeSetup.ask(path: String, body: String? = null) = (URL(url + path).openConnection() as HttpURLConnection).run {
        if (body != null) {
            doOutput = true
            outputStream.use { it.write(body.toByteArray()) }
        }
        inputStream.reader().readText()
    }

    private fun HomeSetup.expect(step: String, busy: Boolean, kind: String, text: String, answer: String = ask("status")) {
        val state = JSONObject(answer)
        assertEquals(setOf("step", "busy", "risk", "kind", "text"), state.keys().asSequence().toSet())
        assertEquals(listOf(step, busy, false, kind, text), listOf("step", "busy", "risk", "kind", "text").map(state::get))
        assertEquals(busy, isBusy)
    }

    private fun HomeSetup.await() {
        for (i in 1..200) if (isBusy) Thread.sleep(50)
    }

    @Test
    fun fillsInThePage() = visit {
        val page = it.ask("")
        assertFalse("{{" in page)
        assertTrue(">${HomeSwitch.DISABLE_COMMAND}</textarea>" in page && ">${HomeSwitch.RESTORE_COMMAND}</textarea>" in page)
    }

    @Test
    fun waitingIsNotAFailure() = visit {
        it.expect("pair", false, "info", app.getString(R.string.home_waiting))
        it.expect("pair", false, "info", app.getString(R.string.home_waiting), it.ask("pair", "code=12345"))
        it.expect("pair", false, "info", app.getString(R.string.home_waiting), it.ask("disable", ""))
        it.expect("pair", true, "info", app.getString(R.string.home_pairing), it.ask("pair", "code=012345"))
        it.await()
        it.expect("pair", false, "info", app.getString(R.string.home_waiting))
    }

    @Test
    fun aFailureIsMarkedUntilTheNextAttempt() {
        ServerSocket(0, 1, InetAddress.getLoopbackAddress()).use { ShadowPairingPort.port = it.localPort }
        visit {
            it.expect("pair", false, "info", app.getString(R.string.home_code))
            it.ask("pair", "code=012345")
            it.await()
            it.expect("pair", false, "fail", app.getString(R.string.home_pair_failed, "ConnectException"))
        }
    }
}
