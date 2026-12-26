package dev.mygo

import android.app.Service
import android.content.Intent
import android.os.Binder
import android.os.IBinder
import android.os.ParcelFileDescriptor
import android.os.Process

/** Exercise the SDK socketpair binder in a separate process of the test application. */
class RemoteBridgeFixture : Service() {
    override fun onBind(intent: Intent): IBinder = MyGoBridgeBinder(this) { fd, uid, pkg ->
        check(Binder.getCallingPid() != Process.myPid() && uid == Process.myUid() && pkg == packageName)
        val out = ParcelFileDescriptor.AutoCloseOutputStream(ParcelFileDescriptor.adoptFd(fd))
        // The callback has claimed ownership, so no failure may escape to the Binder.
        runCatching { out.use { it.write(42) } }
    }
}
