package io.github.bitterorange.livelauncher.ui

import android.content.res.Resources
import androidx.annotation.StringRes
import io.github.bitterorange.livelauncher.R

/** The sentences in the chosen wording. Those without a variant for elders are the same in both. */
class Copy(private val resources: Resources, private val elder: () -> Boolean) {
    fun text(@StringRes id: Int): String = resources.getString(if (elder()) ELDER[id] ?: id else id)

    fun text(text: Text): String = when (text) {
        is Text.Retry -> retry(text.seconds)
        is Text.Fixed -> text(text.id.resource).let { all -> text.id.line?.let(all.lines()::get) ?: all }
    }

    /** Nobody should have to watch a long wait count down in seconds. */
    private fun retry(seconds: Int): String = when {
        !elder() -> resources.getString(R.string.status_retry_in, seconds)
        seconds > 90 -> resources.getString(R.string.status_retry_in_minutes_elder, (seconds + 59) / 60)
        else -> resources.getString(R.string.status_retry_in_elder, seconds)
    }

    private companion object {
        val ELDER = mapOf(
            R.string.status_keystore to R.string.status_keystore_elder,
            R.string.status_bound to R.string.status_bound_elder,
            R.string.failure_server to R.string.failure_server_elder,
            R.string.failure_busy to R.string.failure_busy_elder,
            R.string.failure_clock to R.string.failure_clock_elder,
            R.string.failure_clock_long to R.string.failure_clock_long_elder,
            R.string.failure_account to R.string.failure_account_elder,
            R.string.failure_tls to R.string.failure_tls_elder,
            R.string.binding_title to R.string.binding_title_elder,
        )
    }
}
