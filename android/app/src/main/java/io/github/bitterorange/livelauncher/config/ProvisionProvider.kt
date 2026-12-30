package io.github.bitterorange.livelauncher.config

import android.content.ContentProvider
import android.content.ContentValues
import android.database.Cursor
import android.database.MatrixCursor
import android.net.Uri
import android.os.ParcelFileDescriptor
import io.github.bitterorange.livelauncher.App
import java.io.ByteArrayOutputStream
import java.io.FileNotFoundException
import java.io.IOException
import java.io.InputStream
import kotlin.concurrent.thread

/**
 * Accepts the server configuration from `adb shell content write`, which reads
 * standard input, so the password never appears in a command line, an Intent or
 * a log. The manifest restricts every caller to holders of DUMP. Nothing stored
 * can be read back; `content query .../status` only tells whether it worked.
 */
class ProvisionProvider : ContentProvider() {
    @Volatile private var lastResult = "none"
    @Volatile private var running: Thread? = null

    override fun onCreate(): Boolean = true

    override fun openFile(uri: Uri, mode: String): ParcelFileDescriptor {
        if (uri.path != "/config" || !mode.startsWith("w")) throw FileNotFoundException("unsupported")
        val (input, output) = ParcelFileDescriptor.createReliablePipe()
        lastResult = "pending"
        running = thread(name = "provision") {
            lastResult = ParcelFileDescriptor.AutoCloseInputStream(input).use(::accept)
        }
        return output
    }

    internal fun accept(stream: InputStream): String = try {
        val config = ConfigParser.parseJson(readLimited(stream))
        (requireContext().applicationContext as App).saveConfig(config)
        "ok"
    } catch (error: ConfigException) {
        "rejected:${error.problem.name}"
    } catch (error: Exception) {
        // Class name only: messages may quote the input.
        "failed:${error.javaClass.simpleName}"
    }

    override fun query(
        uri: Uri,
        projection: Array<out String>?,
        selection: String?,
        selectionArgs: Array<out String>?,
        sortOrder: String?,
    ): Cursor? {
        if (uri.path != "/status") return null
        // The writing command does not wait for the result, but this caller does,
        // and meanwhile keeps the process from being frozen or killed.
        running?.join(WAIT_MS)
        val stored = when ((requireContext().applicationContext as App).configStore.load()) {
            is StoredConfig.Ready -> "ready"
            is StoredConfig.PasswordLost -> "password_lost"
            is StoredConfig.Unavailable -> "unavailable"
            StoredConfig.Missing -> "missing"
        }
        return MatrixCursor(arrayOf("last_write", "stored")).apply { addRow(arrayOf(lastResult, stored)) }
    }

    override fun getType(uri: Uri): String? = null
    override fun insert(uri: Uri, values: ContentValues?): Uri? = null
    override fun delete(uri: Uri, selection: String?, selectionArgs: Array<out String>?): Int = 0
    override fun update(uri: Uri, values: ContentValues?, selection: String?, selectionArgs: Array<out String>?): Int = 0

    internal companion object {
        private const val WAIT_MS = 20_000L

        /** Stops one byte past the limit, which the parser then rejects. */
        @Throws(IOException::class)
        fun readLimited(stream: InputStream): ByteArray {
            val result = ByteArrayOutputStream()
            val buffer = ByteArray(1024)
            while (result.size() <= ConfigParser.MAX_BYTES) {
                val count = stream.read(buffer)
                if (count < 0) break
                result.write(buffer, 0, count)
            }
            return result.toByteArray()
        }
    }
}
