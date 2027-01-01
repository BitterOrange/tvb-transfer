package io.github.bitterorange.livelauncher

import android.content.Intent
import android.content.pm.ActivityInfo
import android.content.pm.ResolveInfo
import android.graphics.Rect
import android.os.Looper
import android.os.SystemClock
import android.view.KeyEvent
import android.view.View
import android.view.ViewGroup
import android.widget.ImageView
import android.widget.TextView
import androidx.annotation.OptIn
import androidx.core.view.children
import androidx.core.view.isVisible
import androidx.media3.common.Format
import androidx.media3.common.MimeTypes
import androidx.media3.common.TrackGroup
import androidx.media3.common.TrackSelectionParameters
import androidx.media3.common.Tracks
import androidx.media3.common.util.UnstableApi
import androidx.media3.exoplayer.ExoPlayer
import androidx.test.platform.app.InstrumentationRegistry
import io.github.bitterorange.livelauncher.player.PlaybackController
import io.github.bitterorange.livelauncher.player.PlaybackStatus
import io.github.bitterorange.livelauncher.ui.MenuButton
import io.github.bitterorange.livelauncher.ui.MenuTile
import io.github.bitterorange.livelauncher.ui.MenuView
import io.github.bitterorange.livelauncher.ui.fitAddress
import io.github.bitterorange.livelauncher.ui.figure.HoldRingView
import io.github.bitterorange.livelauncher.ui.figure.Loader
import io.github.bitterorange.livelauncher.ui.figure.LoaderChoice
import io.github.bitterorange.livelauncher.ui.figure.LoaderView
import io.github.bitterorange.livelauncher.ui.figure.MiniLoaderView
import java.lang.reflect.Proxy
import java.net.InetAddress
import java.time.Duration
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.Robolectric
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.Shadows.shadowOf
import org.robolectric.android.controller.ActivityController
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode
import org.robolectric.shadows.ShadowChoreographer

/** The maintenance menu on a picture of 1920 × 1080, used with the keys of a remote. */
@RunWith(RobolectricTestRunner::class)
@Config(qualifiers = "w960dp-h540dp-land-xhdpi", shadows = [ShadowPairingPort::class])
@GraphicsMode(GraphicsMode.Mode.NATIVE)
class MenuTest {
    private val app get() = RuntimeEnvironment.getApplication() as TestApp
    private val up = KeyEvent.KEYCODE_DPAD_UP
    private val down = KeyEvent.KEYCODE_DPAD_DOWN
    private val left = KeyEvent.KEYCODE_DPAD_LEFT
    private val right = KeyEvent.KEYCODE_DPAD_RIGHT
    private val ok = KeyEvent.KEYCODE_DPAD_CENTER
    private val arrows = listOf(up, up, down, down, left, right, left, right)

    /** As in PromptLayerTest: a change takes its time, in steps of 10 ms. */
    @Before
    fun oneFrameAtATime() {
        ShadowChoreographer.setPaused(true)
        ShadowChoreographer.setFrameDelay(Duration.ofMillis(10))
        InstrumentationRegistry.getInstrumentation().setInTouchMode(false) // Keys, no finger.
    }

    private fun pass(ms: Long) = repeat((ms / 10).toInt()) {
        shadowOf(Looper.getMainLooper()).idleFor(Duration.ofMillis(10))
    }

    private inner class Screen(val controller: ActivityController<MainActivity> = Robolectric.buildActivity(MainActivity::class.java).setup()) {
        val activity: MainActivity = controller.get()
        val menu: MenuView = activity.findViewById(R.id.maintenance)
        val page: View = activity.findViewById(R.id.maintenance_page)
        val column: ViewGroup = activity.findViewById(R.id.maintenance_content)
        val words: ViewGroup = activity.findViewById(R.id.maintenance_text)
        val ring: HoldRingView = activity.findViewById(R.id.hold_ring)
        val labels get() = menu.buttons.map { it.text.toString() }
        val focused get() = menu.buttons.single { it.isFocused }
        val text get() = words.all().filterIsInstance<TextView>().joinToString("\n") { it.text }
        private var pressed = 0L

        init {
            pass(50)
        }

        fun View.all(): List<View> = listOf(this) + ((this as? ViewGroup)?.children?.toList()?.flatMap { it.all() }.orEmpty())

        fun press(keyCode: Int) {
            pressed = SystemClock.uptimeMillis()
            activity.dispatchKeyEvent(KeyEvent(pressed, pressed, KeyEvent.ACTION_DOWN, keyCode, 0))
        }

        fun release(keyCode: Int) =
            activity.dispatchKeyEvent(KeyEvent(pressed, SystemClock.uptimeMillis(), KeyEvent.ACTION_UP, keyCode, 0))

        fun key(vararg keyCodes: Int) = keyCodes.forEach {
            press(it)
            release(it)
            pass(20)
        }

        fun open() {
            key(*arrows.toIntArray())
            press(ok)
            pass(3_010)
            release(ok)
            pass(20)
            assertTrue(menu.isOpen)
        }

        fun choose(text: Int) {
            menu.buttons.single { it.text == app.getString(text) }.requestFocus()
            key(ok)
        }

        fun back() {
            activity.onBackPressedDispatcher.onBackPressed()
            pass(20)
        }

        fun placeOf(view: View) = Rect(0, 0, view.width, view.height).also { menu.offsetDescendantRectToMyCoords(view, it) }
            .apply { offset(0, -menu.scrollY) }

        fun assertOnScreen(view: View) =
            assertTrue("${placeOf(view)}", Rect(48, 54, 1824, 1016).contains(placeOf(view)))

        /** Every button can be reached, and is then all there, with the title above the first one. */
        fun walk() {
            val all = menu.buttons
            val first = { repeat(all.size) { key(left) } } // Options stand side by side.
            repeat(all.size) { key(up) }
            first()
            pass(200)
            for ((i, button) in all.withIndex()) {
                assertTrue(button.isFocused)
                pass(200)
                assertOnScreen(button)
                if (i == 0) assertEquals("the title", 64, placeOf(column.getChildAt(0)).top)
                if (button is MenuTile && all.getOrNull(i + 1)?.parent === button.parent) {
                    key(right)
                } else {
                    key(down)
                    first()
                }
            }
        }
    }

    @Test
    fun nothingShowsBeforeTheArrowsAreCompleteAndThenOnlyTheRing() {
        app.animated = true
        app.state.crashes.unfinishedStarts = 3 // Otherwise OK opens the menu at once.
        val screen = Screen()
        for (each in arrows) {
            screen.press(each)
            assertFalse(screen.ring.isVisible || screen.menu.isVisible)
            assertNull(screen.activity.currentFocus)
            screen.release(each)
        }
        screen.press(ok)
        assertTrue(screen.ring.isVisible && screen.ring.isRunning)
        pass(20)
        assertEquals(Rect(900, 540, 1020, 660), Rect().also(screen.ring::getGlobalVisibleRect))
        pass(1_500)
        assertEquals(1f, screen.ring.alpha)
        screen.release(ok)
        assertFalse("in the same moment", screen.ring.isVisible)
        pass(3_000)
        assertFalse(screen.menu.isVisible)

        screen.key(*arrows.toIntArray())
        screen.press(ok)
        screen.activity.onWindowFocusChanged(false)
        assertFalse(screen.ring.isVisible)
        pass(3_100)
        assertFalse(screen.menu.isOpen)
    }

    @Test
    fun theRingGivesWayToTheMenuWhichIgnoresTheSamePress() {
        app.animated = true
        app.state.crashes.unfinishedStarts = 3
        val screen = Screen()
        screen.key(*arrows.toIntArray())
        screen.press(ok)
        pass(2_980)
        assertTrue(screen.ring.isVisible && !screen.menu.isVisible)
        pass(30)
        assertTrue(!screen.ring.isVisible && screen.menu.isOpen)
        assertEquals(app.getString(R.string.maintenance_resume), screen.focused.text)
        screen.activity.dispatchKeyEvent(KeyEvent(0, SystemClock.uptimeMillis(), KeyEvent.ACTION_DOWN, ok, 30))
        pass(200)
        screen.release(ok)
        pass(200)
        assertTrue(screen.menu.isOpen)
    }

    @Test
    fun onTheBindingScreenOkOpensTheMenuWithoutARing() {
        val screen = Screen()
        screen.press(ok)
        assertTrue(screen.menu.isOpen && !screen.ring.isVisible)
    }

    @Test
    fun allSevenEntriesFitOnTheScreen() {
        val screen = Screen().apply { open() }
        assertEquals(
            listOf("继续播放", "系统设置", "绑定电视", "设为默认桌面", "音轨", "显示", "诊断信息"),
            screen.labels,
        )
        for ((i, button) in screen.menu.buttons.withIndex()) {
            val place = screen.placeOf(button)
            assertEquals(listOf(128, 592, 104), listOf(place.left, place.width(), place.height()))
            assertEquals(190f + 120 * i, place.top.toFloat(), 4f)
        }
        screen.walk()
        assertEquals("nothing to scroll", 0, screen.menu.scrollY)
    }

    @Test
    fun everyPageCanBeUsedWithLargeText() {
        for (scale in listOf(1f, 1.3f)) {
            RuntimeEnvironment.setFontScale(scale)
            app.home = InetAddress.getLoopbackAddress()
            val screen = Screen().apply { open() }
            screen.walk()
            for (page in listOf(R.string.maintenance_binding, R.string.maintenance_home, R.string.maintenance_audio, R.string.maintenance_display, R.string.maintenance_diagnostics)) {
                screen.choose(page)
                screen.walk()
                for (line in with(screen) { page().filterIsInstance<TextView>() }) {
                    val place = screen.placeOf(line)
                    assertTrue("${line.text}: $place", place.left >= 128 && place.right <= 1824)
                    assertTrue(line.text.toString(), line.layout.height <= line.height)
                }
                screen.back()
                assertEquals("where the page was entered", app.getString(page), screen.focused.text)
            }
            screen.activity.closeMaintenance()
            pass(2_000)
            screen.controller.pause().stop().destroy()
        }
    }

    private fun Screen.page() = page.all()

    @Test
    fun theArrowsStayInTheListAndReadALongPage() {
        val screen = Screen().apply { open() }
        screen.key(left, right, up)
        assertEquals(0, screen.menu.buttons.indexOf(screen.focused))
        screen.key(*IntArray(20) { down })
        assertEquals(6, screen.menu.buttons.indexOf(screen.focused))

        app.crashNote.writeText("a line of a crash that is far too long for one line of the page\n".repeat(20))
        screen.key(ok)
        pass(50)
        assertTrue(screen.text.contains("a line of a crash"))
        assertEquals(0, screen.menu.scrollY)
        screen.key(down)
        assertEquals(320, screen.menu.scrollY)
        screen.key(*IntArray(20) { down })
        assertEquals("the end", screen.page.height, screen.menu.scrollY + 1080)
        screen.key(up)
        assertEquals(screen.page.height - 1080 - 320, screen.menu.scrollY)
        screen.key(*IntArray(20) { up })
        assertEquals(0, screen.menu.scrollY)
        assertTrue(screen.focused.isFocused)
    }

    @Test
    fun movingAwayTakesBackAHeldOk() {
        val screen = Screen().apply { open() }
        screen.key(down)
        for (away in listOf(down, left, up)) {
            screen.press(ok)
            assertTrue(screen.focused.isPressed)
            screen.press(away)
            screen.release(ok)
            pass(50)
            assertNull("the settings", shadowOf(screen.activity).nextStartedActivity)
        }
        assertEquals(1, screen.menu.buttons.indexOf(screen.focused))
        screen.key(ok)
        assertEquals("android.settings.SETTINGS", shadowOf(screen.activity).nextStartedActivity.action)
    }

    @Test
    fun theFocusGrowsAndTurnsAroundFromWhereItIs() {
        app.animated = true
        val screen = Screen().apply { open() }
        val (first, second) = screen.menu.buttons
        assertEquals("a new page has its focus at once", 1.03f, first.scaleX)
        assertEquals(app.getColor(R.color.bg), first.currentTextColor)
        assertEquals(app.getColor(R.color.ink2), second.currentTextColor)
        screen.press(down)
        pass(40)
        val (shrinking, growing) = first.scaleX to second.scaleX
        assertTrue("$shrinking, $growing", shrinking in 1.001f..1.029f && growing in 1.001f..1.029f)
        screen.press(up)
        assertEquals(shrinking, first.scaleX, .001f)
        assertEquals(growing, second.scaleX, .001f)
        pass(150)
        assertEquals(1.03f, first.scaleX)
        assertEquals(1f, second.scaleX)
        screen.press(down)
        pass(150)
        screen.press(ok)
        pass(100)
        assertEquals(.98f, second.scaleX)
        screen.release(ok)
        pass(150)
        assertEquals(1.03f, second.scaleX)
    }

    @Test
    fun theMenuFadesButNeverMakesAnybodyWait() {
        app.animated = true
        val screen = Screen()
        screen.press(ok)
        assertTrue(screen.menu.isOpen && screen.menu.alpha < .1f)
        assertTrue("usable at once", screen.menu.buttons.first().isFocused)
        screen.release(ok)
        pass(200)
        assertEquals(1f, screen.menu.alpha)
        assertEquals("the first page comes with the menu", 1f, screen.page.alpha)

        screen.choose(R.string.maintenance_diagnostics)
        assertTrue("${screen.page.alpha}", screen.page.alpha in .3f..(.99f))
        screen.back()
        assertTrue(screen.page.alpha in .3f..(.99f))
        pass(150)
        assertEquals(1f, screen.page.alpha)

        val settings = screen.menu.buttons[1]
        screen.back()
        assertFalse(screen.menu.isOpen)
        pass(30)
        assertTrue(screen.menu.isVisible && screen.menu.alpha < 1)
        settings.performClick()
        assertNull("a page that fades away does nothing", shadowOf(screen.activity).nextStartedActivity)
        pass(50)
        val alpha = screen.menu.alpha
        screen.press(ok)
        assertEquals("opened again in the middle", alpha, screen.menu.alpha)
        screen.release(ok)
        pass(200)
        assertEquals(1f, screen.menu.alpha)
        assertEquals(7, screen.menu.buttons.size)
        assertEquals("starts again with the first entry", 0, screen.menu.buttons.indexOf(screen.focused))

        screen.key(KeyEvent.KEYCODE_DPAD_DOWN, ok, KeyEvent.KEYCODE_DPAD_UP)
        screen.back()
        pass(150)
        assertFalse(screen.menu.isVisible)
        assertEquals(0, screen.column.childCount + screen.words.childCount)
    }

    @Test
    fun aMenuLeftOpenDoesNotFadeAwayBeforeTheViewer() {
        app.animated = true
        val screen = Screen().apply { open() }
        screen.controller.pause().stop()
        pass(1_000)
        shadowOf(Looper.getMainLooper()).idleFor(Duration.ofHours(1))
        screen.controller.restart().start().resume()
        assertFalse(screen.menu.isVisible)
    }

    @Test
    fun theBackButtonOfTheBindingPageNeverJumps() {
        app.pairs.error = java.security.UnrecoverableKeyException("busy")
        val screen = Screen().apply { open() }
        app.animated = true
        var turning = false
        app.pairs.before = { turning = turning || with(screen) { words.all().any { it is MiniLoaderView && it.isVisible && it.isRunning } } }
        screen.choose(R.string.maintenance_binding)
        assertTrue("first it reads the key", turning)
        pass(50)
        assertTrue(screen.text.contains("暂时读不到"))
        val place = screen.placeOf(screen.focused)
        assertFalse(screen.column.getChildAt(1) is ImageView)
        app.pairs.before = {}
        app.pairs.error = null
        pass(3_100)
        assertTrue(screen.column.getChildAt(1) is ImageView)
        assertEquals(place, screen.placeOf(screen.focused))
        assertEquals(Rect(128, 191, 528, 591), screen.placeOf(screen.column.getChildAt(1)))
    }

    @Test
    fun homeFromTheSystemSettingsShowsNoMenu() {
        app.animated = true
        val screen = Screen().apply { open() }
        screen.controller.pause().stop().restart().start()
        screen.controller.newIntent(Intent(Intent.ACTION_MAIN).addCategory(Intent.CATEGORY_HOME))
        assertFalse("gone before the first frame", screen.menu.isVisible)
        screen.controller.resume()
        screen.open()
        screen.controller.pause().newIntent(Intent(Intent.ACTION_MAIN)).resume()
        assertTrue("fades while somebody looks", screen.menu.isVisible)
    }

    @Test
    fun noAddressIsCut() {
        val random = java.util.Random(1)
        for (scale in listOf(1.15f, 1.3f)) {
            RuntimeEnvironment.setFontScale(scale)
            val screen = Screen()
            repeat(200) {
                val token = (1..16).map { "0123456789abcdef"[random.nextInt(16)] }.joinToString("")
                val url = "http://192.168.1.10:${10_000 + random.nextInt(50_000)}/$token/"
                val line = TextView(screen.activity, null, 0, R.style.Words_Address).apply { text = url }
                fitAddress(line, 1024)
                assertTrue(url, line.paint.measureText(url) <= 1024)
            }
            screen.controller.pause().stop().destroy()
        }
    }

    @Test
    fun theHomePageFitsAndNamesTheAddressAlone() {
        for (scale in listOf(1f, 1.3f)) {
            RuntimeEnvironment.setFontScale(scale)
            app.home = InetAddress.getLoopbackAddress()
            val screen = Screen().apply { open() }
            screen.choose(R.string.maintenance_home)
            pass(50)
            val url = app.homeSetup!!.url
            val address = with(screen) { page.all().filterIsInstance<TextView>().filter { it.text.contains("http") } }.single()
            assertEquals(url, address.text.toString())
            assertEquals(1, address.lineCount)
            assertTrue("no part is missing", address.layout.getLineEnd(0) == url.length && address.layout.getLineWidth(0) <= 1024)
            assertEquals(app.getString(R.string.home_developer), screen.focused.text)
            if (scale == 1f) {
                assertEquals(0, screen.menu.scrollY)
                assertTrue("all on one screen", screen.page.height <= 1080)
                (screen.menu.buttons + address + screen.column.getChildAt(1)).forEach(screen::assertOnScreen)
                assertEquals(1f, address.paint.textSize / 44)
            }
            assertTrue(screen.text.endsWith(app.getString(R.string.home_waiting)))
            assertFalse(with(screen) { words.all().any { it is MiniLoaderView && it.isVisible } })

            // The television loses its address.
            app.home = null
            pass(1_100)
            assertEquals(listOf("系统设置", "返回"), screen.labels)
            assertEquals(app.getString(R.string.home_no_network), screen.text)
            assertEquals("no picture", 3, screen.column.childCount)
            screen.activity.closeMaintenance()
            pass(2_000)
            assertNull(app.homeSetup)
            screen.controller.pause().stop().destroy()
        }
    }

    @Test
    fun aResultOutlivesTheAddressOfThePage() {
        app.home = InetAddress.getLoopbackAddress()
        val screen = Screen().apply { open() }
        screen.choose(R.string.maintenance_home)
        val setup = app.homeSetup!!
        java.net.URL(setup.url + "pair").openConnection().apply { doOutput = true }.run {
            getOutputStream().use { it.write("code=012345".toByteArray()) }
            getInputStream().readBytes()
        }
        assertTrue(setup.isBusy)
        pass(1_010)
        assertTrue(with(screen) { words.all().any { it is MiniLoaderView && it.isVisible } })
        assertTrue(screen.text.endsWith(app.getString(R.string.home_pairing)))
        ShadowPairingPort.port = java.net.ServerSocket(0).use { it.localPort }
        for (i in 1..200) if (setup.isBusy) Thread.sleep(50)
        ShadowPairingPort.port = 0
        app.home = null
        val result = setup.result
        pass(1_100)
        assertEquals(listOfNotNull(result, app.getString(R.string.home_no_network)).joinToString("\n"), screen.text)
    }

    /** Puts a player into the controller that only knows its tracks. */
    @OptIn(UnstableApi::class)
    private fun PlaybackController.play(vararg languages: String) {
        val groups = languages.mapIndexed { i, language ->
            val format = Format.Builder().setId("$i").setLanguage(language).setSampleMimeType(MimeTypes.AUDIO_AAC).build()
            Tracks.Group(TrackGroup("$i", format), false, intArrayOf(androidx.media3.common.C.FORMAT_HANDLED), booleanArrayOf(i == 0))
        }
        val fake = Proxy.newProxyInstance(javaClass.classLoader, arrayOf(ExoPlayer::class.java)) { _, method, _ ->
            when {
                method.name == "getCurrentTracks" -> Tracks(groups)
                method.name == "getTrackSelectionParameters" -> TrackSelectionParameters.Builder().build()
                method.returnType == Boolean::class.java -> false
                method.returnType == Int::class.java -> 0
                method.returnType == Long::class.java -> 0L
                else -> null
            }
        }
        PlaybackController::class.java.getDeclaredField("player").apply { isAccessible = true }.set(this, fake)
    }

    @Test
    fun theAudioPageMarksTheChoice() {
        val screen = Screen().apply { open() }
        screen.choose(R.string.maintenance_audio)
        assertEquals(listOf("返回"), screen.labels)
        assertEquals(app.getString(R.string.audio_none), screen.text)
        screen.back()

        app.controller.play("yue", "en")
        screen.choose(R.string.maintenance_audio)
        assertEquals(listOf("✓ 跟随节目默认", "音轨 1：yue", "音轨 2：en", "返回"), screen.labels)
        assertEquals("", screen.text)
        assertEquals(0, screen.menu.buttons.indexOf(screen.focused))
        screen.key(down, down, ok)
        assertEquals(listOf("跟随节目默认", "音轨 1：yue", "✓ 音轨 2：en", "返回"), screen.labels)
        assertEquals(2, screen.menu.buttons.indexOf(screen.focused))
        assertTrue(screen.focused.chosen)
        assertEquals("en", app.state.audio?.language)
        screen.key(ok)
        assertEquals("en", app.state.audio?.language)
        screen.back()
        screen.key(ok)
        assertEquals("the focus starts on the choice", 2, screen.menu.buttons.indexOf(screen.focused))
        screen.key(up, up, ok)
        assertNull(app.state.audio)
    }

    private val names = listOf("月行", "潮线", "盈亏", "随机", "默认", "长者", "返回")
    private val Screen.at get() = names[menu.buttons.indexOf(focused)]
    private val Screen.chosen get() = menu.buttons.filter { it.chosen }.map { it.text.toString() }
    private val Screen.preview get() = words.all().filterIsInstance<LoaderView>().single()

    @Test
    fun theDisplayPageChangesAndShowsTheLook() {
        app.animated = true
        app.state.loader = LoaderChoice.PHASE
        val screen = Screen().apply { open() }
        screen.choose(R.string.maintenance_display)
        assertEquals(names, screen.labels)
        assertEquals(listOf("盈亏", "默认"), screen.chosen)
        assertEquals("盈亏", screen.at)
        val preview = screen.preview
        assertTrue(preview.loader == Loader.PHASE && preview.isRunning)
        assertEquals("预览\n" + app.getString(R.string.failure_server), screen.text)
        screen.key(left, ok)
        assertEquals(listOf("潮线", "默认"), screen.chosen)
        assertEquals(Loader.TIDE, preview.loader)
        assertEquals(LoaderChoice.TIDE, app.state.loader)
        screen.key(right, right)
        repeat(20) {
            val last = preview.loader
            screen.key(ok)
            assertTrue("a new one each time", preview.loader != last)
        }
        assertEquals(LoaderChoice.RANDOM, app.state.loader)
        val last = preview.loader
        screen.key(down, right, ok)
        assertEquals(listOf("随机", "长者"), screen.chosen)
        assertEquals("长者", screen.at)
        assertTrue(app.state.elderCopy)
        assertEquals("预览\n" + app.getString(R.string.failure_server_elder), screen.text)
        assertEquals("only the sentence has changed", last, preview.loader)
        assertEquals(
            "the screen below follows at once",
            app.getString(R.string.binding_title_elder),
            screen.activity.findViewById<TextView>(R.id.binding_title).text.toString(),
        )
        screen.back()
        assertFalse(preview.isAttachedToWindow)
    }

    @Test
    fun theArrowsGoThroughTheRowsWithoutChangingAnything() {
        app.state.loader = LoaderChoice.TIDE
        app.state.elderCopy = true
        val screen = Screen().apply { open() }
        screen.choose(R.string.maintenance_display)
        fun expect(place: String, vararg keys: Int) {
            screen.key(*keys)
            assertEquals(place, screen.at)
        }
        expect("潮线")
        expect("月行", left)
        expect("月行", left, up)
        expect("长者", down)
        expect("长者", right)
        expect("默认", left)
        expect("返回", down)
        expect("返回", left, right, down)
        expect("长者", up)
        expect("潮线", up)
        expect("随机", right, right, right)
        expect("长者", down)
        assertEquals(listOf("潮线", "长者"), screen.chosen)
        assertEquals(LoaderChoice.TIDE, app.state.loader)
        for (away in listOf(left, up)) {
            screen.press(ok)
            screen.press(away)
            screen.release(ok)
        }
        assertEquals("a held OK was taken back", listOf("潮线", "长者"), screen.chosen)
    }

    /** The places of android/design, in pixels. */
    @Test
    fun theDisplayPageHasThePlacesOfTheDesign() {
        val screen = Screen().apply { open() }
        screen.choose(R.string.maintenance_display)
        fun near(left: Int, top: Int, width: Int, height: Int, view: View) {
            val place = screen.placeOf(view)
            val expected = listOf(left, top, width, height)
            val actual = listOf(place.left, place.top, place.width(), place.height())
            assertTrue("$expected, was $actual", expected.zip(actual).all { (a, b) -> kotlin.math.abs(a - b) <= 4 })
        }
        val tiles = screen.menu.buttons
        for (i in 0..3) near(128 + 232 * i, 266, 208, 191, tiles[i])
        for (i in 0..1) near(128 + 232 * i, 565, 208, 191, tiles[4 + i])
        near(128, 789, 592, 112, tiles[6])
        near(1112, 191, 712, 566, screen.words.getChildAt(0))
        near(1372, 344, 192, 192, screen.preview)
        // The next page has its usual shape again.
        screen.back()
        near(128, 190, 592, 104, screen.menu.buttons[0])
    }

    /** What the system answers to "who is the home screen?". */
    private fun homeIs(packageName: String) {
        val answer = ResolveInfo().apply {
            activityInfo = ActivityInfo().also {
                it.packageName = packageName
                it.name = "$packageName.Home"
            }
        }
        val question = Intent(Intent.ACTION_MAIN).addCategory(Intent.CATEGORY_HOME)
        @Suppress("DEPRECATION")
        shadowOf(app.packageManager).setResolveInfosForIntent(question, listOf(answer))
    }

    @Test
    fun theWayOutIsOfferedOnlyWhileAnotherAppIsTheHomeScreen() {
        val leave = app.getString(R.string.maintenance_leave)
        val screen = Screen().apply { open() }
        assertFalse("without an answer", leave in screen.labels)
        screen.back()
        homeIs("com.example.home")
        screen.open()
        assertEquals("asked again", leave, screen.labels.last())
        assertEquals(8, screen.labels.size)
        screen.walk()
        screen.choose(R.string.maintenance_diagnostics)
        homeIs(app.packageName)
        screen.back()
        assertFalse(leave in screen.labels)
    }

    @Test
    fun leavingEndsEverythingInGoodOrder() {
        homeIs("com.example.home")
        app.home = InetAddress.getLoopbackAddress()
        val screen = Screen().apply { open() }
        screen.choose(R.string.maintenance_home)
        assertTrue(app.homeSetup != null)
        screen.back()
        assertEquals(1, app.state.crashes.unfinishedStarts)
        screen.choose(R.string.maintenance_leave)
        assertTrue(screen.activity.isFinishing)
        assertFalse(screen.menu.isOpen)
        screen.controller.pause().stop().destroy()
        pass(1_000)
        assertNull("the phone page is closed", app.homeSetup)
        assertEquals(PlaybackStatus.Idle, app.controller.status)
        assertNull(app.controller.player)
        assertEquals("not a failed start", 0, app.state.crashes.unfinishedStarts)

        val again = Screen()
        assertEquals(PlaybackStatus.NeedsSetup, again.activity.controllerOrNull()?.status)
        assertFalse(again.activity.isFinishing || again.menu.isVisible)
        assertEquals(1, app.state.crashes.unfinishedStarts)
    }

    @Test
    fun leavingSafeModeKeepsItsCount() {
        homeIs("com.example.home")
        app.state.crashes.unfinishedStarts = 3
        val screen = Screen().apply { open() }
        screen.choose(R.string.maintenance_leave)
        screen.controller.pause().stop().destroy()
        assertEquals(3, app.state.crashes.unfinishedStarts)
    }

    @Test
    fun withoutAnimationsNothingIsOnItsWay() {
        val screen = Screen().apply { open() }
        screen.choose(R.string.maintenance_display)
        assertFalse(screen.preview.isRunning)
        for (button in screen.menu.buttons) assertEquals(if (button.isFocused) 1.03f else 1f, button.scaleX)
        assertEquals(1f, screen.page.alpha)
        screen.activity.closeMaintenance()
        assertFalse(screen.menu.isVisible)
        assertTrue(screen.menu.buttons == emptyList<MenuButton>())
    }
}
