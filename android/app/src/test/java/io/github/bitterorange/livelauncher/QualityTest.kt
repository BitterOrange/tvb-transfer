package io.github.bitterorange.livelauncher

import android.app.Activity
import android.graphics.Bitmap
import android.os.Looper
import android.view.View
import android.widget.FrameLayout
import androidx.annotation.OptIn
import androidx.media3.common.Format
import androidx.media3.common.util.UnstableApi
import androidx.media3.exoplayer.DecoderReuseEvaluation
import io.github.bitterorange.livelauncher.player.StallWatch
import io.github.bitterorange.livelauncher.player.keepSize
import io.github.bitterorange.livelauncher.ui.QualityFade
import java.util.concurrent.TimeUnit
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertSame
import org.junit.Assert.assertTrue
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.Robolectric
import org.robolectric.RobolectricTestRunner
import org.robolectric.Shadows.shadowOf

@OptIn(UnstableApi::class)
@RunWith(RobolectricTestRunner::class)
class QualityTest {
    // Animations run only in views that are part of a window.
    private val activity = Robolectric.buildActivity(Activity::class.java).setup().get()
    private val parent = FrameLayout(activity).also(activity::setContentView)
    private val picture = Bitmap.createBitmap(16, 9, Bitmap.Config.ARGB_8888)
    private var deliver: (Bitmap?) -> Unit = {}
    private val fade = QualityFade(parent, { View(parent.context) }, { _, done -> deliver = done })

    private fun pass(ms: Long) = shadowOf(Looper.getMainLooper()).idleFor(ms, TimeUnit.MILLISECONDS)

    private fun evaluate(newWidth: Int, newHeight: Int): DecoderReuseEvaluation {
        val old = Format.Builder().setWidth(1920).setHeight(1080).build()
        val new = Format.Builder().setWidth(newWidth).setHeight(newHeight).build()
        val reuse = DecoderReuseEvaluation.REUSE_RESULT_YES_WITHOUT_RECONFIGURATION
        return DecoderReuseEvaluation("decoder", old, new, reuse, 0)
    }

    @Test
    fun anotherResolutionNeedsAnotherDecoder() {
        assertEquals(DecoderReuseEvaluation.REUSE_RESULT_NO, keepSize(evaluate(1280, 720)).result)
        val same = evaluate(1920, 1080)
        assertSame(same, keepSize(same))
    }

    @Test
    fun onlyAnotherStallOfATooHighQualityStartsAnew() {
        var time = 5_000L
        val watch = StallWatch { time }
        fun stall(playing: Int, network: Long) = watch.onStall(playing, 400_000, network)
        assertFalse("may happen once", stall(4_500_000, 2_000_000))
        time += 30_000
        assertFalse("fast enough", stall(4_500_000, 9_000_000))
        time += 30_000
        assertFalse("already the lowest", stall(400_000, 100_000))
        time += 100_000
        assertFalse("long ago", stall(4_500_000, 2_000_000))
        time += 40_000
        assertTrue(stall(4_500_000, 2_000_000))
        time += 10_000
        assertFalse("counts from the start again", stall(4_500_000, 2_000_000))
    }

    @Test
    fun oldPictureStaysUntilTheNewOneAndFades() {
        fade.hold()
        deliver(picture)
        pass(1_000)
        assertEquals(1, parent.childCount)
        assertEquals(1f, parent.getChildAt(0).alpha)
        fade.fade()
        pass(QualityFade.SETTLE_MS + QualityFade.FADE_MS + 200)
        assertEquals(0, parent.childCount)
    }

    @Test
    fun lateCopyIsNotShown() {
        fade.hold()
        fade.fade()
        deliver(picture)
        assertEquals(0, parent.childCount)
    }

    @Test
    fun failedCopyShowsNothing() {
        fade.hold()
        deliver(null)
        assertEquals(0, parent.childCount)
    }

    @Test
    fun oldPictureNeverStays() {
        fade.hold()
        deliver(picture)
        pass(QualityFade.LIMIT_MS + QualityFade.SETTLE_MS + QualityFade.FADE_MS + 200)
        assertEquals(0, parent.childCount)
    }

    @Test
    fun leavingRemovesThePicture() {
        fade.hold()
        deliver(picture)
        fade.hold()
        assertEquals(0, parent.childCount)
    }
}
