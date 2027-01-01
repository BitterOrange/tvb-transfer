package io.github.bitterorange.livelauncher

import android.content.ComponentName
import android.content.Intent
import android.content.pm.PackageManager
import android.graphics.Color
import android.graphics.Rect
import android.graphics.drawable.BitmapDrawable
import android.os.Looper
import android.os.SystemClock
import android.view.KeyEvent
import android.view.View
import android.view.ViewGroup
import android.view.WindowManager
import android.widget.Button
import android.widget.ImageView
import android.widget.LinearLayout
import android.widget.TextView
import androidx.core.view.children
import com.google.zxing.BinaryBitmap
import com.google.zxing.DecodeHintType
import com.google.zxing.RGBLuminanceSource
import com.google.zxing.common.HybridBinarizer
import com.google.zxing.qrcode.QRCodeReader
import io.github.bitterorange.livelauncher.config.ProvisionProvider
import io.github.bitterorange.livelauncher.player.PlaybackStatus
import io.github.bitterorange.livelauncher.ui.figure.LoaderView
import java.time.Duration
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertSame
import org.junit.Assert.assertTrue
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.Robolectric
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.Shadows.shadowOf
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode

@RunWith(RobolectricTestRunner::class)
class MainActivityTest {
    private val app get() = RuntimeEnvironment.getApplication() as TestApp
    private val code = listOf(19, 19, 20, 20, 21, 22, 21, 22)

    private fun MainActivity.panelVisible() = findViewById<View>(R.id.maintenance).visibility == View.VISIBLE
    private fun MainActivity.title() = findViewById<TextView>(R.id.message_title).text.toString()
    private fun MainActivity.menu() =
        findViewById<LinearLayout>(R.id.maintenance_content).children.filterIsInstance<Button>().toList()
    private fun MainActivity.words() =
        findViewById<ViewGroup>(R.id.maintenance_text).texts().joinToString("\n") { it.text }
    private fun idle(seconds: Long) = shadowOf(Looper.getMainLooper()).idleFor(Duration.ofSeconds(seconds))

    private fun MainActivity.key(keyCode: Int, action: Int, downTime: Long = SystemClock.uptimeMillis()) =
        dispatchKeyEvent(KeyEvent(downTime, SystemClock.uptimeMillis(), action, keyCode, 0))

    private fun MainActivity.openHidden() {
        for (each in code) {
            key(each, KeyEvent.ACTION_DOWN)
            key(each, KeyEvent.ACTION_UP)
        }
        val downTime = SystemClock.uptimeMillis()
        key(KeyEvent.KEYCODE_DPAD_CENTER, KeyEvent.ACTION_DOWN, downTime)
        idle(3)
        key(KeyEvent.KEYCODE_DPAD_CENTER, KeyEvent.ACTION_UP, downTime)
    }

    /** A television with a picture of 1920 × 1080. */
    @Test
    @Config(qualifiers = "w960dp-h540dp-land-xhdpi")
    @GraphicsMode(GraphicsMode.Mode.NATIVE)
    fun showsTheBindingScreenByItselfAndLetsTheScreenSleep() = checkBindingScreen()

    @Test
    @Config(qualifiers = "w960dp-h540dp-land-xhdpi")
    @GraphicsMode(GraphicsMode.Mode.NATIVE)
    fun theBindingScreenHasRoomForLargeText() {
        RuntimeEnvironment.setFontScale(1.3f)
        checkBindingScreen()
    }

    private fun checkBindingScreen() {
        val activity = Robolectric.buildActivity(MainActivity::class.java).setup().get()
        idle(0)
        val binding = activity.findViewById<ViewGroup>(R.id.binding)
        assertTrue(binding.isShown)
        assertFalse(activity.findViewById<View>(R.id.message).isShown)
        val identity = app.deviceKey.identity()
        val code = activity.findViewById<TextView>(R.id.binding_code)
        assertEquals(identity.checkCode, code.text.toString().replace(" ", ""))
        val picture = binding.findViewById<ImageView>(R.id.binding_qr)
        assertEquals(app.origin.newBuilder().encodedPath("/bind").addQueryParameter("d", identity.id).build().toString(), read(picture))
        val flags = activity.window.attributes.flags
        assertEquals(0, flags and WindowManager.LayoutParams.FLAG_KEEP_SCREEN_ON)

        val drawable = picture.drawable as BitmapDrawable
        assertFalse("nothing between black and white", drawable.paint.isFilterBitmap)
        assertEquals(picture.width, drawable.bitmap.width)
        assertEquals(Rect(96, 260, 656, 820), Rect().also(picture::getGlobalVisibleRect))
        assertTrue(Regex("""\d{3} \d{3}""").matches(code.text))
        val texts = binding.texts()
        val places = (listOf<View>(picture) + texts).map { view -> Rect().also { assertTrue(view.getGlobalVisibleRect(it)) } }
        for ((i, a) in places.withIndex()) {
            assertTrue("inside the picture: $a", Rect(48, 27, 1872, 1053).contains(a))
            for (b in places.drop(i + 1)) assertFalse("$a overlaps $b", Rect.intersects(a, b))
        }
        assertEquals("title, label, code, help", 4, texts.size)
        for (text in texts) {
            assertFalse(text.layout.height > text.height)
            assertEquals("no line is broken", text.text.lines().size, text.lineCount)
        }
        val dot = Rect().also(activity.findViewById<View>(R.id.binding_dot)::getGlobalVisibleRect)
        assertEquals("below the last line of the title", places[1].left, dot.left)
        assertTrue(dot.top > places[1].top + texts[0].layout.getLineBaseline(1) + 8 && dot.bottom + 12 < places[3].top)
    }

    private fun ViewGroup.texts(): List<TextView> = children.toList().flatMap {
        (it as? ViewGroup)?.texts() ?: listOfNotNull(it as? TextView)
    }

    /** Reads the code as a phone would, from the picture on the screen. */
    private fun read(image: ImageView): String {
        val bitmap = (image.drawable as BitmapDrawable).bitmap
        val pixels = IntArray(bitmap.width * bitmap.height)
        bitmap.getPixels(pixels, 0, bitmap.width, 0, 0, bitmap.width, bitmap.height)
        assertEquals("a white margin", Color.WHITE, pixels[bitmap.width * 10 + 10])
        val source = RGBLuminanceSource(bitmap.width, bitmap.height, pixels)
        // Without the hint the search for the code fails for about one random key in 200.
        val hints = mapOf(DecodeHintType.PURE_BARCODE to true)
        return QRCodeReader().decode(BinaryBitmap(HybridBinarizer(source)), hints).text
    }

    @Test
    @Config(qualifiers = "w960dp-h540dp-land-xhdpi")
    @GraphicsMode(GraphicsMode.Mode.NATIVE)
    fun theBindingScreenFollowsTheChosenWording() {
        app.state.elderCopy = true
        RuntimeEnvironment.setFontScale(1.3f)
        checkBindingScreen()
        val activity = Robolectric.buildActivity(MainActivity::class.java).setup().get()
        idle(0)
        assertEquals(
            app.getString(R.string.binding_title_elder),
            activity.findViewById<TextView>(R.id.binding_title).text.toString(),
        )
    }

    @Test
    fun aTelevisionThatWasJustBoundSaysSo() {
        val activity = Robolectric.buildActivity(MainActivity::class.java).setup().get()
        idle(0)
        assertTrue(activity.findViewById<View>(R.id.binding).isShown)
        app.answer = 200
        app.body = """{"nonce":"x","token":"y","renew_after":1800,"expires_in":3600}"""
        // Looked at right then: the answer is no playlist, which soon replaces the sentence.
        for (i in 1..1_500) {
            if (!activity.findViewById<View>(R.id.binding).isShown) break
            shadowOf(Looper.getMainLooper()).idleFor(Duration.ofMillis(10))
        }
        assertFalse(activity.findViewById<View>(R.id.binding).isShown)
        assertEquals(app.getString(R.string.status_bound), activity.title())
    }

    @Test
    fun leavingStopsEverythingThatMoves() {
        app.animated = true
        app.state.bound = true
        app.answer = 200
        app.body = """{"nonce":"x"}"""
        app.pairs.error = java.security.UnrecoverableKeyException("busy") // So that it goes on starting.
        val controller = Robolectric.buildActivity(MainActivity::class.java).setup()
        val activity = controller.get()
        val loader = activity.findViewById<LoaderView>(R.id.prompt_loader)
        idle(3)
        assertTrue(loader.isShown && loader.isRunning)
        controller.pause().stop()
        assertFalse(activity.findViewById<View>(R.id.message).isShown)
        assertFalse(loader.isRunning)
        assertEquals("no old picture may greet the viewer", 1f, activity.findViewById<View>(R.id.prompt_scrim).alpha)
        controller.restart().start().resume()
        idle(3)
        assertTrue(loader.isShown && loader.isRunning)
    }

    @Test
    fun theBindingPageTellsHowThisTelevisionPlays() {
        val activity = Robolectric.buildActivity(MainActivity::class.java).setup().get()
        activity.openHidden()
        fun page(): String {
            activity.menu().single { it.text == app.getString(R.string.maintenance_binding) }.performClick()
            idle(0)
            val picture = activity.findViewById<LinearLayout>(R.id.maintenance_content).getChildAt(1)
            assertEquals(app.bindingCard()!!.url, read(picture as ImageView))
            return activity.words().also { activity.onBackPressedDispatcher.onBackPressed() }
        }
        val code = app.bindingCard()!!.checkCode
        assertTrue(page().run { contains("未绑定") && contains(code) && contains(app.origin.host) })
        app.keys.storeConfig(app.noBackupFilesDir, "https://tvb.example.com:8443/hls/live.m3u8", "viewer", "x")
        assertTrue(page().contains("使用旧密码播放"))
        app.state.passwordFails = true
        assertTrue("a refused password is no way to watch", page().contains("未绑定"))
        app.state.bound = true
        assertTrue(page().contains("状态：已绑定"))
        assertSame("made once", app.bindingCard(), app.bindingCard())
    }

    @Test
    fun thePageOfASuccessfulBindingClosesByItself() {
        app.answer = 500 // So that only this test changes the state.
        val activity = Robolectric.buildActivity(MainActivity::class.java).setup().get()
        activity.openHidden()
        activity.menu().single { it.text == app.getString(R.string.maintenance_binding) }.performClick()
        idle(70)
        assertTrue("it waits for the phone", activity.panelVisible())
        app.state.bound = true
        idle(4)
        assertTrue(activity.words().contains(app.getString(R.string.binding_done)))
        idle(50)
        assertTrue(activity.panelVisible())
        idle(12)
        assertFalse(activity.panelVisible())
    }

    @Test
    fun aKeystoreWithoutAnswerNeverHidesTheMenu() {
        app.pairs.error = java.security.UnrecoverableKeyException("busy")
        val activity = Robolectric.buildActivity(MainActivity::class.java).setup().get()
        idle(0)
        assertFalse("no screen without a code", activity.findViewById<View>(R.id.binding).isShown)
        assertEquals(app.getString(R.string.status_keystore), activity.title())
        activity.openHidden()
        activity.menu().single { it.text == app.getString(R.string.maintenance_binding) }.performClick()
        idle(0)
        assertTrue(activity.panelVisible())
        assertEquals(0, app.pairs.made)
    }

    @Test
    fun aSilentKeystoreAsksNobodyToBind() {
        app.state.bound = true
        app.answer = 200
        app.body = """{"nonce":"x"}"""
        app.pairs.error = java.security.UnrecoverableKeyException("busy")
        val activity = Robolectric.buildActivity(MainActivity::class.java).setup().get()
        idle(0)
        assertEquals(app.getString(R.string.status_starting), activity.title())
        idle(60)
        assertEquals(PlaybackStatus.KeystoreSilent, activity.controllerOrNull()?.status)
        assertEquals(app.getString(R.string.status_keystore), activity.title())
        assertTrue(activity.findViewById<View>(R.id.message).isShown)
        assertFalse(activity.findViewById<View>(R.id.binding).isShown)
        activity.key(KeyEvent.KEYCODE_DPAD_CENTER, KeyEvent.ACTION_DOWN)
        assertTrue("OK opens the menu", activity.panelVisible())
        activity.key(KeyEvent.KEYCODE_DPAD_CENTER, KeyEvent.ACTION_UP)
        activity.closeMaintenance()
        app.pairs.error = null
        app.answer = 404 // Now the server says that it does not know this device.
        idle(60)
        assertTrue(activity.findViewById<View>(R.id.binding).isShown)
        assertFalse(activity.findViewById<View>(R.id.message).isShown)
    }

    @Test
    fun theOpenBindingPageShowsThatThePhoneWasSuccessful() {
        app.answer = 500 // So that only this test changes the state.
        app.pairs.error = java.security.UnrecoverableKeyException("busy")
        val controller = Robolectric.buildActivity(MainActivity::class.java).setup()
        val activity = controller.get()
        activity.openHidden()
        activity.menu().single { it.text == app.getString(R.string.maintenance_binding) }.performClick()
        idle(0)
        val content = activity.findViewById<LinearLayout>(R.id.maintenance_content)
        val words = activity.findViewById<LinearLayout>(R.id.maintenance_text)
        fun shown() = listOf(content.getChildAt(1)) + words.children
        assertFalse("nobody knows", activity.words().contains("绑定"))
        assertFalse("the place of the code is empty", shown().first() is ImageView)
        app.pairs.error = null
        idle(4)
        assertTrue(activity.words().contains("未绑定"))
        assertTrue(shown().first() is ImageView)
        val before = shown()
        idle(10)
        assertEquals("nothing new, nothing drawn", before, shown())
        controller.pause()
        app.state.bound = true
        idle(10)
        assertEquals("not in the background", before, shown())
        controller.resume()
        idle(4)
        assertTrue(activity.words().contains(app.getString(R.string.binding_done)))
        assertEquals("title and two buttons, no code", 3, content.childCount)
        assertEquals(app.getString(R.string.maintenance_resume), activity.menu().first().text.toString())
        assertTrue(activity.menu().first().isFocused)
        activity.onBackPressedDispatcher.onBackPressed()
        val menu = content.children.toList()
        idle(10)
        assertEquals("the page was left", menu, content.children.toList())
    }

    @Test
    fun diagnosticsNameNoAddressAndNoDevice() {
        val activity = Robolectric.buildActivity(MainActivity::class.java).setup().get()
        idle(0)
        activity.openHidden()
        activity.menu().single { it.text == app.getString(R.string.maintenance_diagnostics) }.performClick()
        val text = activity.words()
        assertTrue(text.contains("未完成启动次数"))
        assertFalse(text.contains(app.origin.host))
        assertFalse(text.contains(app.deviceKey.identity().id))
        assertFalse(text.contains(app.deviceKey.identity().checkCode))
    }

    @Test
    fun backNeverLeaves() {
        val activity = Robolectric.buildActivity(MainActivity::class.java).setup().get()
        repeat(20) { activity.onBackPressedDispatcher.onBackPressed() }
        assertFalse(activity.isFinishing)
    }

    @Test
    fun ordinaryAndUnknownKeysDoNothing() {
        app.state.crashes.unfinishedStarts = 3 // Without a binding OK would open the menu.
        val activity = Robolectric.buildActivity(MainActivity::class.java).setup().get()
        val volume = setOf(24, 25, 164)
        for (keyCode in 1..KeyEvent.getMaxKeyCode()) {
            if (keyCode in volume || keyCode in setOf(4, 26, 223, 224)) continue
            assertTrue(KeyEvent.keyCodeToString(keyCode), activity.key(keyCode, KeyEvent.ACTION_DOWN))
            assertTrue(activity.key(keyCode, KeyEvent.ACTION_UP))
        }
        idle(5)
        assertFalse(activity.panelVisible())
        assertFalse(activity.isFinishing)
        assertNull(shadowOf(activity).nextStartedActivity)
    }

    @Test
    fun hiddenEntryOpensSettingsAndHomeReturns() {
        val controller = Robolectric.buildActivity(MainActivity::class.java).setup()
        val activity = controller.get()
        activity.openHidden()
        assertTrue(activity.panelVisible())
        activity.menu().single { it.text == app.getString(R.string.maintenance_settings) }.performClick()
        assertEquals("android.settings.SETTINGS", shadowOf(activity).nextStartedActivity.action)
        controller.newIntent(Intent(Intent.ACTION_MAIN).addCategory(Intent.CATEGORY_HOME))
        assertFalse(activity.panelVisible())
        assertFalse(activity.isFinishing)
    }

    @Test
    fun okOpensTheMenuWhileNothingIsSetUp() {
        val activity = Robolectric.buildActivity(MainActivity::class.java).setup().get()
        idle(0)
        val downTime = SystemClock.uptimeMillis()
        activity.key(KeyEvent.KEYCODE_DPAD_CENTER, KeyEvent.ACTION_DOWN, downTime)
        assertTrue(activity.panelVisible())
        activity.key(KeyEvent.KEYCODE_DPAD_CENTER, KeyEvent.ACTION_UP, downTime)
        assertTrue("the same press must not choose the first entry", activity.panelVisible())
    }

    @Test
    fun releasingOkEarlyDoesNotOpenIt() {
        app.state.crashes.unfinishedStarts = 3
        val activity = Robolectric.buildActivity(MainActivity::class.java).setup().get()
        for (each in code) activity.key(each, KeyEvent.ACTION_DOWN)
        activity.key(KeyEvent.KEYCODE_DPAD_CENTER, KeyEvent.ACTION_DOWN)
        idle(2)
        activity.key(KeyEvent.KEYCODE_DPAD_CENTER, KeyEvent.ACTION_UP)
        idle(5)
        assertFalse(activity.panelVisible())
    }

    @Test
    fun pagesCloseWhenIdleAndBackReturnsToTheMenu() {
        val activity = Robolectric.buildActivity(MainActivity::class.java).setup().get()
        activity.openHidden()
        for (page in listOf(R.string.maintenance_audio, R.string.maintenance_diagnostics, R.string.maintenance_binding)) {
            activity.menu().single { it.text == app.getString(page) }.performClick()
            activity.onBackPressedDispatcher.onBackPressed()
            assertTrue(activity.menu().any { it.text == app.getString(R.string.maintenance_resume) })
        }
        activity.menu().single { it.text == app.getString(R.string.maintenance_binding) }.performClick()
        idle(9 * 60)
        assertTrue("finding a phone takes time", activity.panelVisible())
        idle(2 * 60)
        assertFalse(activity.panelVisible())
        activity.openHidden()
        idle(61)
        assertFalse(activity.panelVisible())
    }

    @Test
    fun safeModeStartsNoPlayerButKeepsTheHiddenEntry() {
        app.state.crashes.unfinishedStarts = 3
        val activity = Robolectric.buildActivity(MainActivity::class.java).setup().get()
        assertEquals(app.getString(R.string.status_safe_mode), activity.title())
        assertNull(activity.controllerOrNull())
        activity.openHidden()
        assertTrue(activity.panelVisible())
        activity.menu().single { it.text == app.getString(R.string.maintenance_diagnostics) }.performClick()
        assertNull(activity.controllerOrNull())
        idle(61) // The page closes itself.
        assertFalse(activity.panelVisible())
        idle(59)
        assertNull(activity.controllerOrNull())
        idle(2)
        assertEquals("the automatic retry counts as a start", 4, app.state.crashes.unfinishedStarts)
        idle(0)
        assertEquals(PlaybackStatus.NeedsSetup, activity.controllerOrNull()?.status)
    }

    @Test
    fun homeDoesNotPostponeTheSafeModeRetry() {
        app.state.crashes.unfinishedStarts = 3
        val controller = Robolectric.buildActivity(MainActivity::class.java).setup()
        repeat(6) {
            controller.newIntent(Intent(Intent.ACTION_MAIN).addCategory(Intent.CATEGORY_HOME))
            idle(11)
        }
        assertTrue(controller.get().controllerOrNull() != null)
    }

    @Test
    fun survivingWithoutPlaybackIsNotACrash() {
        Robolectric.buildActivity(MainActivity::class.java).setup()
        idle(89)
        assertEquals(1, app.state.crashes.unfinishedStarts)
        idle(2)
        assertEquals(0, app.state.crashes.unfinishedStarts)
    }

    @Test
    fun aPageLeftOpenIsGoneAfterStandby() {
        val controller = Robolectric.buildActivity(MainActivity::class.java).setup()
        controller.get().openHidden()
        controller.pause().stop()
        idle(30)
        controller.restart().start().resume()
        assertTrue("a short visit to the settings", controller.get().panelVisible())
        controller.pause().stop()
        idle(3600)
        controller.restart().start().resume()
        assertFalse(controller.get().panelVisible())
    }

    @Test
    fun recreationKeepsTheNewActivity() {
        val controller = Robolectric.buildActivity(MainActivity::class.java).setup()
        val old = controller.get()
        controller.recreate()
        assertFalse(old.isFinishing)
        assertFalse(controller.get().isFinishing)
    }

    @Test
    fun leavingInGoodOrderIsNotAFailedStart() {
        val controller = Robolectric.buildActivity(MainActivity::class.java).setup()
        assertEquals(1, app.state.crashes.unfinishedStarts)
        controller.pause().stop()
        assertEquals(0, app.state.crashes.unfinishedStarts)
        controller.restart().start().resume()
        assertEquals(1, app.state.crashes.unfinishedStarts)
    }

    @Test
    fun aSecondInstanceReplacesTheFirst() {
        val first = Robolectric.buildActivity(MainActivity::class.java).setup()
        val second = Robolectric.buildActivity(MainActivity::class.java).setup()
        assertTrue(first.get().isFinishing)
        first.pause().stop().destroy()
        assertFalse(second.get().isFinishing)
        assertEquals(PlaybackStatus.NeedsSetup, app.controller.status)
        assertEquals("the visible instance is still running", 1, app.state.crashes.unfinishedStarts)
    }

    @Test
    fun manifestProtectsProvisioning() {
        val manager = app.packageManager
        val provider = manager.getProviderInfo(ComponentName(app, ProvisionProvider::class.java), 0)
        assertEquals("android.permission.DUMP", provider.readPermission)
        assertEquals("android.permission.DUMP", provider.writePermission)
        val home = Intent(Intent.ACTION_MAIN).addCategory(Intent.CATEGORY_HOME).setPackage(app.packageName)
        val candidates = manager.queryIntentActivities(home, PackageManager.MATCH_DEFAULT_ONLY).size
        val data = manager.getApplicationInfo(app.packageName, PackageManager.GET_META_DATA).metaData
        assertEquals(BuildConfig.ORIGIN, data.getString("io.github.bitterorange.livelauncher.ORIGIN"))
        assertEquals("only release builds are a home screen", if (BuildConfig.DEBUG) 0 else 1, candidates)
    }
}
