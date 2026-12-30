package io.github.bitterorange.livelauncher.ui

import android.view.KeyEvent

/**
 * Up Up Down Down Left Right Left Right within eight seconds arms the hold of
 * the OK key. The caller times the hold itself, because key repeats differ
 * between remotes.
 */
class HiddenSequence(private val now: () -> Long) {
    private var matched = 0
    private var startedAt = 0L
    private var armedAt = NEVER

    /** Feed every first key-down. Returns true when this is the armed OK press. */
    fun onKeyDown(keyCode: Int): Boolean {
        val time = now()
        if (keyCode == KeyEvent.KEYCODE_DPAD_CENTER || keyCode == KeyEvent.KEYCODE_ENTER) {
            val armed = armedAt != NEVER && time - armedAt <= ARMED_MS
            reset()
            return armed
        }
        armedAt = NEVER
        if (matched > 0 && time - startedAt > WINDOW_MS) matched = 0
        if (keyCode != SEQUENCE[matched]) {
            // A third Up still leaves the last two as a valid beginning.
            matched = if (keyCode != KeyEvent.KEYCODE_DPAD_UP) 0 else if (matched == 2) 2 else 1
            if (matched == 1) startedAt = time
            return false
        }
        if (matched == 0) startedAt = time
        matched++
        if (matched == SEQUENCE.size) {
            matched = 0
            armedAt = time
        }
        return false
    }

    fun reset() {
        matched = 0
        armedAt = NEVER
    }

    companion object {
        const val HOLD_MS = 3_000L
        private const val WINDOW_MS = 8_000L
        private const val ARMED_MS = 5_000L
        private const val NEVER = Long.MIN_VALUE
        private val SEQUENCE = intArrayOf(
            KeyEvent.KEYCODE_DPAD_UP, KeyEvent.KEYCODE_DPAD_UP,
            KeyEvent.KEYCODE_DPAD_DOWN, KeyEvent.KEYCODE_DPAD_DOWN,
            KeyEvent.KEYCODE_DPAD_LEFT, KeyEvent.KEYCODE_DPAD_RIGHT,
            KeyEvent.KEYCODE_DPAD_LEFT, KeyEvent.KEYCODE_DPAD_RIGHT,
        )
    }
}
