package io.github.bitterorange.livelauncher

import android.content.ComponentName
import android.content.Intent
import android.content.pm.PackageManager
import android.os.Looper
import android.os.SystemClock
import android.view.KeyEvent
import android.view.View
import android.view.WindowManager
import android.widget.Button
import android.widget.LinearLayout
import android.widget.TextView
import androidx.core.view.children
import io.github.bitterorange.livelauncher.config.ProvisionProvider
import io.github.bitterorange.livelauncher.player.PlaybackStatus
import java.time.Duration
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.Robolectric
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.Shadows.shadowOf

@RunWith(RobolectricTestRunner::class)
class MainActivityTest {
    private val app get() = RuntimeEnvironment.getApplication() as TestApp
    private val code = listOf(19, 19, 20, 20, 21, 22, 21, 22)

    private fun MainActivity.panelVisible() = findViewById<View>(R.id.maintenance).visibility == View.VISIBLE
    private fun MainActivity.title() = findViewById<TextView>(R.id.message_title).text.toString()
    private fun MainActivity.menu() =
        findViewById<LinearLayout>(R.id.maintenance_content).children.filterIsInstance<Button>().toList()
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

    @Test
    fun asksForSetupWithoutConfigurationAndLetsTheScreenSleep() {
        val activity = Robolectric.buildActivity(MainActivity::class.java).setup().get()
        idle(0)
        assertEquals(app.getString(R.string.status_needs_setup), activity.title())
        val flags = activity.window.attributes.flags
        assertEquals(0, flags and WindowManager.LayoutParams.FLAG_KEEP_SCREEN_ON)
    }

    @Test
    fun backNeverLeaves() {
        val activity = Robolectric.buildActivity(MainActivity::class.java).setup().get()
        repeat(20) { activity.onBackPressedDispatcher.onBackPressed() }
        assertFalse(activity.isFinishing)
    }

    @Test
    fun ordinaryAndUnknownKeysDoNothing() {
        app.state.crashes.unfinishedStarts = 3 // Without a configuration OK would open the menu.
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
        for (page in listOf(R.string.maintenance_audio, R.string.maintenance_diagnostics, R.string.maintenance_server)) {
            activity.menu().single { it.text == app.getString(page) }.performClick()
            activity.onBackPressedDispatcher.onBackPressed()
            assertTrue(activity.menu().any { it.text == app.getString(R.string.maintenance_resume) })
        }
        activity.menu().single { it.text == app.getString(R.string.maintenance_server) }.performClick()
        idle(9 * 60)
        assertTrue("typing a password takes time", activity.panelVisible())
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
        assertEquals("only release builds are a home screen", if (BuildConfig.DEBUG) 0 else 1, candidates)
    }
}
