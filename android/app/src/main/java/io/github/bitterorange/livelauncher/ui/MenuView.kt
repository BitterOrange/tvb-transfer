package io.github.bitterorange.livelauncher.ui

import android.animation.ObjectAnimator
import android.animation.ValueAnimator
import android.content.Context
import android.graphics.Rect
import android.util.AttributeSet
import android.view.KeyEvent
import android.view.View
import android.widget.LinearLayout
import android.widget.ScrollView
import android.widget.TextView
import androidx.core.view.children
import io.github.bitterorange.livelauncher.R
import kotlin.math.max
import kotlin.math.roundToInt

/**
 * The frame of the maintenance pages: title, picture and buttons on the left,
 * text on the right. Both scroll together, by the rules of this class alone. It
 * can be used from the moment it opens, whatever still moves.
 */
class MenuView(context: Context, attrs: AttributeSet?) : ScrollView(context, attrs) {
    var animationsEnabled: () -> Boolean = ValueAnimator::areAnimatorsEnabled

    private lateinit var page: LinearLayout
    private lateinit var column: LinearLayout

    /** The right column. */
    lateinit var words: LinearLayout
        private set
    private var picture: View? = null
    private var gap = 0
    private var buttonHeight = 0

    private var scrolling: ObjectAnimator? = null
    private var scrollTarget = 0

    /** Until the page has its size, nobody knows where its buttons are. */
    private var placed = false

    /** False as soon as the menu starts to fade away: its buttons then do nothing more. */
    var isOpen = false
        private set

    val buttons: List<MenuButton> get() = column.children.filterIsInstance<MenuButton>().toList()

    override fun onFinishInflate() {
        super.onFinishInflate()
        page = findViewById(R.id.maintenance_page)
        column = findViewById(R.id.maintenance_content)
        words = findViewById(R.id.maintenance_text)
    }

    fun open() {
        isOpen = true
        fade(1f, Motion.MENU_OPEN, animationsEnabled())
    }

    fun close(animated: Boolean) {
        isOpen = false
        fade(0f, Motion.MENU_CLOSE, animated && animationsEnabled()) {
            visibility = GONE
            clear()
        }
    }

    private fun clear() {
        scrolling?.cancel()
        column.removeAllViews()
        words.removeAllViews()
        picture = null
        placed = false
        scrollTo(0, 0)
    }

    /** Starts an empty page. [dense]: for seven buttons, which then just fit on the screen. */
    fun turnTo(title: Int, animated: Boolean, dense: Boolean) {
        clear()
        gap = dp(if (dense) 8 else 10)
        buttonHeight = dp(if (dense) 52 else 56)
        val heading = TextView(context, null, 0, R.style.Words_Heading)
        heading.setText(title)
        column.addView(heading, rows(below = dp(14)))
        val fades = animated && animationsEnabled()
        if (fades) page.alpha = .3f
        page.fade(1f, Motion.MENU_PAGE, fades)
    }

    /** Below the title, in the place of the picture before. */
    fun setPicture(view: View) {
        picture?.let(column::removeView)
        picture = view
        column.addView(view, 1, LinearLayout.LayoutParams(dp(200), dp(200)).apply { bottomMargin = dp(14) })
    }

    fun addButton(text: String, action: () -> Unit): MenuButton {
        val button = MenuButton(context, animationsEnabled)
        button.text = text
        button.minHeight = buttonHeight
        button.setOnClickListener { if (isOpen) action() }
        button.setOnFocusChangeListener { _, focused -> if (focused && placed) reveal(button, animationsEnabled()) }
        column.addView(button, rows(above = if (buttons.isEmpty()) 0 else gap))
        return button
    }

    /** UP and DOWN move the focus. At the ends they scroll, which is how a long text is read. */
    fun onArrow(keyCode: Int) {
        val all = buttons
        val at = all.indexOfFirst { it.isFocused }
        // Another key takes back an OK that is still held down.
        all.getOrNull(at)?.isPressed = false
        val step = when (keyCode) {
            KeyEvent.KEYCODE_DPAD_UP -> -1
            KeyEvent.KEYCODE_DPAD_DOWN -> 1
            else -> return
        }
        val next = all.getOrNull(at + step)
        if (next != null) next.requestFocus() else scrollBy(step * dp(160))
    }

    private fun scrollBy(distance: Int) = scroll(aim() + distance, animationsEnabled())

    /** The title belongs to the first button. All others keep a distance from the edges. */
    private fun reveal(button: View, animated: Boolean) {
        val top = column.top + button.top
        val edge = dp(32)
        val low = top + button.height + edge - height
        val high = top - edge
        val aim = aim()
        scroll(if (button === buttons.first()) 0 else if (low > aim) low else if (high < aim) high else aim, animated)
    }

    /** Where a movement that is under way will end. */
    private fun aim() = if (scrolling?.isRunning == true) scrollTarget else scrollY

    private fun scroll(to: Int, animated: Boolean) {
        val target = to.coerceIn(0, max(0, page.height - height))
        if (target == aim()) return
        scrolling?.cancel()
        if (!animated) return scrollTo(0, target)
        scrollTarget = target
        scrolling = ObjectAnimator.ofInt(this, "scrollY", target).apply {
            duration = Motion.MENU_SCROLL.durationMs
            interpolator = Motion.MENU_SCROLL.easing
            start()
        }
    }

    override fun onLayout(changed: Boolean, left: Int, top: Int, right: Int, bottom: Int) {
        super.onLayout(changed, left, top, right, bottom)
        if (placed) return
        placed = true
        buttons.find { it.isFocused }?.let { reveal(it, animated = false) }
    }

    /** The platform would jump to every button that gets the focus. */
    override fun computeScrollDeltaToGetChildRectOnScreen(rect: Rect) = 0

    private fun rows(above: Int = 0, below: Int = 0) =
        LinearLayout.LayoutParams(LinearLayout.LayoutParams.MATCH_PARENT, LinearLayout.LayoutParams.WRAP_CONTENT)
            .apply { setMargins(0, above, 0, below) }

    private fun dp(value: Int) = (value * resources.displayMetrics.density).roundToInt()
}
