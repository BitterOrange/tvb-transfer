package io.github.bitterorange.livelauncher.adb

import android.content.Context
import android.net.nsd.NsdManager
import android.net.nsd.NsdServiceInfo
import java.io.Closeable
import java.net.InetAddress
import java.net.NetworkInterface
import java.util.concurrent.ConcurrentHashMap

/**
 * Finds the changing ports of this device's wireless debugging. The pairing port
 * exists only while the system settings show a code.
 */
internal class AdbPorts(context: Context) : Closeable {
    private val manager = context.getSystemService(NsdManager::class.java)
    private val executor = context.mainExecutor
    private val pairingServices = Services("_adb-tls-pairing._tcp")
    private val connectServices = Services("_adb-tls-connect._tcp")

    /** Usually one. An outdated or false announcement can add others, so try them all. */
    val pairing: List<Int> get() = pairingServices.all
    val connect: List<Int> get() = connectServices.all

    override fun close() {
        pairingServices.stop()
        connectServices.stop()
    }

    private inner class Services(type: String) : NsdManager.DiscoveryListener {
        private val ports = ConcurrentHashMap<String, Int>()
        private val watches = HashMap<String, NsdManager.ServiceInfoCallback>()
        private var stopped = false

        val all: List<Int> get() = ports.values.distinct()

        init {
            manager.discoverServices(type, NsdManager.PROTOCOL_DNS_SD, null as android.net.Network?, executor, this)
        }

        fun stop() {
            stopped = true
            runCatching { manager.stopServiceDiscovery(this) }
            watches.values.forEach { runCatching { manager.unregisterServiceInfoCallback(it) } }
            watches.clear()
            ports.clear()
        }

        override fun onServiceFound(found: NsdServiceInfo) {
            val name = found.serviceName
            if (stopped || name in watches) return
            val watch = object : NsdManager.ServiceInfoCallback {
                override fun onServiceUpdated(info: NsdServiceInfo) {
                    if (stopped) return
                    // Other televisions and phones in this network are none of our business.
                    if (info.hostAddresses.any(::isOwn)) ports[name] = info.port else ports.remove(name)
                }

                override fun onServiceLost() {
                    ports.remove(name)
                }

                override fun onServiceInfoCallbackRegistrationFailed(errorCode: Int) {
                    watches.remove(name)
                }

                override fun onServiceInfoCallbackUnregistered() = Unit
            }
            watches[name] = watch
            manager.registerServiceInfoCallback(found, executor, watch)
        }

        override fun onServiceLost(lost: NsdServiceInfo) {
            watches.remove(lost.serviceName)?.let { runCatching { manager.unregisterServiceInfoCallback(it) } }
            ports.remove(lost.serviceName)
        }

        override fun onDiscoveryStarted(type: String) = Unit
        override fun onDiscoveryStopped(type: String) = Unit
        override fun onStartDiscoveryFailed(type: String, errorCode: Int) = Unit
        override fun onStopDiscoveryFailed(type: String, errorCode: Int) = Unit
    }

    private fun isOwn(address: InetAddress) =
        runCatching { NetworkInterface.getByInetAddress(address) != null }.getOrDefault(false)
}
