package io.github.bitterorange.livelauncher.home

import io.github.bitterorange.livelauncher.adb.ShellResult
import java.io.IOException

/** Why the home screen was not changed. Nothing is left half done. */
internal enum class SwitchProblem { NOT_A_LAUNCHER, UNKNOWN_DEVICE, WIFI_AT_RISK, FAILED, FAILED_AND_STUCK }

internal class SwitchException(val problem: SwitchProblem) : Exception(problem.name)

/**
 * Turns the stock home screen off and on again. These are all commands that this
 * app ever sends to adb, and a person starts each run; see AGENTS.md.
 */
internal class HomeSwitch(private val app: String, private val shell: (String) -> ShellResult) {
    fun isStockDisabled(): Boolean = STOCK_HOME in packages("-d")

    /**
     * [acceptWifiRisk] skips the check that keeps the television from losing its
     * network: the setup wizard may own the stored Wi-Fi.
     */
    fun disable(acceptWifiRisk: Boolean) {
        val installed = packages("")
        if (STOCK_HOME !in installed) throw SwitchException(SwitchProblem.UNKNOWN_DEVICE)
        if (app !in run("cmd package query-activities --brief --components $HOME_INTENT")) {
            throw SwitchException(SwitchProblem.NOT_A_LAUNCHER)
        }
        if (!acceptWifiRisk && SETUP_WIZARD in installed && SETUP_WIZARD in run("dumpsys wifi | grep -o 'cname=[^ ]*' | sort -u")) {
            throw SwitchException(SwitchProblem.WIFI_AT_RISK)
        }
        val before = packages("-d")
        try {
            // The stock home screen goes last: without it the setup wizard would take over.
            for (name in ORDER) {
                if (name !in installed || name in before) continue
                run("pm disable-user --user 0 $name")
                if (name !in packages("-d")) throw IOException("$name is still enabled")
            }
            if (app !in run("cmd package resolve-activity --brief $HOME_INTENT")) throw IOException("another home screen")
        } catch (error: IOException) {
            // Without the stock home screen the setup wizard has to stay off.
            val restored = STOCK_HOME !in before && runCatching { enable(ORDER.filter { it in installed && it !in before }) }.isSuccess
            throw SwitchException(if (restored) SwitchProblem.FAILED else SwitchProblem.FAILED_AND_STUCK).initCause(error)
        }
    }

    /** A change that was cut off, for example by losing the Wi-Fi. */
    fun isHalfDone(): Boolean {
        val installed = packages("")
        val disabled = packages("-d")
        return ORDER.filter { it in installed }.map { it in disabled }.distinct().size > 1
    }

    fun restore() {
        try {
            val installed = packages("")
            enable(ORDER.filter { it in installed })
        } catch (error: IOException) {
            throw SwitchException(SwitchProblem.FAILED_AND_STUCK).initCause(error)
        }
    }

    /** The stock home screen comes first, and without it nothing else, for the same reason. */
    private fun enable(names: List<String>) {
        for (name in names.reversed()) run("pm enable $name")
        if (packages("-d").any { it in names }) throw IOException("a package is still disabled")
    }

    private fun packages(filter: String): Set<String> =
        run("pm list packages --user 0 $filter".trim()).lines().map { it.trim().removePrefix("package:") }.toSet()

    private fun run(command: String): String {
        val result = shell(command)
        if (result.code != 0) throw IOException("exit code ${result.code}")
        return result.output
    }

    companion object {
        const val STOCK_HOME = "com.google.android.apps.tv.launcherx"
        const val SETUP_WIZARD = "com.google.android.tungsten.setupwraith"
        private const val HOME_INTENT = "-a android.intent.action.MAIN -c android.intent.category.HOME"
        private val ORDER = listOf("com.google.android.audioproxy", SETUP_WIZARD, STOCK_HOME)

        /** For a computer with adb. Each stops at the first failure. */
        val DISABLE_COMMAND = ORDER.joinToString(" && ", "adb shell \"", "\"") { "pm disable-user --user 0 $it" }
        val RESTORE_COMMAND = ORDER.reversed().joinToString(" && ", "adb shell \"", "\"") { "pm enable $it" }
    }
}
