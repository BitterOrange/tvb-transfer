package io.github.bitterorange.livelauncher.ui

import android.graphics.Bitmap
import android.graphics.Color
import com.google.zxing.BarcodeFormat
import com.google.zxing.qrcode.QRCodeWriter
import io.github.bitterorange.livelauncher.device.DeviceIdentity
import okhttp3.HttpUrl

/** What a phone needs to bind this television. Takes a moment to make, so not on the main thread. */
class BindingCard(origin: HttpUrl, val identity: DeviceIdentity) {
    val url: String = origin.newBuilder().encodedPath("/bind").addQueryParameter("d", identity.id).build().toString()
    val code: Bitmap = qrCode(url)

    /** In two groups, as on the phone. */
    val checkCode: String = identity.checkCode.chunked(3).joinToString(" ")
}

/** Includes the white margin that readers need. */
fun qrCode(text: String): Bitmap {
    val matrix = QRCodeWriter().encode(text, BarcodeFormat.QR_CODE, QR_SIZE, QR_SIZE)
    val pixels = IntArray(QR_SIZE * QR_SIZE) { if (matrix[it % QR_SIZE, it / QR_SIZE]) Color.BLACK else Color.WHITE }
    return Bitmap.createBitmap(pixels, QR_SIZE, QR_SIZE, Bitmap.Config.ARGB_8888)
}

private const val QR_SIZE = 560
