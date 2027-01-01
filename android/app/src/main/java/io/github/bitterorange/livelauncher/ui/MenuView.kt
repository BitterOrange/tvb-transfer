package io.github.bitterorange.livelauncher.ui

import android.animation.ObjectAnimator
import android.animation.ValueAnimator
import android.content.Context
import android.graphics.Rect
import android.util.AttributeSet
import android.view.KeyEvent
import android.view.View
import android.view.ViewGroup.LayoutParams.MATCH_PARENT
import android.view.ViewGroup.LayoutParams.WRAP_CONTENT
import android.widget.LinearLayout
import android.widget.ScrollView
import android.widget.TextView
import androidx.core.view.updateLayoutParams
import androidx.core.view.updatePadding
import io.github.bitterorange.livelauncher.R
import kotlin.math.max
import kotlin.math.roundToInt

/**
 * The frame of the maintenance pages: title, picture and buttons on the left,
 * text on the right. One page has rows of options above its button, and an
 * example of them on the right. Both scroll together, by the rules of this class alone. It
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

    /** What UP and DOWN go through. Only options stand side by side. */
    private val rows = ArrayList<List<MenuButton>>()

    val buttons: List<MenuButton> get() = rows.flatten()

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
        rows.clear()
        picture = null
        placed = false
        scrollTo(0, 0)
    }

    /**
     * Starts an empty page. [dense]: for seven buttons, which then just fit on the
     * screen. [wide]: for [addOptions].
     */
    fun turnTo(title: Int, animated: Boolean, dense: Boolean, wide: Boolean) {
        clear()
        gap = dp(if (dense) 8 else if (wide) 16 else 10)
        column.updateLayoutParams { width = dp(if (wide) 452 else BUTTON_WIDTH) }
        words.updatePadding(top = if (wide) 0 else dp(4))
        buttonHeight = dp(if (dense) 52 else 56)
        val heading = TextView(context, null, 0, R.style.Words_Heading)
        heading.setText(title)
        column.addView(heading, below(dp(14)))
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
        button.minHeight = buttonHeight
        prepare(button, text, action)
        val above = if (rows.isEmpty()) 0 else gap
        rows += listOf(button)
        column.addView(button, LinearLayout.LayoutParams(dp(BUTTON_WIDTH), WRAP_CONTENT).apply { topMargin = above })
        return button
    }

    /** An option for [addOptions]. */
    fun newTile(icon: TileIcon, text: String, action: () -> Unit) =
        MenuTile(context, animationsEnabled, icon).also { prepare(it, text, action) }

    private fun prepare(button: MenuButton, text: String, action: () -> Unit) {
        button.text = text
        button.setOnClickListener { if (isOpen) action() }
        button.setOnFocusChangeListener { _, focused -> if (focused && placed) reveal(button, animationsEnabled()) }
    }

    /** Settings below the title, each with its name above a row of options, and on the right an [example] as high as all of them. */
    fun addOptions(settings: List<Pair<String, List<MenuTile>>>, example: View) {
        val block = LinearLayout(context).apply {
            orientation = LinearLayout.VERTICAL
            clipChildren = false
        }
        for ((name, tiles) in settings) {
            val label = TextView(context, null, 0, R.style.Words_Small)
            label.text = name
            block.addView(label, below(dp(6)).apply { topMargin = if (block.childCount == 0) 0 else gap })
            val row = LinearLayout(context).apply { clipChildren = false }
            for (tile in tiles) {
                row.addView(tile, LinearLayout.LayoutParams(dp(104), WRAP_CONTENT).apply { marginStart = if (tile === tiles.first()) 0 else dp(12) })
            }
            block.addView(row)
            rows += tiles
        }
        column.addView(block, below(0))
        val any = MeasureSpec.makeMeasureSpec(0, MeasureSpec.UNSPECIFIED)
        column.measure(MeasureSpec.makeMeasureSpec(column.layoutParams.width, MeasureSpec.EXACTLY), any)
        words.addView(example, LinearLayout.LayoutParams(MATCH_PARENT, block.measuredHeight).apply { topMargin = column.measuredHeight - block.measuredHeight })
    }

    /**
     * UP and DOWN go from row to row, and always to the option in use, so that
     * passing through changes nothing. At the ends they scroll, which is how a
     * long text is read. LEFT and RIGHT stay in the row.
     */
    fun onArrow(keyCode: Int) {
        val at = rows.indexOfFirst { row -> row.any { it.isFocused } }
        val row = rows.getOrNull(at).orEmpty()
        val place = row.indexOfFirst { it.isFocused }
        // Another key takes back an OK that is still held down.
        row.getOrNull(place)?.isPressed = false
        when (keyCode) {
            KeyEvent.KEYCODE_DPAD_UP -> turn(at, -1)
            KeyEvent.KEYCODE_DPAD_DOWN -> turn(at, 1)
            KeyEvent.KEYCODE_DPAD_LEFT -> row.getOrNull(place - 1)?.requestFocus()
            KeyEvent.KEYCODE_DPAD_RIGHT -> row.getOrNull(place + 1)?.requestFocus()
        }
    }

    private fun turn(at: Int, step: Int) {
        val next = rows.getOrNull(at + step) ?: return scrollBy(step * dp(160))
        (next.find { it.chosen } ?: next.first()).requestFocus()
    }

    private fun scrollBy(distance: Int) = scroll(aim() + distance, animationsEnabled())

    /** The title belongs to the first row. All others keep a distance from the edges. */
    private fun reveal(button: View, animated: Boolean) {
        val top = Rect().also { offsetDescendantRectToMyCoords(button, it) }.top
        val edge = dp(32)
        val low = top + button.height + edge - height
        val high = top - edge
        val aim = aim()
        scroll(if (button in rows.first()) 0 else if (low > aim) low else if (high < aim) high else aim, animated)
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

    private fun below(distance: Int) = LinearLayout.LayoutParams(MATCH_PARENT, WRAP_CONTENT).apply { bottomMargin = distance }

    private fun dp(value: Int) = (value * resources.displayMetrics.density).roundToInt()

    private companion object {
        const val BUTTON_WIDTH = 296
    }
}
