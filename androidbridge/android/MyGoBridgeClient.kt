package dev.mygo

import android.content.ComponentName
import android.content.Context
import android.content.Intent
import android.content.ServiceConnection
import android.os.Binder
import android.os.IBinder
import android.os.Parcel
import android.os.ParcelFileDescriptor
import android.os.Parcelable
import android.system.Os
import android.system.OsConstants
import java.io.FileDescriptor
import java.io.IOException
import java.util.concurrent.CountDownLatch
import java.util.concurrent.TimeUnit

/** Wire constants shared by BridgeService (server) and MyGoBridgeClient (client). */
object MyGoBridgeProtocol {
    const val ACTION_BRIDGE = "com.yuanzhe.easytiermygo.action.MYGO_NETBRIDGE"
    const val HUB_PACKAGE = "com.yuanzhe.easytiermygo"
    const val HUB_SERVICE = "com.yuanzhe.easytiermygo.BridgeService"
    const val INTERFACE_DESCRIPTOR = "com.yuanzhe.easytiermygo.IMyGoNetBridge"
    const val TX_OPEN_SOCKETPAIR = IBinder.FIRST_CALL_TRANSACTION
}

/**
 * Reusable server-side Binder for Easytier-MyGo's BridgeService.
 * Verifies Binder.getCallingUid() against MyGoCertAllowlist, rejects oneway
 * calls without a reply Parcel, creates an AF_UNIX SOCK_STREAM Os.socketpair
 * (zero localhost TCP ports), hands one detached FD to Go's bridge.Server.ServeConn,
 * and returns the peer FD to the caller without leaking descriptors on error.
 */
class MyGoBridgeBinder(
    private val context: Context,
    private val onAccepted: (fd: Int, callerUid: Int, callerPackage: String) -> Unit,
) : Binder() {
    override fun onTransact(code: Int, data: Parcel, reply: Parcel?, flags: Int): Boolean {
        if (code != MyGoBridgeProtocol.TX_OPEN_SOCKETPAIR) {
            return super.onTransact(code, data, reply, flags)
        }
        // Reject FLAG_ONEWAY calls that supply no reply Parcel before allocating FDs.
        if (reply == null) {
            return false
        }
        data.enforceInterface(MyGoBridgeProtocol.INTERFACE_DESCRIPTOR)
        val callingUid = Binder.getCallingUid()
        val callerPkg = MyGoCertAllowlist.verifyCallingUid(context, callingUid)
            ?: throw SecurityException("BridgeService rejects unauthorized caller UID $callingUid")

        val fd0 = FileDescriptor()
        val fd1 = FileDescriptor()
        Os.socketpair(OsConstants.AF_UNIX, OsConstants.SOCK_STREAM, 0, fd0, fd1)

        var serverPfd: ParcelFileDescriptor? = null
        var clientPfd: ParcelFileDescriptor? = null
        var detachedServerFd = -1
        var acceptedOk = false
        try {
            try {
                serverPfd = ParcelFileDescriptor.dup(fd0)
                clientPfd = ParcelFileDescriptor.dup(fd1)
            } finally {
                runCatching { Os.close(fd0) }
                runCatching { Os.close(fd1) }
            }

            val sp = checkNotNull(serverPfd)
            val cp = checkNotNull(clientPfd)
            detachedServerFd = sp.detachFd()
            onAccepted(detachedServerFd, callingUid, callerPkg)
            acceptedOk = true
            reply.writeNoException()
            reply.writeInt(1)
            cp.writeToParcel(reply, Parcelable.PARCELABLE_WRITE_RETURN_VALUE)
        } catch (t: Throwable) {
            if (!acceptedOk && detachedServerFd >= 0) {
                runCatching { ParcelFileDescriptor.adoptFd(detachedServerFd).close() }
            }
            throw t
        } finally {
            if (detachedServerFd < 0) {
                runCatching { serverPfd?.close() }
            }
            runCatching { clientPfd?.close() }
        }
        return true
    }
}

/**
 * Client helper that binds Easytier-MyGo's exported BridgeService with
 * BIND_AUTO_CREATE (zero latency return when Easytier-MyGo is not installed)
 * and acquires detached AF_UNIX socketpair FDs for Go's androidbridge.ConnFromFD.
 */
class MyGoBridgeClient(private val context: Context) {
    private val stateLock = Any()
    private val bindLock = Any()
    private var binder: IBinder? = null
    private var connection: ServiceConnection? = null

    /**
     * Opens one fresh AF_UNIX socketpair FD connected to Easytier-MyGo's BridgeService.
     * Returns the detached native file descriptor (>= 0), or throws IOException when unavailable.
     */
    @Throws(IOException::class)
    fun openBridgeFd(timeoutMs: Long = 3000L): Int {
        if (!MyGoCertAllowlist.verifyPackage(context, MyGoBridgeProtocol.HUB_PACKAGE)) {
            throw IOException("Easytier-MyGo hub package not installed or unauthorized")
        }
        val remote = ensureBound(timeoutMs)
            ?: throw IOException("Easytier-MyGo BridgeService unavailable")

        val data = Parcel.obtain()
        val reply = Parcel.obtain()
        try {
            data.writeInterfaceToken(MyGoBridgeProtocol.INTERFACE_DESCRIPTOR)
            if (!remote.transact(MyGoBridgeProtocol.TX_OPEN_SOCKETPAIR, data, reply, 0)) {
                throw IOException("BridgeService transact failed")
            }
            reply.readException()
            if (reply.readInt() == 0) {
                throw IOException("BridgeService returned no socketpair FD")
            }
            val pfd = ParcelFileDescriptor.CREATOR.createFromParcel(reply)
            return pfd.detachFd()
        } catch (t: Throwable) {
            if (t is IOException) throw t
            throw IOException("openBridgeFd failed: ${t.message}", t)
        } finally {
            data.recycle()
            reply.recycle()
        }
    }

    /** Unbinds any active ServiceConnection to Easytier-MyGo. */
    fun close() {
        val oldConn: ServiceConnection? = synchronized(stateLock) {
            val prev = connection
            connection = null
            binder = null
            prev
        }
        safeUnbind(oldConn)
    }

    private fun ensureBound(timeoutMs: Long): IBinder? {
        synchronized(stateLock) {
            val existing = binder
            if (existing != null && existing.isBinderAlive) {
                return existing
            }
        }
        // Serialize rebind attempts so concurrent callers never leak parallel ServiceConnections.
        synchronized(bindLock) {
            synchronized(stateLock) {
                val existing = binder
                if (existing != null && existing.isBinderAlive) {
                    return existing
                }
            }
            // Always unbind any stale prior ServiceConnection before creating a new one.
            val staleConn: ServiceConnection? = synchronized(stateLock) {
                val prev = connection
                connection = null
                binder = null
                prev
            }
            safeUnbind(staleConn)

            val latch = CountDownLatch(1)
            lateinit var conn: ServiceConnection
            conn = object : ServiceConnection {
                override fun onServiceConnected(name: ComponentName?, service: IBinder?) {
                    synchronized(stateLock) {
                        if (connection === conn) {
                            binder = service
                        }
                    }
                    latch.countDown()
                }

                override fun onServiceDisconnected(name: ComponentName?) {
                    synchronized(stateLock) {
                        if (connection === conn) {
                            binder = null
                        }
                    }
                }

                override fun onBindingDied(name: ComponentName?) {
                    val dead: ServiceConnection? = synchronized(stateLock) {
                        if (connection === conn) {
                            connection = null
                            binder = null
                            conn
                        } else {
                            null
                        }
                    }
                    safeUnbind(dead)
                }
            }

            synchronized(stateLock) {
                connection = conn
            }
            val intent = Intent(MyGoBridgeProtocol.ACTION_BRIDGE).apply {
                setClassName(MyGoBridgeProtocol.HUB_PACKAGE, MyGoBridgeProtocol.HUB_SERVICE)
            }
            val ok = try {
                context.bindService(intent, conn, Context.BIND_AUTO_CREATE)
            } catch (_: Throwable) {
                false
            }
            if (!ok) {
                synchronized(stateLock) {
                    if (connection === conn) {
                        connection = null
                        binder = null
                    }
                }
                safeUnbind(conn)
                return null
            }

            latch.await(timeoutMs, TimeUnit.MILLISECONDS)
            val resolved = synchronized(stateLock) {
                val b = binder
                if (b != null && b.isBinderAlive) {
                    b
                } else {
                    if (connection === conn) {
                        connection = null
                        binder = null
                    }
                    null
                }
            }
            if (resolved == null) {
                safeUnbind(conn)
            }
            return resolved
        }
    }

    private fun safeUnbind(conn: ServiceConnection?) {
        if (conn == null) return
        try {
            context.unbindService(conn)
        } catch (_: Throwable) {
        }
    }
}
