package io.github.bitterorange.livelauncher.recovery

import android.content.Context
import android.content.SharedPreferences
import android.provider.Settings
import androidx.core.content.edit
import io.github.bitterorange.livelauncher.network.AuthGate
import io.github.bitterorange.livelauncher.player.AudioPreference
import io.github.bitterorange.livelauncher.ui.figure.LoaderChoice

/** Small non-secret state. Every write is synchronous so that it survives a crash. */
class AppState(private val context: Context) {
    private val preferences: SharedPreferences = context.getSharedPreferences("state", Context.MODE_PRIVATE)

    val crashes = object : CrashGuard.Store {
        override var unfinishedStarts: Int
            get() = preferences.getInt("unfinished_starts", 0)
            set(value) = preferences.edit(commit = true) { putInt("unfinished_starts", value) }
    }

    /** Monotonic times are only comparable within one boot. */
    val gate = object : AuthGate.Store {
        override fun load(): AuthGate.State? {
            if (preferences.getInt("gate_boot", -1) != bootCount()) return null
            val reason = AuthGate.Reason.entries.firstOrNull { it.name == preferences.getString("gate_reason", null) }
                ?: return null
            return AuthGate.State(
                reason,
                preferences.getLong("gate_until", 0),
                preferences.getInt("gate_rejections", 0),
                preferences.getLong("gate_limited_until", 0),
            )
        }

        override fun save(state: AuthGate.State) = preferences.edit(commit = true) {
            putInt("gate_boot", bootCount())
            putString("gate_reason", state.reason?.name)
            putLong("gate_until", state.until)
            putInt("gate_rejections", state.rejections)
            putLong("gate_limited_until", state.limitedUntil)
        }
    }

    /** The server accepted the device key the last time it was asked. */
    var bound: Boolean
        get() = preferences.getBoolean("bound", false)
        set(value) = preferences.edit(commit = true) { putBoolean("bound", value) }

    /** The password from before devices were bound did not work the last time it was used. */
    var passwordFails: Boolean
        get() = preferences.getBoolean("password_fails", false)
        set(value) = preferences.edit(commit = true) { putBoolean("password_fails", value) }

    var audio: AudioPreference?
        get() {
            val label = preferences.getString("audio_label", null) ?: return null
            return AudioPreference(
                label,
                preferences.getString("audio_language", null).orEmpty(),
                preferences.getInt("audio_index", 0),
            )
        }
        set(value) = preferences.edit(commit = true) {
            if (value == null) {
                remove("audio_label").remove("audio_language").remove("audio_index")
            } else {
                putString("audio_label", value.label)
                putString("audio_language", value.language)
                putInt("audio_index", value.index)
            }
        }

    var loader: LoaderChoice
        get() = LoaderChoice.of(preferences.getString("loader", null))
        set(value) = preferences.edit(commit = true) { putString("loader", value.key) }

    /** Plainer wording for elders. */
    var elderCopy: Boolean
        get() = preferences.getBoolean("elder_copy", false)
        set(value) = preferences.edit(commit = true) { putBoolean("elder_copy", value) }

    private fun bootCount(): Int = Settings.Global.getInt(context.contentResolver, Settings.Global.BOOT_COUNT, 0)
}
