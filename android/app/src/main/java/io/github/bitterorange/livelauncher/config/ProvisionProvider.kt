package io.github.bitterorange.livelauncher.config

import android.content.ContentProvider
import android.content.ContentValues
import android.database.Cursor
import android.database.MatrixCursor
import android.net.Uri
import io.github.bitterorange.livelauncher.App

/**
 * Tells `adb shell content query .../status` whether this television is bound
 * and which device it is, so that it can be bound without the screen. The
 * manifest restricts every caller to holders of DUMP.
 */
class ProvisionProvider : ContentProvider() {
    override fun onCreate(): Boolean = true

    override fun query(
        uri: Uri,
        projection: Array<out String>?,
        selection: String?,
        selectionArgs: Array<out String>?,
        sortOrder: String?,
    ): Cursor? {
        if (uri.path != "/status") return null
        val app = requireContext().applicationContext as App
        // Empty while the keystore does not answer.
        val identity = runCatching { app.deviceKey.identity() }.getOrNull()
        return MatrixCursor(arrayOf("state", "device", "check_code")).apply {
            addRow(arrayOf(app.binding().name.lowercase(), identity?.id.orEmpty(), identity?.checkCode.orEmpty()))
        }
    }

    override fun getType(uri: Uri): String? = null
    override fun insert(uri: Uri, values: ContentValues?): Uri? = null
    override fun delete(uri: Uri, selection: String?, selectionArgs: Array<out String>?): Int = 0
    override fun update(uri: Uri, values: ContentValues?, selection: String?, selectionArgs: Array<out String>?): Int = 0
}
