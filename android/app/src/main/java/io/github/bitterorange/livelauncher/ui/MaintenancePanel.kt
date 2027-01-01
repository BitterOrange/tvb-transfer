package io.github.bitterorange.livelauncher.ui

import android.content.ActivityNotFoundException
import android.content.Intent
import android.graphics.Bitmap
import android.graphics.text.LineBreaker
import android.provider.Settings
import android.view.Gravity
import android.view.View
import android.view.ViewGroup.LayoutParams.MATCH_PARENT
import android.view.ViewGroup.LayoutParams.WRAP_CONTENT
import android.widget.ImageView
import android.widget.LinearLayout
import android.widget.TextView
import android.widget.Toast
import androidx.core.graphics.drawable.toDrawable
import androidx.lifecycle.Lifecycle
import io.github.bitterorange.livelauncher.App
import io.github.bitterorange.livelauncher.Binding
import io.github.bitterorange.livelauncher.MainActivity
import io.github.bitterorange.livelauncher.R
import io.github.bitterorange.livelauncher.home.HomeSetup
import io.github.bitterorange.livelauncher.home.isDefaultHome
import io.github.bitterorange.livelauncher.player.AudioPreference
import io.github.bitterorange.livelauncher.ui.figure.Loader
import io.github.bitterorange.livelauncher.ui.figure.LoaderChoice
import io.github.bitterorange.livelauncher.ui.figure.LoaderView
import kotlin.math.roundToInt

/**
 * The hidden pages. Built from plain views and usable without network, binding
 * or player, because this is also the way back into the system settings.
 */
class MaintenancePanel(private val activity: MainActivity, private val menu: MenuView, private val copy: Copy) {
    private enum class Page { MENU, BINDING, BOUND, HOME, AUDIO, DISPLAY, DIAGNOSTICS }

    private val app get() = activity.application as App
    private var page = Page.MENU

    /** The button of the menu that led to the page. */
    private var entry = 0

    /** Outdates background work of a page that was left. */
    private var visit = 0

    val isOpen: Boolean get() = menu.isOpen

    init {
        menu.animationsEnabled = app::animationsEnabled
    }

    /** Binding and pairing take long; other pages close sooner. */
    val idleLimitMs: Long
        get() = when (page) {
            Page.BINDING -> 10 * 60_000L
            Page.HOME -> 15 * 60_000L
            else -> 60_000L
        }

    fun open() {
        menu.open()
        showMenu()
    }

    fun close(animated: Boolean = true) {
        if (!isOpen) return
        app.homeSetup?.finishSoon()
        visit++
        page = Page.MENU
        entry = 0
        menu.close(animated)
    }

    /** Returns to the menu first, then closes. */
    fun back() = if (page == Page.MENU) activity.closeMaintenance() else showMenu()

    fun onArrow(keyCode: Int) = menu.onArrow(keyCode)

    private fun begin(next: Page, title: Int, dense: Boolean = false, wide: Boolean = false) {
        val turned = next != page
        page = next
        visit++
        menu.turnTo(title, turned, dense, wide)
        activity.onMaintenanceActivity()
    }

    private fun showMenu() {
        begin(Page.MENU, R.string.maintenance_title, dense = true)
        entry(R.string.maintenance_resume) { activity.closeMaintenance() }
        entry(R.string.maintenance_settings) { openSystemSettings() }
        entry(R.string.maintenance_binding) { showBinding() }
        entry(R.string.maintenance_home) { showHome() }
        entry(R.string.maintenance_audio) { showAudio() }
        entry(R.string.maintenance_display) { showDisplay() }
        entry(R.string.maintenance_diagnostics) { showDiagnostics() }
        // The home screen has nowhere to go; standby is its way to switch off.
        if (!isDefaultHome(activity)) entry(R.string.maintenance_leave) { activity.leave() }
        menu.buttons.let { it[entry.coerceIn(it.indices)].requestFocus() }
    }

    private fun entry(text: Int, action: () -> Unit) {
        val index = menu.buttons.size
        button(text) {
            entry = index
            action()
        }
    }

    /** [notice] is the result of a session that ended because the network changed. */
    private fun showHome(notice: String? = null) {
        begin(Page.HOME, R.string.maintenance_home)
        notice?.let(::addLastResult)
        val setup = app.openHomeSetup()
        if (setup == null) {
            addText(activity.getString(R.string.home_no_network))
            button(R.string.maintenance_settings) { openSystemSettings() }.requestFocus()
        } else {
            menu.setPicture(picture(qrCode(setup.url, dp(200)), setup.url))
            addText(activity.getString(R.string.home_scan))
            addAddress(setup.url)
            val status = StatusRow(activity, app::animationsEnabled)
            status.show(setup.message, setup.isBusy)
            menu.words.addView(status)
            follow(setup, status, notice)
            button(R.string.home_developer) { openSystemSettings(Settings.ACTION_APPLICATION_DEVELOPMENT_SETTINGS) }.requestFocus()
            button(R.string.home_about) { openSystemSettings(Settings.ACTION_DEVICE_INFO_SETTINGS) }
        }
        backButton()
    }

    /** Keeps the page in step with its session, whose result matters even if the phone is offline. */
    private fun follow(setup: HomeSetup, status: StatusRow, notice: String?) {
        val current = visit
        menu.postDelayed({
            if (visit != current) return@postDelayed
            if (activity.lifecycle.currentState.isAtLeast(Lifecycle.State.RESUMED)) {
                if (app.homeSetup !== setup) return@postDelayed showMenu()
                if (!setup.isReachable) return@postDelayed showHome(setup.result ?: notice)
                status.show(setup.message, setup.isBusy)
            }
            follow(setup, status, notice)
        }, 1_000)
    }

    private fun openSystemSettings(action: String = Settings.ACTION_SETTINGS) {
        try {
            activity.startActivity(Intent(action))
        } catch (_: ActivityNotFoundException) {
            toast(activity.getString(R.string.settings_unavailable))
        } catch (_: SecurityException) {
            toast(activity.getString(R.string.settings_unavailable))
        }
    }

    private fun showBinding() {
        begin(Page.BINDING, R.string.maintenance_binding)
        menu.setPicture(emptyPicture())
        val status = StatusRow(activity, app::animationsEnabled)
        status.show(activity.getString(R.string.binding_loading), busy = true)
        menu.words.addView(status)
        backButton().requestFocus()
        followBinding(null)
    }

    /** Keeps the page true while a phone binds this television. [shown] is what it says now. */
    private fun followBinding(shown: Pair<BindingCard?, Binding>?) {
        val current = visit
        app.background.execute {
            val found = app.bindingCard() to app.binding()
            activity.runOnUiThread {
                if (visit != current) return@runOnUiThread
                if (shown != null && shown.second != Binding.BOUND && found.second == Binding.BOUND) return@runOnUiThread showBound()
                if (found != shown) fillBinding(found.first, found.second)
                repeatBinding(found)
            }
        }
    }

    private fun repeatBinding(shown: Pair<BindingCard?, Binding>) {
        val current = visit
        menu.postDelayed({
            if (visit != current) return@postDelayed
            val visible = activity.lifecycle.currentState.isAtLeast(Lifecycle.State.RESUMED)
            if (!visible) return@postDelayed repeatBinding(shown)
            activity.controllerOrNull()?.expectBinding()
            followBinding(shown)
        }, BINDING_REFRESH_MS)
    }

    /** The phone was successful. Closes by itself like most pages, because there is nothing left to do. */
    private fun showBound() {
        begin(Page.BOUND, R.string.maintenance_binding)
        addText(activity.getString(R.string.binding_done), R.style.Words_Heading)
        addText(activity.getString(R.string.binding_done_help))
        button(R.string.maintenance_resume) { activity.closeMaintenance() }.requestFocus()
        backButton()
    }

    private fun fillBinding(card: BindingCard?, binding: Binding) {
        menu.words.removeAllViews()
        if (card == null) {
            // Without the key nobody knows whether the server still accepts it.
            menu.setPicture(emptyPicture())
            addText(activity.getString(R.string.binding_unavailable, app.origin.host))
            return
        }
        val state = activity.getString(
            when (binding) {
                Binding.BOUND -> R.string.binding_bound
                Binding.PASSWORD -> R.string.binding_password
                Binding.UNBOUND -> R.string.binding_unbound
            },
        )
        menu.setPicture(picture(card.smallCode, card.url))
        addText(activity.getString(R.string.binding_details, app.origin.host, state, card.checkCode))
    }

    private fun showAudio() {
        begin(Page.AUDIO, R.string.maintenance_audio)
        val controller = activity.controllerOrNull()
        val tracks = controller?.audioTracks().orEmpty()
        if (tracks.isEmpty()) {
            addText(activity.getString(R.string.audio_none))
            backButton().requestFocus()
            return
        }
        val chosen = choices(
            listOf(null) + tracks,
            { it?.describe(activity) ?: activity.getString(R.string.audio_default) },
            { app.state.audio?.resolve(tracks) },
        ) { track ->
            app.state.audio = track?.let { AudioPreference(it.label, it.language, it.index) }
            controller?.applyAudioPreference()
        }
        backButton()
        chosen.requestFocus()
    }

    /** Two settings, each a row of options. What is chosen shows at once, here and below the menu. */
    private fun showDisplay() {
        begin(Page.DISPLAY, R.string.maintenance_display, wide = true)
        val preview = LoaderView(activity)
        preview.animationsEnabled = app::animationsEnabled
        preview.loader = app.state.loader.loader ?: Loader.entries.random()
        preview.loop()
        val sample = TextView(activity, null, 0, R.style.Words_Detail)
        sample.maxLines = 2
        sample.breakStrategy = LineBreaker.BREAK_STRATEGY_BALANCED
        val say = { sample.text = copy.text(R.string.failure_server) }
        say()
        val loaders = tiles(LoaderChoice.entries, ::look, { app.state.loader }) {
            app.state.loader = it
            // A random one is another one each time, as in a new wait.
            preview.loader = it.next(preview.loader)
            activity.onLoaderChosen()
        }
        val wordings = tiles(listOf(false, true), ::wording, { app.state.elderCopy }) {
            app.state.elderCopy = it
            say()
            activity.onWordingChanged()
        }
        menu.addOptions(
            listOf(
                activity.getString(R.string.display_loader) to loaders,
                activity.getString(R.string.display_copy) to wordings,
            ),
            example(preview, sample),
        )
        backButton()
        loaders.single { it.chosen }.requestFocus()
    }

    /** Framed and named, because the sentence would be bad news if it were meant. */
    private fun example(loader: View, sample: View) = LinearLayout(activity).apply {
        orientation = LinearLayout.VERTICAL
        gravity = Gravity.CENTER_HORIZONTAL
        setBackgroundResource(R.drawable.preview_frame)
        setPadding(dp(18), dp(10), dp(18), dp(16))
        val name = TextView(activity, null, 0, R.style.Words_Small)
        name.setText(R.string.display_preview)
        addView(name, LinearLayout.LayoutParams(MATCH_PARENT, WRAP_CONTENT))
        addView(View(activity), LinearLayout.LayoutParams(0, 0, 1f))
        addView(loader, LinearLayout.LayoutParams(dp(96), dp(96)).apply { bottomMargin = dp(10) })
        addView(sample, LinearLayout.LayoutParams(MATCH_PARENT, WRAP_CONTENT))
        addView(View(activity), LinearLayout.LayoutParams(0, 0, 1f))
    }

    private fun look(choice: LoaderChoice) = when (choice) {
        LoaderChoice.ORBIT -> TileIcon.ORBIT to R.string.display_loader_orbit
        LoaderChoice.TIDE -> TileIcon.TIDE to R.string.display_loader_tide
        LoaderChoice.PHASE -> TileIcon.PHASE to R.string.display_loader_phase
        LoaderChoice.RANDOM -> TileIcon.RANDOM to R.string.display_loader_random
    }

    private fun wording(elder: Boolean) =
        if (elder) TileIcon.ELDER to R.string.display_copy_elder else TileIcon.DEFAULT to R.string.display_copy_default

    /** One tile for each option. As in [choices], a choice moves the mark and leaves the focus. */
    private fun <T> tiles(options: List<T>, look: (T) -> Pair<TileIcon, Int>, current: () -> T, choose: (T) -> Unit): List<MenuTile> {
        val tiles = LinkedHashMap<T, MenuTile>()
        val mark = { for ((option, tile) in tiles) tile.chosen = option == current() }
        for (option in options) {
            val (icon, name) = look(option)
            tiles[option] = menu.newTile(icon, activity.getString(name)) {
                choose(option)
                mark()
            }
        }
        mark()
        return tiles.values.toList()
    }

    private fun showDiagnostics() {
        begin(Page.DIAGNOSTICS, R.string.maintenance_diagnostics)
        addText(diagnostics(app, activity.controllerOrNull()))
        backButton().requestFocus()
    }

    /**
     * One button for each option. A choice moves the mark and leaves the focus,
     * so that a second OK press repeats it. Returns the button of the [current] one.
     */
    private fun <T> choices(options: List<T>, label: (T) -> String, current: () -> T, choose: (T) -> Unit): MenuButton {
        val buttons = LinkedHashMap<T, MenuButton>()
        val mark = {
            val now = current()
            for ((option, button) in buttons) {
                button.chosen = option == now
                button.text = if (option == now) activity.getString(R.string.audio_selected, label(option)) else label(option)
            }
        }
        for (option in options) {
            buttons[option] = menu.addButton(label(option)) {
                choose(option)
                mark()
            }
        }
        mark()
        return buttons.getValue(current())
    }

    private fun button(text: Int, action: () -> Unit) = menu.addButton(activity.getString(text), action)

    private fun backButton() = button(R.string.back) { showMenu() }

    private fun addText(text: String, style: Int = R.style.Words_Body): TextView =
        TextView(activity, null, 0, style).also {
            it.text = text
            menu.words.addView(it)
        }

    private fun addLastResult(text: String) {
        addText(text, R.style.Words_Small)
        val line = View(activity)
        line.setBackgroundColor(activity.getColor(R.color.track))
        menu.words.addView(
            line,
            LinearLayout.LayoutParams(LinearLayout.LayoutParams.MATCH_PARENT, dp(2)).apply { setMargins(0, dp(12), 0, dp(12)) },
        )
    }

    /** Always one line, so that it can be typed from the screen; large text has to give way. */
    private fun addAddress(url: String) {
        val line = addText(url, R.style.Words_Address)
        (line.layoutParams as LinearLayout.LayoutParams).topMargin = dp(12)
        fitAddress(line, dp(ADDRESS_WIDTH))
    }

    private fun picture(code: Bitmap, url: String) = ImageView(activity).apply {
        // Every pixel stays black or white.
        setImageDrawable(code.toDrawable(resources).apply { isFilterBitmap = false })
        setBackgroundResource(R.drawable.qr_plate)
        clipToOutline = true
        contentDescription = url
    }

    private fun emptyPicture() = View(activity).apply {
        setBackgroundResource(R.drawable.menu_frame)
        importantForAccessibility = View.IMPORTANT_FOR_ACCESSIBILITY_NO
    }

    private fun toast(text: String) = Toast.makeText(activity, text, Toast.LENGTH_LONG).show()

    private fun dp(value: Int) = (value * activity.resources.displayMetrics.density).roundToInt()

    private companion object {
        const val BINDING_REFRESH_MS = 3_000L

        /** Of the right column, in dp. */
        const val ADDRESS_WIDTH = 512
    }
}

/** Glyphs do not shrink evenly with the size, and a cut address leads nowhere. */
internal fun fitAddress(line: TextView, width: Int) {
    val paint = line.paint
    val text = line.text.toString()
    val fit = width / paint.measureText(text)
    if (fit < 1) paint.textSize *= fit
    while (paint.measureText(text) > width) paint.textSize -= 1
}
