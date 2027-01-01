package io.github.bitterorange.livelauncher.ui

import android.view.View
import android.widget.ImageView
import android.widget.TextView
import androidx.core.graphics.drawable.toDrawable
import io.github.bitterorange.livelauncher.R
import io.github.bitterorange.livelauncher.ui.figure.DotView

/** Asks for somebody with a phone to bind this television. Opaque, and still except for one dot. */
class BindingScreen(
    private val layer: View,
    private val copy: Copy,
    private val animationsEnabled: () -> Boolean,
) {
    private val title: TextView = layer.findViewById(R.id.binding_title)
    private val code: TextView = layer.findViewById(R.id.binding_code)
    private val picture: ImageView = layer.findViewById(R.id.binding_qr)
    private val dot: DotView = layer.findViewById(R.id.binding_dot)
    private var visible = false

    init {
        dot.animationsEnabled = animationsEnabled
    }

    /** Called before [show], so that no half of the screen is ever empty. */
    fun fill(card: BindingCard) {
        code.text = card.checkCode
        // Every pixel stays black or white.
        picture.setImageDrawable(card.code.toDrawable(layer.resources).apply { isFilterBitmap = false })
        picture.contentDescription = card.url
    }

    fun show(next: Boolean, cut: Boolean) {
        // Also while the screen stays: the wording can be changed in the menu above it.
        if (next) title.text = copy.text(R.string.binding_title)
        if (next == visible && !cut) return
        visible = next
        val animated = animationsEnabled() && !cut
        if (next) {
            dot.breathing = true
            layer.fade(1f, Motion.BINDING_IN, animated)
        } else {
            layer.fade(0f, Motion.BINDING_OUT, animated, ::clear)
        }
    }

    private fun clear() {
        layer.visibility = View.GONE
        dot.breathing = false
        code.text = ""
        picture.setImageDrawable(null)
    }
}
