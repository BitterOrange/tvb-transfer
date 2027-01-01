package io.github.bitterorange.livelauncher.ui

import android.content.ActivityNotFoundException
import android.content.Intent
import android.graphics.Bitmap
import android.net.ConnectivityManager
import android.net.NetworkCapabilities
import android.os.Build
import android.provider.Settings
import android.view.View
import android.widget.Button
import android.widget.ImageView
import android.widget.LinearLayout
import android.widget.TextView
import androidx.lifecycle.Lifecycle
import android.widget.Toast
import androidx.annotation.OptIn
import androidx.media3.common.util.UnstableApi
import io.github.bitterorange.livelauncher.App
import io.github.bitterorange.livelauncher.Binding
import io.github.bitterorange.livelauncher.BuildConfig
import io.github.bitterorange.livelauncher.MainActivity
import io.github.bitterorange.livelauncher.R
import io.github.bitterorange.livelauncher.player.AudioPreference
import io.github.bitterorange.livelauncher.home.HomeSetup
import io.github.bitterorange.livelauncher.player.AudioTrack
import java.time.ZonedDateTime
import java.time.format.DateTimeFormatter

/**
 * The hidden pages. Built from plain views and usable without network, binding
 * or player, because this is also the way back into the system settings.
 */
class MaintenancePanel(private val activity: MainActivity, private val panel: View, private val content: LinearLayout) {
    private enum class Page { MENU, BINDING, HOME, AUDIO, DIAGNOSTICS }

    private val app get() = activity.application as App
    private var page = Page.MENU

    /** Outdates background work of a page that was left. */
    private var visit = 0

    val isOpen: Boolean get() = panel.visibility == View.VISIBLE

    /** Binding and pairing take long; other pages close sooner. */
    val idleLimitMs: Long
        get() = when (page) {
            Page.BINDING -> 10 * 60_000L
            Page.HOME -> 15 * 60_000L
            else -> 60_000L
        }

    fun open() {
        panel.visibility = View.VISIBLE
        showMenu()
    }

    fun close() {
        if (!isOpen) return
        app.homeSetup?.finishSoon()
        visit++
        content.removeAllViews()
        panel.visibility = View.GONE
        page = Page.MENU
    }

    /** Returns to the menu first, then closes. */
    fun back() = if (page == Page.MENU) activity.closeMaintenance() else showMenu()

    private fun begin(next: Page, title: Int) {
        page = next
        visit++
        content.removeAllViews()
        content.addView(TextView(activity, null, 0, R.style.Maintenance_Title).apply { setText(title) })
        activity.onMaintenanceActivity()
    }

    private fun showMenu() {
        begin(Page.MENU, R.string.maintenance_title)
        button(R.string.maintenance_resume) { activity.closeMaintenance() }.requestFocus()
        button(R.string.maintenance_settings) { openSystemSettings() }
        button(R.string.maintenance_binding) { showBinding() }
        button(R.string.maintenance_home) { showHome() }
        button(R.string.maintenance_audio) { showAudio() }
        button(R.string.maintenance_diagnostics) { showDiagnostics() }
    }

    /** [notice] is the result of a session that ended because the network changed. */
    private fun showHome(notice: String? = null) {
        begin(Page.HOME, R.string.maintenance_home)
        notice?.let(::label)
        val setup = app.openHomeSetup()
        if (setup == null) {
            label(activity.getString(R.string.home_no_network))
            button(R.string.maintenance_settings) { openSystemSettings() }.requestFocus()
        } else {
            content.addView(codeAndText(qrCode(setup.url), setup.url, activity.getString(R.string.home_scan)))
            label(setup.url)
            val message = label(setup.message)
            follow(setup, message, notice)
            button(R.string.home_developer) { openSystemSettings(Settings.ACTION_APPLICATION_DEVELOPMENT_SETTINGS) }.requestFocus()
            button(R.string.home_about) { openSystemSettings(Settings.ACTION_DEVICE_INFO_SETTINGS) }
        }
        button(R.string.back) { showMenu() }
    }

    /** Keeps the page in step with its session, whose result matters even if the phone is offline. */
    private fun follow(setup: HomeSetup, message: TextView, notice: String?) {
        val current = visit
        message.postDelayed({
            if (visit != current) return@postDelayed
            if (activity.lifecycle.currentState.isAtLeast(Lifecycle.State.RESUMED)) {
                if (app.homeSetup !== setup) return@postDelayed showMenu()
                if (!setup.isReachable) return@postDelayed showHome(setup.result ?: notice)
                if (message.text != setup.message) message.text = setup.message
            }
            follow(setup, message, notice)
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
        val waiting = label(activity.getString(R.string.binding_loading))
        button(R.string.back) { showMenu() }.requestFocus()
        followBinding(waiting, null)
    }

    /** Keeps the page true while a phone binds this television. [shown] stands for what [view] says. */
    private fun followBinding(view: View, shown: Pair<BindingCard?, Binding>?) {
        val current = visit
        app.background.execute {
            val found = app.bindingCard() to app.binding()
            activity.runOnUiThread {
                if (visit != current) return@runOnUiThread
                val next = if (found == shown) view else bindingView(found.first, found.second)
                if (next !== view) {
                    content.removeView(view)
                    content.addView(next, 1)
                }
                repeatBinding(next, found)
            }
        }
    }

    private fun repeatBinding(view: View, shown: Pair<BindingCard?, Binding>) {
        val current = visit
        view.postDelayed({
            if (visit != current) return@postDelayed
            val visible = activity.lifecycle.currentState.isAtLeast(Lifecycle.State.RESUMED)
            if (visible) followBinding(view, shown) else repeatBinding(view, shown)
        }, BINDING_REFRESH_MS)
    }

    private fun bindingView(card: BindingCard?, binding: Binding): View {
        // Without the key nobody knows whether the server still accepts it.
        if (card == null) return text(activity.getString(R.string.binding_unavailable, app.origin.host))
        val state = activity.getString(
            when (binding) {
                Binding.BOUND -> R.string.binding_bound
                Binding.PASSWORD -> R.string.binding_password
                Binding.UNBOUND -> R.string.binding_unbound
            },
        )
        return codeAndText(card.code, card.url, activity.getString(R.string.binding_details, app.origin.host, state, card.checkCode))
    }

    private fun showAudio() {
        begin(Page.AUDIO, R.string.maintenance_audio)
        val controller = activity.controllerOrNull()
        val tracks = controller?.audioTracks().orEmpty()
        if (tracks.isEmpty()) label(activity.getString(R.string.audio_none))
        val stored = app.state.audio
        val chosen = stored?.resolve(tracks)
        val choose = { preference: AudioPreference? ->
            app.state.audio = preference
            controller?.applyAudioPreference()
            showAudio()
        }
        val followDefault = button(R.string.audio_default) { choose(null) }
        if (chosen == null) followDefault.text = selected(followDefault.text)
        var current = followDefault
        for (track in tracks) {
            val item = button(R.string.audio_default) { choose(AudioPreference(track.label, track.language, track.index)) }
            item.text = if (track == chosen) selected(describe(track)) else describe(track)
            if (track == chosen) current = item
        }
        button(R.string.back) { showMenu() }
        current.requestFocus() // A second OK press repeats the choice instead of undoing it.
    }

    private fun selected(text: CharSequence) = activity.getString(R.string.audio_selected, text)

    private fun describe(track: AudioTrack): String {
        val details = listOf(track.label, track.language).filter { it.isNotEmpty() }.joinToString(" · ")
        return activity.getString(R.string.audio_track, track.index + 1) + if (details.isEmpty()) "" else "：$details"
    }

    @OptIn(UnstableApi::class)
    private fun showDiagnostics() {
        begin(Page.DIAGNOSTICS, R.string.maintenance_diagnostics)
        val controller = activity.controllerOrNull()
        val text = buildString {
            appendLine("${activity.getString(R.string.app_full_name)} ${BuildConfig.VERSION_NAME}（${BuildConfig.APPLICATION_ID}）")
            appendLine("系统：Android ${Build.VERSION.RELEASE} / SDK ${Build.VERSION.SDK_INT} / ${Build.DISPLAY}")
            appendLine("电视时间：${ZonedDateTime.now().format(DateTimeFormatter.ofPattern("yyyy-MM-dd HH:mm:ss xxx"))}")
            appendLine("网络：${network()}")
            if (controller == null) {
                appendLine("播放：安全模式，播放器未启动")
            } else {
                appendLine("播放：${controller.status}")
                controller.player?.videoFormat?.let { appendLine("画面：${it.width}×${it.height} ${it.codecs.orEmpty()}") }
                controller.audioTracks().forEach {
                    val marks = listOfNotNull("默认".takeIf { _ -> it.isDefault }, "正在播放".takeIf { _ -> it == controller.selectedAudio() })
                    appendLine("${describe(it)} ${marks.joinToString("、")}")
                }
                appendLine("最近错误：${controller.lastErrorSummary.ifEmpty { "无" }}")
            }
            appendLine("未完成启动次数：${app.state.crashes.unfinishedStarts}")
            val note = runCatching { app.crashNote.readLines().take(8).joinToString("\n") }.getOrNull()
            append("最近崩溃：${note ?: "无"}")
        }
        label(text)
        button(R.string.back) { showMenu() }.requestFocus()
    }

    private fun network(): String {
        val manager = activity.getSystemService(ConnectivityManager::class.java)
        val capabilities = manager.getNetworkCapabilities(manager.activeNetwork) ?: return "未连接"
        val kind = when {
            capabilities.hasTransport(NetworkCapabilities.TRANSPORT_ETHERNET) -> "有线"
            capabilities.hasTransport(NetworkCapabilities.TRANSPORT_WIFI) -> "Wi-Fi"
            else -> "其他"
        }
        val online = capabilities.hasCapability(NetworkCapabilities.NET_CAPABILITY_VALIDATED)
        return if (online) "$kind，可上网" else "$kind，不能上网"
    }

    private fun button(text: Int, action: () -> Unit): Button =
        Button(activity, null, 0, R.style.Maintenance_Button).apply {
            setText(text)
            isFocusable = true
            layoutParams = LinearLayout.LayoutParams(dp(520), LinearLayout.LayoutParams.WRAP_CONTENT)
                .apply { bottomMargin = dp(10) }
            setOnClickListener { action() }
            content.addView(this)
        }

    private fun label(text: String): TextView = text(text).also(content::addView)

    private fun text(text: String) = TextView(activity, null, 0, R.style.Maintenance_Label).apply {
        this.text = text
        setPadding(0, dp(4), 0, dp(12))
    }

    private fun codeAndText(code: Bitmap, url: String, text: String) = LinearLayout(activity).apply {
        val image = ImageView(activity)
        image.setImageBitmap(code)
        image.contentDescription = url
        addView(image, LinearLayout.LayoutParams(dp(200), dp(200)))
        val label = TextView(activity, null, 0, R.style.Maintenance_Label)
        label.text = text
        label.setPadding(dp(24), 0, 0, dp(12))
        addView(label, LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1f))
    }

    private fun toast(text: String) = Toast.makeText(activity, text, Toast.LENGTH_LONG).show()

    private fun dp(value: Int) = (value * activity.resources.displayMetrics.density).toInt()

    private companion object {
        const val BINDING_REFRESH_MS = 3_000L
    }
}
