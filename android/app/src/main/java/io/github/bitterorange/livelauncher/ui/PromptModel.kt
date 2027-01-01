package io.github.bitterorange.livelauncher.ui

import io.github.bitterorange.livelauncher.R
import io.github.bitterorange.livelauncher.player.Failure

/** Every sentence of the prompt layer. [line] picks one line of a text that has several. */
enum class TextId(val resource: Int, val line: Int? = null) {
    STARTING(R.string.status_starting),
    CONNECTING(R.string.status_connecting),
    BUFFERING(R.string.status_buffering),
    SAFE_MODE(R.string.status_safe_mode),
    KEYSTORE(R.string.status_keystore),
    KEYSTORE_HELP_1(R.string.status_keystore_help, 0),
    KEYSTORE_HELP_2(R.string.status_keystore_help, 1),
    NO_ACTION(R.string.status_no_action),
    BOUND(R.string.status_bound),
    NETWORK(R.string.failure_network),
    SERVER(R.string.failure_server),
    BUSY(R.string.failure_busy),
    STALLED(R.string.failure_stalled),
    CLOCK(R.string.failure_clock),
    CLOCK_LONG(R.string.failure_clock_long),
    ACCOUNT(R.string.failure_account),
    TLS(R.string.failure_tls),
}

/** What a viewer is told about a failure. [person]: waiting does not help, somebody has to fix it. */
enum class FailKind(val title: TextId, val person: Boolean = false) {
    NETWORK(TextId.NETWORK),
    SERVER(TextId.SERVER),
    BUSY(TextId.BUSY),
    STALLED(TextId.STALLED),
    CLOCK(TextId.CLOCK),
    CLOCK_LONG(TextId.CLOCK_LONG, person = true),
    ACCOUNT(TextId.ACCOUNT, person = true),
    TLS(TextId.TLS, person = true),
    ;

    companion object {
        private const val CLOCK_PATIENCE_MS = 10 * 60_000L

        fun of(failure: Failure, failingForMs: Long): FailKind = when (failure) {
            Failure.NETWORK -> NETWORK
            Failure.SERVER -> SERVER
            Failure.UNAUTHORIZED -> ACCOUNT
            Failure.RATE_LIMITED -> BUSY
            Failure.CLOCK -> if (failingForMs > CLOCK_PATIENCE_MS) CLOCK_LONG else CLOCK
            Failure.TLS -> TLS
            Failure.STALE_ASSET, Failure.BEHIND_LIVE, Failure.STUCK, Failure.DECODER, Failure.OTHER -> STALLED
        }
    }
}

/** What the app knows at this moment. */
sealed interface Signal {
    /** Nothing was presented yet, or the activity has stopped. */
    data object Blank : Signal
    data object SafeMode : Signal
    data object Starting : Signal
    data class Opening(val buffering: Boolean) : Signal

    /** [stalledSinceMs] is null while the picture moves. */
    data class Playing(val stalledSinceMs: Long?) : Signal
    data class Waiting(val kind: FailKind, val seconds: Int) : Signal

    /** The television has to be bound, and the code for that can be shown. */
    data object Binding : Signal

    /** The keystore does not answer, so nobody knows whether the television is bound. */
    data object KeyTrouble : Signal
}

enum class Scrim(val alpha: Float) { NONE(0f), SOFT(.62f), TEXT(.86f), FADE1(.92f), FADE2(.97f), SOLID(1f) }

/** LOOP and COUNT are two modes of the same loader. */
enum class Figure { NONE, LOOP, COUNT, QUIET, DOT }

enum class LineStyle { BODY, HINT }

sealed interface Text {
    data class Fixed(val id: TextId) : Text
    data class Retry(val seconds: Int) : Text
}

/** [total] is null if nobody saw the wait begin. [round] changes with every new wait for a retry. */
data class Countdown(val n: Int, val total: Int?, val round: Int)

/** What the screen should hold. Everything that is not mentioned is absent. */
data class Prompt(
    /** Names the screen; null if there is only the picture. */
    val key: String?,
    val scrim: Scrim,
    val figure: Figure = Figure.NONE,
    val title: Text? = null,
    /** An empty row keeps its height. */
    val line1: Text? = null,
    val line2: Text? = null,
    val line2Style: LineStyle = LineStyle.BODY,
    /** Only with [Figure.COUNT]. */
    val countdown: Countdown? = null,
    val binding: Boolean = false,
    /** Applied at once, without any transition. */
    val cut: Boolean = false,
    /** The mark of the splash screen turns into the first prompt. */
    val handoff: Boolean = false,
    /** Shown for so long that it is dimmed and moved, to protect the panel. */
    val late: Boolean = false,
    val shift: Int = 0,
    /** Changes when a loader appears; only then may it look different. */
    val wait: Int = 0,
    /** When [PromptModel.tick] has to be called even if nothing happens. */
    val nextAtMs: Long? = null,
)

/**
 * Decides what the prompt layer holds and when. It only knows signals and
 * monotonic milliseconds, and remembers what the current wait is about, so that
 * one wait keeps one sentence however often the status behind it changes.
 */
class PromptModel {
    private enum class Episode { NONE, BOOT, WAKE, STALL, FAIL, BIND }

    private var last: Signal = Signal.Blank
    private var episode = Episode.NONE
    private var kind = FailKind.STALLED

    /** This wait has already shown a sentence, so the next one needs no delay. */
    private var said = false
    private var wakeStart: Long? = null
    private var stallStart: Long? = null
    private var failStart: Long? = null
    private var keyStart: Long? = null
    private var boundStart: Long? = null

    /** The scrim never gets lighter before the picture is back. */
    private var floor = Scrim.SOLID
    private var countdown = Countdown(0, null, 0)
    private var late = false
    private var shift = 0
    private var wait = 0
    private var loading = false
    private var first = true

    fun tick(nowMs: Long): Prompt = present(last, nowMs)

    fun present(signal: Signal, nowMs: Long): Prompt {
        val previous = last
        last = signal
        val prompt = when (signal) {
            Signal.Blank -> {
                startOver()
                Prompt("S1", Scrim.SOLID, cut = true)
            }
            Signal.SafeMode -> {
                startOver()
                Prompt("S9", Scrim.SOLID, Figure.DOT, fixed(TextId.SAFE_MODE), fixed(TextId.NO_ACTION))
            }
            Signal.Starting -> {
                episode = Episode.BOOT
                starting().copy(handoff = first)
            }
            is Signal.Opening -> opening(signal.buffering, previous, nowMs)
            is Signal.Playing -> playing(signal.stalledSinceMs, nowMs)
            is Signal.Waiting -> waiting(signal, previous, nowMs)
            Signal.Binding -> {
                startOver(Episode.BIND)
                said = true
                Prompt("S11", Scrim.SOLID, binding = true)
            }
            Signal.KeyTrouble -> keyTrouble(previous, nowMs)
        }
        if (signal != Signal.Blank) first = false
        if (prompt.title != null) said = true
        floor = if (prompt.key == null) Scrim.NONE else maxOf(prompt.scrim, floor)
        // A long failure dims and moves only together with another change. The
        // keystore can stay silent for days without any, so it follows its clock.
        if (signal.state != previous.state || signal == Signal.KeyTrouble) {
            val steps = age(signal, nowMs) / LATE_MS
            late = steps > 0
            shift = steps.toInt()
        }
        val loads = prompt.figure == Figure.LOOP || prompt.figure == Figure.COUNT
        if (loads && !loading) wait++
        loading = loads || loading && prompt.figure != Figure.NONE
        return prompt.copy(scrim = floor, late = late, shift = shift, wait = wait)
    }

    /** The television has just been bound, whatever it showed before. Call it before the next signal. */
    fun bound(nowMs: Long) {
        startOver(Episode.BIND)
        boundStart = nowMs
    }

    private fun startOver(next: Episode = Episode.NONE) {
        episode = next
        said = false
        wakeStart = null
        stallStart = null
        failStart = null
        keyStart = null
        boundStart = null
    }

    /** One sentence for the whole start. */
    private fun starting() =
        Prompt("S2", Scrim.SOLID, Figure.LOOP, fixed(TextId.STARTING), fixed(TextId.NO_ACTION))

    private fun opening(buffering: Boolean, previous: Signal, now: Long): Prompt = when {
        episode == Episode.BOOT -> starting()
        episode == Episode.BIND -> told(boundStart ?: now.also { boundStart = it }, now)
        episode == Episode.FAIL -> failed(now).copy(figure = if (kind.person) Figure.QUIET else Figure.LOOP)
        // The picture stopped without the player saying so, which was noticed late.
        episode == Episode.STALL || previous is Signal.Playing -> stalled(stallStart ?: (now - STALL_TEXT_MS), now)
        else -> wakingUp(buffering, now)
    }

    /** The only sentence that outlasts the first frame: on a fast network nobody could read it otherwise. */
    private fun told(start: Long, now: Long) =
        Prompt("S11ok", Scrim.TEXT, Figure.LOOP, fixed(TextId.BOUND), nextAtMs = next(start, now, BOUND_TEXT_MS))

    /** The loader alone first: most of the time the picture is there before anybody could read. */
    private fun wakingUp(buffering: Boolean, now: Long): Prompt {
        episode = Episode.WAKE
        val start = wakeStart ?: now.also { wakeStart = it }
        val speaks = said || now - start >= WAKE_TEXT_MS
        return Prompt(
            if (buffering) "S4" else "S3",
            Scrim.TEXT,
            Figure.LOOP,
            title = if (speaks) fixed(if (buffering) TextId.BUFFERING else TextId.CONNECTING) else null,
            nextAtMs = if (speaks) null else start + WAKE_TEXT_MS,
        )
    }

    private fun playing(since: Long?, now: Long): Prompt {
        val start = boundStart
        if (episode == Episode.BIND && start != null && now - start < BOUND_TEXT_MS) return told(start, now)
        // A new start of the stream inside a stall is the same wait for the viewer.
        if (since != null) return stalled(stallStart ?: since, now)
        startOver()
        return Prompt(null, Scrim.NONE)
    }

    private fun stalled(start: Long, now: Long): Prompt {
        episode = Episode.STALL
        stallStart = start
        val next = next(start, now, LOADER_DELAY_MS, STALL_TEXT_MS)
        return when {
            now - start >= STALL_TEXT_MS -> Prompt("S7", Scrim.TEXT, Figure.LOOP, fixed(TextId.BUFFERING))
            now - start >= LOADER_DELAY_MS -> Prompt("S6", Scrim.SOFT, Figure.LOOP, nextAtMs = next)
            else -> Prompt(null, Scrim.NONE, nextAtMs = next)
        }
    }

    private fun waiting(signal: Signal.Waiting, previous: Signal, now: Long): Prompt {
        episode = Episode.FAIL
        kind = signal.kind
        if (failStart == null) failStart = now
        val n = signal.seconds
        countdown = when {
            // The screen was off or the process new, so the wait may have begun long ago.
            previous == Signal.Blank -> Countdown(n, null, countdown.round + 1)
            previous !is Signal.Waiting || n > countdown.n -> Countdown(n, n, countdown.round + 1)
            else -> countdown.copy(n = n)
        }
        val prompt = failed(now).copy(line1 = Text.Retry(n))
        return if (kind.person) prompt else prompt.copy(figure = Figure.COUNT, countdown = countdown)
    }

    /** What stays on the screen from the first failure until the picture is back. */
    private fun failed(now: Long): Prompt {
        val start = failStart ?: now
        return Prompt(
            "S8",
            fade(now - start),
            Figure.QUIET,
            fixed(kind.title),
            // Do not tell the viewer to wait for something a person has to fix.
            line2 = if (kind.person) null else fixed(TextId.NO_ACTION),
            nextAtMs = next(start, now, FADE1_MS, FADE2_MS, SOLID_MS),
        )
    }

    private fun keyTrouble(previous: Signal, now: Long): Prompt {
        episode = Episode.NONE
        val start = keyStart.takeIf { previous == Signal.KeyTrouble } ?: now
        keyStart = start
        val nextShift = ((now - start) / LATE_MS + 1) * LATE_MS
        return Prompt(
            "S10",
            fade(now - start),
            Figure.QUIET,
            fixed(TextId.KEYSTORE),
            fixed(TextId.KEYSTORE_HELP_1),
            fixed(TextId.KEYSTORE_HELP_2),
            LineStyle.HINT,
            nextAtMs = next(start, now, FADE1_MS, FADE2_MS, SOLID_MS, nextShift),
        )
    }

    private fun age(signal: Signal, now: Long): Long {
        val start = when {
            signal == Signal.KeyTrouble -> keyStart
            episode == Episode.FAIL -> failStart
            else -> null
        }
        return now - (start ?: now)
    }

    /** A picture that has been still for long gives way step by step. */
    private fun fade(age: Long): Scrim = when {
        age >= SOLID_MS -> Scrim.SOLID
        age >= FADE2_MS -> Scrim.FADE2
        age >= FADE1_MS -> Scrim.FADE1
        else -> Scrim.TEXT
    }

    private fun next(start: Long, now: Long, vararg offsets: Long): Long? =
        offsets.map { start + it }.filter { it > now }.minOrNull()

    private fun fixed(id: TextId) = Text.Fixed(id)

    /** Equal for two signals that only differ in numbers. */
    private val Signal.state: Any get() = if (this is Signal.Opening) this else javaClass

    private companion object {
        const val LOADER_DELAY_MS = 1_500L
        const val STALL_TEXT_MS = 4_000L
        const val WAKE_TEXT_MS = 1_600L
        const val BOUND_TEXT_MS = 3_000L
        const val FADE1_MS = 60_000L
        const val FADE2_MS = 90_000L
        const val SOLID_MS = 120_000L
        const val LATE_MS = 600_000L
    }
}
