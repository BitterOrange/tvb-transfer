package io.github.bitterorange.livelauncher.ui

import android.content.Context
import android.net.ConnectivityManager
import android.net.NetworkCapabilities
import android.os.Build
import androidx.annotation.OptIn
import androidx.media3.common.util.UnstableApi
import io.github.bitterorange.livelauncher.App
import io.github.bitterorange.livelauncher.BuildConfig
import io.github.bitterorange.livelauncher.R
import io.github.bitterorange.livelauncher.player.AudioTrack
import io.github.bitterorange.livelauncher.player.PlaybackController
import java.time.ZonedDateTime
import java.time.format.DateTimeFormatter

/** For a photo that the family passes on, so it names neither the server nor this device. */
@OptIn(UnstableApi::class)
fun diagnostics(app: App, controller: PlaybackController?): String = buildString {
    appendLine("${app.getString(R.string.app_full_name)} ${BuildConfig.VERSION_NAME}（${BuildConfig.APPLICATION_ID}）")
    appendLine("系统：Android ${Build.VERSION.RELEASE} / SDK ${Build.VERSION.SDK_INT} / ${Build.DISPLAY}")
    appendLine("电视时间：${ZonedDateTime.now().format(DateTimeFormatter.ofPattern("yyyy-MM-dd HH:mm:ss xxx"))}")
    appendLine("网络：${network(app)}")
    if (controller == null) {
        appendLine("播放：安全模式，播放器未启动")
    } else {
        appendLine("播放：${controller.status}")
        controller.player?.videoFormat?.let { appendLine("画面：${it.width}×${it.height} ${it.codecs.orEmpty()}") }
        controller.audioTracks().forEach {
            val marks = listOfNotNull("默认".takeIf { _ -> it.isDefault }, "正在播放".takeIf { _ -> it == controller.selectedAudio() })
            appendLine("${it.describe(app)} ${marks.joinToString("、")}")
        }
        appendLine("最近错误：${controller.lastErrorSummary.ifEmpty { "无" }}")
    }
    appendLine("未完成启动次数：${app.state.crashes.unfinishedStarts}")
    val note = runCatching { app.crashNote.readLines().take(8).joinToString("\n") }.getOrNull()
    append("最近崩溃：${note ?: "无"}")
}

private fun network(context: Context): String {
    val manager = context.getSystemService(ConnectivityManager::class.java)
    val capabilities = manager.getNetworkCapabilities(manager.activeNetwork) ?: return "未连接"
    val kind = when {
        capabilities.hasTransport(NetworkCapabilities.TRANSPORT_ETHERNET) -> "有线"
        capabilities.hasTransport(NetworkCapabilities.TRANSPORT_WIFI) -> "Wi-Fi"
        else -> "其他"
    }
    val online = capabilities.hasCapability(NetworkCapabilities.NET_CAPABILITY_VALIDATED)
    return if (online) "$kind，可上网" else "$kind，不能上网"
}

/** The name of the track, as far as the stream gives one. */
fun AudioTrack.describe(context: Context): String {
    val details = listOf(label, language).filter { it.isNotEmpty() }.joinToString(" · ")
    return context.getString(R.string.audio_track, index + 1) + if (details.isEmpty()) "" else "：$details"
}
