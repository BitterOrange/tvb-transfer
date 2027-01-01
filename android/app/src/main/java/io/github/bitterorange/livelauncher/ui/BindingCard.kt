package io.github.bitterorange.livelauncher.ui

import android.graphics.Bitmap
import android.graphics.Color
import com.google.zxing.BarcodeFormat
import com.google.zxing.qrcode.QRCodeWriter
import io.github.bitterorange.livelauncher.device.DeviceIdentity
import kotlin.math.roundToInt
import okhttp3.HttpUrl

/** What a phone needs to bind this television. Takes a moment to make, so not on the main thread. */
class BindingCard(origin: HttpUrl, val identity: DeviceIdentity, density: Float) {
    val url: String = origin.newBuilder().encodedPath("/bind").addQueryParameter("d", identity.id).build().toString()

    /** One for the binding screen and one for the menu, because scaling would blur the edges. */
    val code: Bitmap = qrCode(url, (280 * density).roundToInt())
    val smallCode: Bitmap = qrCode(url, (200 * density).roundToInt())

    /** In two groups, as on the phone. */
    val checkCode: String = identity.checkCode.chunked(3).joinToString(" ")
}

/** As wide as the view that shows it, in pixels. Includes the white margin that readers need. */
fun qrCode(text: String, size: Int): Bitmap {
    val matrix = QRCodeWriter().encode(text, BarcodeFormat.QR_CODE, size, size)
    val pixels = IntArray(size * size) { if (matrix[it % size, it / size]) Color.BLACK else Color.WHITE }
    return Bitmap.createBitmap(pixels, size, size, Bitmap.Config.ARGB_8888)
}
