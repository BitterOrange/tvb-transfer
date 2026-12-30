package io.github.bitterorange.livelauncher.recovery

import android.os.Process
import java.io.File
import kotlin.system.exitProcess

/**
 * Leaves a short note and ends the process. As the HOME app it is then started
 * again by the system. The platform handler is skipped on purpose: it would
 * clear this app's preferred-HOME entry and could show a dialog.
 */
class CrashHandler(private val note: File, private val versionName: String) : Thread.UncaughtExceptionHandler {
    override fun uncaughtException(thread: Thread, error: Throwable) {
        try {
            note.writeText(describe(error, versionName))
        } catch (_: Throwable) {
            // Nothing may keep the process from ending.
        } finally {
            Process.killProcess(Process.myPid())
            exitProcess(10)
        }
    }

    companion object {
        /** Types and code positions only: messages may contain addresses. */
        fun describe(error: Throwable, versionName: String): String = buildString {
            appendLine("version $versionName")
            for (cause in generateSequence(error) { it.cause }.take(5)) {
                appendLine(cause.javaClass.name)
                cause.stackTrace.take(12).forEach { appendLine("  ${it.className}.${it.methodName}:${it.lineNumber}") }
            }
        }
    }
}
