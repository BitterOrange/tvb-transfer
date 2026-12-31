package io.github.bitterorange.livelauncher.ui

import android.content.ActivityNotFoundException
import android.content.Intent
import android.graphics.Bitmap
import android.graphics.Color
import android.net.ConnectivityManager
import android.net.NetworkCapabilities
import android.os.Build
import android.provider.Settings
import android.text.InputType
import android.view.View
import android.view.inputmethod.InputMethodManager
import android.widget.Button
import android.widget.EditText
import android.widget.ImageView
import android.widget.LinearLayout
import android.widget.TextView
import androidx.lifecycle.Lifecycle
import android.widget.Toast
import androidx.annotation.OptIn
import androidx.core.widget.doAfterTextChanged
import androidx.media3.common.util.UnstableApi
import com.google.zxing.BarcodeFormat
import com.google.zxing.qrcode.QRCodeWriter
import io.github.bitterorange.livelauncher.App
import io.github.bitterorange.livelauncher.BuildConfig
import io.github.bitterorange.livelauncher.MainActivity
import io.github.bitterorange.livelauncher.R
import io.github.bitterorange.livelauncher.config.ConfigException
import io.github.bitterorange.livelauncher.config.ConfigParser
import io.github.bitterorange.livelauncher.config.ConfigProblem
import io.github.bitterorange.livelauncher.config.StoredConfig
import io.github.bitterorange.livelauncher.config.sameOriginAs
import io.github.bitterorange.livelauncher.player.AudioPreference
import io.github.bitterorange.livelauncher.home.HomeSetup
import io.github.bitterorange.livelauncher.player.AudioTrack
import java.time.ZonedDateTime
import java.time.format.DateTimeFormatter

/**
 * The hidden pages. Built from plain views and usable without network, account
 * or player, because this is also the way back into the system settings.
 */
class MaintenancePanel(private val activity: MainActivity, private val panel: View, private val content: LinearLayout) {
    private enum class Page { MENU, SERVER, HOME, AUDIO, DIAGNOSTICS }

    private val app get() = activity.application as App
    private var page = Page.MENU

    /** Outdates background work of a page that was left. */
    private var visit = 0

    val isOpen: Boolean get() = panel.visibility == View.VISIBLE

    /** Typing a password on a remote and pairing take long; other pages close sooner. */
    val idleLimitMs: Long
        get() = when (page) {
            Page.SERVER -> 10 * 60_000L
            Page.HOME -> 15 * 60_000L
            else -> 60_000L
        }

    fun open() {
        panel.visibility = View.VISIBLE
        showMenu()
    }

    fun close() {
        if (!isOpen) return
        hideKeyboard()
        app.homeSetup?.finishSoon()
        visit++
        content.removeAllViews()
        panel.visibility = View.GONE
        page = Page.MENU
    }

    /** Returns to the menu first, then closes. */
    fun back() = if (page == Page.MENU) activity.closeMaintenance() else showMenu()

    private fun begin(next: Page, title: Int) {
        hideKeyboard()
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
        button(R.string.maintenance_server) { showServer() }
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
            val code = ImageView(activity)
            code.setImageBitmap(qrCode(setup.url))
            code.contentDescription = setup.url
            val steps = label(activity.getString(R.string.home_scan))
            content.removeView(steps)
            steps.setPadding(dp(24), 0, 0, 0)
            val row = LinearLayout(activity)
            row.addView(code, LinearLayout.LayoutParams(dp(200), dp(200)))
            row.addView(steps, LinearLayout.LayoutParams(0, LinearLayout.LayoutParams.WRAP_CONTENT, 1f))
            content.addView(row)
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

    private fun qrCode(text: String): Bitmap {
        val matrix = QRCodeWriter().encode(text, BarcodeFormat.QR_CODE, QR_SIZE, QR_SIZE)
        val pixels = IntArray(QR_SIZE * QR_SIZE) { if (matrix[it % QR_SIZE, it / QR_SIZE]) Color.BLACK else Color.WHITE }
        return Bitmap.createBitmap(pixels, QR_SIZE, QR_SIZE, Bitmap.Config.ARGB_8888)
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

    private fun showServer() {
        begin(Page.SERVER, R.string.maintenance_server)
        val url = input(R.string.form_url, InputType.TYPE_CLASS_TEXT or InputType.TYPE_TEXT_VARIATION_URI)
        url.setHint(R.string.form_url_hint)
        val username = input(
            R.string.form_username,
            InputType.TYPE_CLASS_TEXT or InputType.TYPE_TEXT_VARIATION_VISIBLE_PASSWORD,
        )
        val password = input(R.string.form_password, InputType.TYPE_CLASS_TEXT or InputType.TYPE_TEXT_VARIATION_PASSWORD)
        val result = label("")
        val save = button(R.string.form_save) {}
        button(R.string.back) { showMenu() }
        url.requestFocus()

        val current = visit
        app.background.execute {
            val stored = app.configStore.load()
            activity.runOnUiThread {
                if (visit != current) return@runOnUiThread
                val known = (stored as? StoredConfig.Ready)?.config
                val (oldUrl, oldName) = when (stored) {
                    is StoredConfig.Ready -> stored.config.url.toString() to stored.config.username
                    is StoredConfig.PasswordLost -> stored.url to stored.username
                    else -> "" to ""
                }
                // Do not overwrite what was typed in the meantime.
                if (url.text.isEmpty()) url.setText(oldUrl)
                if (username.text.isEmpty()) username.setText(oldName)
                if (known != null) password.setHint(R.string.form_password_keep_hint)
            }
        }
        save.setOnClickListener {
            val typedUrl = url.text.toString()
            val typedName = username.text.toString()
            val typedPassword = password.text.toString()
            save.isEnabled = false
            result.setText(R.string.form_saving)
            app.background.execute {
                val message = store(typedUrl, typedName, typedPassword)
                activity.runOnUiThread {
                    if (visit != current) return@runOnUiThread
                    save.isEnabled = true
                    result.text = message ?: activity.getString(R.string.form_saved)
                    if (message == null) activity.closeMaintenance()
                }
            }
        }
    }

    /** Returns an explanation, or null after saving. */
    private fun store(url: String, username: String, typedPassword: String): String? = try {
        val password = typedPassword.ifEmpty {
            // An old password may only be reused for the server and account it belongs to.
            val known = (app.configStore.load() as? StoredConfig.Ready)?.config
            val same = known != null && known.url.sameOriginAs(ConfigParser.parseUrl(url)) && known.username == username
            if (same) known!!.password else ""
        }
        app.saveConfig(ConfigParser.create(url, username, password))
        null
    } catch (error: ConfigException) {
        activity.getString(
            when (error.problem) {
                ConfigProblem.NOT_HTTPS -> R.string.problem_https
                ConfigProblem.URL_HAS_ACCOUNT -> R.string.problem_url_account
                ConfigProblem.URL_HAS_QUERY -> R.string.problem_url_query
                ConfigProblem.BAD_USERNAME -> R.string.problem_username
                ConfigProblem.BAD_PASSWORD -> R.string.problem_password
                else -> R.string.problem_url
            },
        )
    } catch (error: Exception) {
        activity.getString(R.string.form_failed, error.javaClass.simpleName)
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
                appendLine("服务器：${controller.configuredHost.ifEmpty { "未读取" }}")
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

    private fun label(text: String): TextView = TextView(activity, null, 0, R.style.Maintenance_Label).apply {
        this.text = text
        setPadding(0, dp(4), 0, dp(12))
        content.addView(this)
    }

    private fun input(label: Int, type: Int): EditText {
        label(activity.getString(label))
        return EditText(activity).apply {
            inputType = type
            textSize = 22f
            setTextColor(activity.getColor(android.R.color.white))
            layoutParams = LinearLayout.LayoutParams(dp(760), LinearLayout.LayoutParams.WRAP_CONTENT)
            importantForAutofill = View.IMPORTANT_FOR_AUTOFILL_NO
            isSaveEnabled = false
            // Keys pressed on the on-screen keyboard never reach the activity.
            doAfterTextChanged { if (isOpen) activity.onMaintenanceActivity() }
            content.addView(this)
        }
    }

    private fun hideKeyboard() {
        activity.getSystemService(InputMethodManager::class.java).hideSoftInputFromWindow(panel.windowToken, 0)
    }

    private fun toast(text: String) = Toast.makeText(activity, text, Toast.LENGTH_LONG).show()

    private fun dp(value: Int) = (value * activity.resources.displayMetrics.density).toInt()

    private companion object {
        const val QR_SIZE = 400
    }
}
