package io.github.bitterorange.livelauncher.player

import android.content.Context
import android.os.Handler
import androidx.annotation.OptIn
import androidx.media3.common.Format
import androidx.media3.common.util.UnstableApi
import androidx.media3.exoplayer.DecoderReuseEvaluation
import androidx.media3.exoplayer.DefaultRenderersFactory
import androidx.media3.exoplayer.Renderer
import androidx.media3.exoplayer.mediacodec.MediaCodecInfo
import androidx.media3.exoplayer.mediacodec.MediaCodecSelector
import androidx.media3.exoplayer.video.MediaCodecVideoRenderer
import androidx.media3.exoplayer.video.VideoRendererEventListener

/**
 * Gives every resolution its own decoder. Some decoders claim that they can
 * change the size while running, but then draw the smaller picture into a corner
 * of the old one.
 */
@OptIn(UnstableApi::class)
class VideoRenderers(context: Context) : DefaultRenderersFactory(context) {
    override fun buildVideoRenderers(
        context: Context,
        extensionRendererMode: Int,
        mediaCodecSelector: MediaCodecSelector,
        enableDecoderFallback: Boolean,
        eventHandler: Handler,
        eventListener: VideoRendererEventListener,
        allowedVideoJoiningTimeMs: Long,
        out: ArrayList<Renderer>,
    ) {
        out += FixedSizeRenderer(
            MediaCodecVideoRenderer.Builder(context)
                .setCodecAdapterFactory(codecAdapterFactory)
                .setMediaCodecSelector(mediaCodecSelector)
                .setAllowedJoiningTimeMs(allowedVideoJoiningTimeMs)
                .setEnableDecoderFallback(enableDecoderFallback)
                .setEventHandler(eventHandler)
                .setEventListener(eventListener)
                .setMaxDroppedFramesToNotify(MAX_DROPPED_VIDEO_FRAME_COUNT_TO_NOTIFY),
        )
    }

    private class FixedSizeRenderer(builder: Builder) : MediaCodecVideoRenderer(builder) {
        override fun canReuseCodec(
            codecInfo: MediaCodecInfo,
            oldFormat: Format,
            newFormat: Format,
            isAdaptiveFormatChange: Boolean,
        ) = keepSize(super.canReuseCodec(codecInfo, oldFormat, newFormat, isAdaptiveFormatChange))

        /** Without the other formats, the decoder is not prepared for larger pictures. */
        override fun getCodecMaxValues(codecInfo: MediaCodecInfo, format: Format, streamFormats: Array<Format>) =
            super.getCodecMaxValues(codecInfo, format, arrayOf(format))
    }
}

/** Refuses to reuse a decoder for another resolution. */
@OptIn(UnstableApi::class)
internal fun keepSize(evaluation: DecoderReuseEvaluation): DecoderReuseEvaluation {
    val old = evaluation.oldFormat
    val new = evaluation.newFormat
    if (old.width == new.width && old.height == new.height) return evaluation
    return DecoderReuseEvaluation(
        evaluation.decoderName,
        old,
        new,
        DecoderReuseEvaluation.REUSE_RESULT_NO,
        evaluation.discardReasons or DecoderReuseEvaluation.DISCARD_REASON_VIDEO_RESOLUTION_CHANGED,
    )
}
