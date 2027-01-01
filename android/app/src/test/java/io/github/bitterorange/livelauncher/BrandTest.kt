package io.github.bitterorange.livelauncher

import android.graphics.Bitmap
import android.graphics.Canvas
import android.graphics.Color
import android.graphics.Point
import android.graphics.Rect
import android.graphics.drawable.AdaptiveIconDrawable
import android.util.TypedValue
import kotlin.math.abs
import kotlin.math.hypot
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertTrue
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.annotation.Config
import org.robolectric.annotation.GraphicsMode

private const val BG = 0xFF141413.toInt()
private const val INK = 0xFFFAF9F5.toInt()
private const val ACCENT = 0xFFD97757.toInt()

/** The pictures the system shows for this app: icon, banner, start window and notification. */
@RunWith(RobolectricTestRunner::class)
@GraphicsMode(GraphicsMode.Mode.NATIVE)
@Config(qualifiers = "w960dp-h540dp-land-mdpi")
class BrandTest {
    private val app = RuntimeEnvironment.getApplication()

    @Test fun theBannerShowsTheMarkAndBothNames() {
        assertEquals(R.drawable.banner, app.applicationInfo.banner)
        val drawable = app.getDrawable(R.drawable.banner)!!
        assertEquals(Point(320, 180), Point(drawable.intrinsicWidth, drawable.intrinsicHeight))
        val banner = draw(R.drawable.banner, 320, 180)
        assertEquals(BG, banner.getPixel(4, 4))
        assertEquals(ACCENT, banner.getPixel(66, 70))
        assertEquals(INK, banner.getPixel(52, 112))
        assertTrue(banner.share(Rect(132, 56, 284, 94), 0xC0) > 0.15)
        assertTrue(banner.share(Rect(134, 106, 256, 124), 0x80) > 0.05)
        // The television may cut the edge.
        val inner = Rect(16, 50, 290, 130)
        assertTrue(banner.points().all { inner.contains(it.x, it.y) || banner.getPixel(it.x, it.y) == BG })
    }

    @Test fun theStartWindowShowsTheMarkWhereTheFirstFrameDoes() {
        val splash = draw(R.drawable.splash_mark, 288, 288)
        val mark = draw(R.drawable.figure_mark, 96, 96)
        val middle = Rect(96, 96, 192, 192)
        for (point in splash.points()) {
            val shown = splash.getPixel(point.x, point.y)
            val expected = if (middle.contains(point.x, point.y)) mark.getPixel(point.x - 96, point.y - 96) else Color.TRANSPARENT
            assertTrue("$point", abs(Color.alpha(shown) - Color.alpha(expected)) <= 2)
            if (Color.alpha(expected) == 255) assertEquals("$point", expected, shown)
        }
    }

    @Test fun theStartWindowHasTheColourOfTheFirstFrame() {
        val theme = app.resources.newTheme().apply { applyStyle(app.applicationInfo.theme, true) }
        fun value(attribute: Int) = TypedValue().also { assertTrue(theme.resolveAttribute(attribute, it, true)) }
        assertEquals(BG, value(android.R.attr.windowBackground).data)
        assertEquals(BG, value(android.R.attr.windowSplashScreenBackground).data)
        assertEquals(R.drawable.splash_mark, value(android.R.attr.windowSplashScreenAnimatedIcon).resourceId)
        assertEquals("icon_preferred", 1, value(android.R.attr.windowSplashScreenBehavior).data)
    }

    @Test fun noMaskCutsTheIcon() {
        assertNotNull((app.getDrawable(R.mipmap.ic_launcher) as AdaptiveIconDrawable).monochrome)
        val icon = draw(R.drawable.ic_launcher_foreground, 108, 108)
        val drawn = icon.points().filter { Color.alpha(icon.getPixel(it.x, it.y)) > 0 }
        assertTrue(drawn.isNotEmpty())
        assertTrue(drawn.all { hypot(it.x + 0.5 - 54, it.y + 0.5 - 54) <= 33 })
    }

    @Test fun theNotificationIconIsAWhiteSilhouette() {
        val icon = draw(R.drawable.ic_stat_mark, 24, 24)
        assertEquals(Color.WHITE, icon.getPixel(12, 8))
        val colours = icon.points().map { icon.getPixel(it.x, it.y) }.filter { Color.alpha(it) > 0 }
        assertTrue(colours.all { it or 0xFF000000.toInt() == Color.WHITE })
    }

    private fun draw(id: Int, width: Int, height: Int): Bitmap {
        val bitmap = Bitmap.createBitmap(width, height, Bitmap.Config.ARGB_8888)
        app.getDrawable(id)!!.apply { setBounds(0, 0, width, height) }.draw(Canvas(bitmap))
        return bitmap
    }

    private fun Bitmap.points() = (0 until height).flatMap { y -> (0 until width).map { x -> Point(x, y) } }

    /** The share of an area that is lighter than a grey. */
    private fun Bitmap.share(area: Rect, grey: Int): Double {
        val inside = points().filter { area.contains(it.x, it.y) }
        return inside.count { Color.green(getPixel(it.x, it.y)) > grey }.toDouble() / inside.size
    }
}
