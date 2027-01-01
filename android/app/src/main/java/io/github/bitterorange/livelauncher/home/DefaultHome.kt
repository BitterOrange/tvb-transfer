package io.github.bitterorange.livelauncher.home

import android.content.Context
import android.content.Intent
import android.content.pm.PackageManager

/**
 * Whether the HOME key leads to this app. Without an answer it counts as the
 * home screen, which nobody can leave.
 */
fun isDefaultHome(context: Context): Boolean {
    val home = Intent(Intent.ACTION_MAIN).addCategory(Intent.CATEGORY_HOME)
    val found = try {
        context.packageManager.resolveActivity(home, PackageManager.MATCH_DEFAULT_ONLY)
    } catch (_: RuntimeException) {
        null // The system did not answer.
    }
    return found == null || found.activityInfo.packageName == context.packageName
}
