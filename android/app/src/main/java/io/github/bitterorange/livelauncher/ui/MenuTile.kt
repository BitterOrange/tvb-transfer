package io.github.bitterorange.livelauncher.ui

import android.annotation.SuppressLint
import android.content.Context
import android.graphics.Canvas
import android.graphics.Paint
import android.graphics.Path
import android.view.Gravity
import androidx.core.graphics.ColorUtils
import androidx.core.graphics.PathParser
import androidx.core.graphics.withTranslation
import io.github.bitterorange.livelauncher.R
import kotlin.math.roundToInt

/** A part of an icon in the units of android/design. Filled if [stroke] is 0. */
class IconPart(data: String, val stroke: Float = 0f, val alpha: Float = 1f, val isMoon: Boolean = false) {
    val path: Path = PathParser.createPathFromPathData(data)
}

/** The icons of the options, 44 units wide. All but the moon has the colour of the text below. */
enum class TileIcon(vararg val parts: IconPart) {
    ORBIT(
        IconPart("M22 8a14 14 0 1 1 0 28a14 14 0 1 1 0-28", 2.5f, .34f),
        IconPart("M8 22a14 14 0 0 1 14-14", 3.5f),
        IconPart("M22 4a4 4 0 1 1 0 8a4 4 0 1 1 0-8", isMoon = true),
    ),
    TIDE(
        IconPart("M22 7.5a5.5 5.5 0 1 1 0 11a5.5 5.5 0 1 1 0-11", isMoon = true),
        IconPart("M4 31c4.5-3.5 7.5-3.5 12 0s7.5 3.5 12 0s7.5-3.5 12 0", 3.5f),
    ),
    PHASE(
        IconPart("M22 7a12 12 0 1 1 0 24a12 12 0 1 1 0-24", 2.5f, .34f),
        IconPart("M22 7C28.63 7 34 12.37 34 19C34 25.63 28.63 31 22 31C25.32 31 28 25.63 28 19C28 12.37 25.32 7 22 7Z"),
        IconPart("M9 38h26", 3f),
    ),
    RANDOM(
        IconPart("M7 14h5c8 0 10 16 18 16h7", 3f),
        IconPart("M7 30h5c8 0 10-16 18-16h7", 3f),
        IconPart("M33 10l4 4l-4 4M33 26l4 4l-4 4", 3f),
    ),
    DEFAULT(IconPart("M9 13h26M9 22h26M9 31h15", 3.5f)),
    ELDER(
        IconPart("M13.5 18a7 7 0 1 1 0 14a7 7 0 1 1 0-14M30.5 18a7 7 0 1 1 0 14a7 7 0 1 1 0-14", 3f),
        IconPart("M20 23.2c1.2-1.4 2.8-1.4 4 0", 3f),
        IconPart("M6.8 23l-1.8-9M37.2 23l1.8-9", 3f),
    ),
}

/** One of the options of a row: an icon with its name below, and a check mark on the one in use. */
@SuppressLint("ViewConstructor")
class MenuTile(context: Context, animationsEnabled: () -> Boolean, private val icon: TileIcon) :
    MenuButton(context, animationsEnabled) {

    private val moon = context.getColor(R.color.accent)
    private val paint = Paint(Paint.ANTI_ALIAS_FLAG).apply {
        strokeCap = Paint.Cap.ROUND
        strokeJoin = Paint.Join.ROUND
    }

    init {
        gravity = Gravity.CENTER_HORIZONTAL or Gravity.TOP
        maxLines = 1
        pad(8, 9 + ICON + 2, 7)
    }

    override fun onDraw(canvas: Canvas) {
        super.onDraw(canvas)
        val dp = density // A canvas has its own.
        canvas.withTranslation((width - ICON * dp) / 2, 9 * dp) {
            scale(dp, dp)
            icon.parts.forEach { draw(it) }
        }
        if (!chosen) return
        canvas.withTranslation(width - 22 * dp, 8 * dp) {
            scale(dp, dp)
            draw(CHECK)
        }
    }

    private fun Canvas.draw(part: IconPart) {
        val ink = if (part.isMoon) moon else currentTextColor
        paint.color = ColorUtils.setAlphaComponent(ink, (255 * part.alpha).roundToInt())
        paint.style = if (part.stroke > 0) Paint.Style.STROKE else Paint.Style.FILL
        paint.strokeWidth = part.stroke
        drawPath(part.path, paint)
    }

    private companion object {
        const val ICON = 44
        val CHECK = IconPart("M2.5 7.5l3 3l6-6.5", 2.5f)
    }
}
