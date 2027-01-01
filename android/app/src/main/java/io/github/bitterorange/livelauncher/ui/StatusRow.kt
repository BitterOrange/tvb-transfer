package io.github.bitterorange.livelauncher.ui

import android.annotation.SuppressLint
import android.content.Context
import android.view.Gravity
import android.widget.LinearLayout
import android.widget.TextView
import androidx.core.view.isVisible
import io.github.bitterorange.livelauncher.R
import io.github.bitterorange.livelauncher.ui.figure.MiniLoaderView
import kotlin.math.roundToInt

/** What is going on, with a small turning arc while it is not finished. */
@SuppressLint("ViewConstructor")
class StatusRow(context: Context, animationsEnabled: () -> Boolean) : LinearLayout(context) {
    private val loader = MiniLoaderView(context)
    private val line = TextView(context, null, 0, R.style.Words_Body)

    init {
        loader.animationsEnabled = animationsEnabled
        isBaselineAligned = false
        gravity = Gravity.TOP
        setPadding(0, dp(8), 0, 0)
        addView(loader, LayoutParams(dp(24), dp(24)).apply { setMargins(0, dp(4), dp(10), 0) })
        addView(line, LayoutParams(0, LayoutParams.WRAP_CONTENT, 1f))
    }

    fun show(text: String, busy: Boolean) {
        loader.isVisible = busy
        if (!line.text.contentEquals(text)) line.text = text
    }

    private fun dp(value: Int) = (value * resources.displayMetrics.density).roundToInt()
}
