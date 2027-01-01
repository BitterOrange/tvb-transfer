package io.github.bitterorange.livelauncher.home

import android.app.Notification
import android.app.NotificationChannel
import android.app.NotificationManager
import android.app.Service
import android.content.Context
import android.content.Intent
import android.content.pm.ServiceInfo
import android.os.IBinder
import io.github.bitterorange.livelauncher.R

/**
 * Android freezes apps in the background; this keeps the phone page answering.
 * It must be in the foreground once before it may stop, or Android ends the app.
 */
class HomeSetupService : Service() {
    override fun onBind(intent: Intent?): IBinder? = null

    override fun onStartCommand(intent: Intent?, flags: Int, startId: Int): Int {
        val title = getString(R.string.home_notification)
        getSystemService(NotificationManager::class.java)
            .createNotificationChannel(NotificationChannel(CHANNEL, title, NotificationManager.IMPORTANCE_LOW))
        val notification = Notification.Builder(this, CHANNEL).setSmallIcon(R.drawable.ic_stat_mark).setContentTitle(title).build()
        startForeground(1, notification, ServiceInfo.FOREGROUND_SERVICE_TYPE_SPECIAL_USE)
        started = this
        if (!wanted) stopSelf()
        // Without its session, after a crash, the service has no purpose.
        return START_NOT_STICKY
    }

    override fun onDestroy() {
        if (started === this) started = null
    }

    /** Main thread only. */
    companion object {
        private const val CHANNEL = "home-setup"
        private var wanted = false
        private var started: HomeSetupService? = null

        fun start(context: Context) {
            wanted = true
            context.startForegroundService(Intent(context, HomeSetupService::class.java))
        }

        fun stop() {
            wanted = false
            started?.stopSelf()
        }
    }
}
