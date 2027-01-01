package io.github.bitterorange.livelauncher.ui

import android.graphics.Bitmap
import android.os.Handler
import android.os.Looper
import android.view.Gravity
import android.view.PixelCopy
import android.view.SurfaceView
import android.view.View
import android.widget.FrameLayout
import android.widget.ImageView
import androidx.annotation.OptIn
import androidx.media3.common.Player
import androidx.media3.common.VideoSize
import androidx.media3.common.util.UnstableApi
import androidx.media3.exoplayer.ExoPlayer
import androidx.media3.exoplayer.analytics.AnalyticsListener
import io.github.bitterorange.livelauncher.ui.figure.Easing

/**
 * Blends from one resolution to the next. While the player replaces its decoder,
 * a copy of the last picture covers the video. It fades away as soon as the new
 * decoder shows something.
 */
@OptIn(UnstableApi::class)
class QualityFade(
    private val parent: FrameLayout,
    private val video: () -> View?,
    /** Passes on the current picture of the view, or null. */
    private val copy: (View, (Bitmap?) -> Unit) -> Unit = ::copySurface,
) {
    private val handler = Handler(Looper.getMainLooper())
    private var player: ExoPlayer? = null
    private var cover: ImageView? = null

    /** Outdates copies that arrive when the new picture is already on screen. */
    private var change = 0

    private val giveUp = Runnable(::fade)
    private val fadeOut = Runnable {
        val view = cover ?: return@Runnable
        view.animate().alpha(0f).setDuration(FADE_MS).setInterpolator(Easing.MOVE)
            .withEndAction { if (cover === view) clear() }
    }

    private val listener = object : AnalyticsListener {
        override fun onVideoDecoderReleased(eventTime: AnalyticsListener.EventTime, decoderName: String) {
            // Also called when playback ends or fails; then nothing follows soon.
            if (player?.let { it.playWhenReady && it.playbackState == Player.STATE_READY } == true) hold()
        }

        override fun onVideoSizeChanged(eventTime: AnalyticsListener.EventTime, videoSize: VideoSize) = fade()
    }

    fun attach(next: ExoPlayer?) {
        if (player === next) return
        player?.removeAnalyticsListener(listener)
        clear()
        player = next
        next?.addAnalyticsListener(listener)
    }

    internal fun hold() {
        clear()
        val source = video() ?: return
        val expected = change
        copy(source) { picture ->
            if (picture != null && change == expected) show(source, picture)
        }
    }

    internal fun fade() {
        change++
        if (cover == null) return
        handler.removeCallbacks(giveUp)
        handler.removeCallbacks(fadeOut)
        // The picture is reported shortly before it is on screen.
        handler.postDelayed(fadeOut, SETTLE_MS)
    }

    private fun show(source: View, picture: Bitmap) {
        val view = ImageView(parent.context)
        view.scaleType = ImageView.ScaleType.FIT_XY
        view.setImageBitmap(picture)
        parent.addView(view, FrameLayout.LayoutParams(source.width, source.height, Gravity.CENTER))
        cover = view
        handler.postDelayed(giveUp, LIMIT_MS)
    }

    private fun clear() {
        change++
        handler.removeCallbacksAndMessages(null)
        val view = cover ?: return
        cover = null
        view.animate().cancel()
        parent.removeView(view)
    }

    internal companion object {
        const val FADE_MS = 300L
        const val SETTLE_MS = 60L

        /** A still picture must never hide a running video for longer. */
        const val LIMIT_MS = 2_000L
    }
}

private fun copySurface(view: View, done: (Bitmap?) -> Unit) {
    if (view !is SurfaceView || view.width <= 0 || view.height <= 0 || !view.holder.surface.isValid) return done(null)
    val picture = Bitmap.createBitmap(view.width, view.height, Bitmap.Config.ARGB_8888)
    try {
        PixelCopy.request(
            view,
            picture,
            { result -> done(picture.takeIf { result == PixelCopy.SUCCESS }) },
            Handler(Looper.getMainLooper()),
        )
    } catch (_: IllegalArgumentException) {
        done(null) // The surface went away in the meantime.
    }
}
