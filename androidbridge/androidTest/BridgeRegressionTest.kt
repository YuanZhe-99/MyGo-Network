package dev.mygo

import android.app.Application
import android.content.ComponentName
import android.content.Context
import android.content.ContextWrapper
import android.content.Intent
import android.content.ServiceConnection
import android.content.pm.ProviderInfo
import android.os.Binder
import android.os.Bundle
import android.os.Parcel
import android.os.ParcelFileDescriptor
import android.os.Parcelable
import android.system.Os
import android.system.OsConstants
import android.system.StructPollfd
import android.util.AtomicFile
import androidx.test.platform.app.InstrumentationRegistry
import java.io.File
import java.util.concurrent.CountDownLatch
import java.util.concurrent.FutureTask
import java.util.concurrent.TimeUnit
import java.util.concurrent.atomic.AtomicInteger
import org.junit.Assert.*
import org.junit.Test
import org.json.JSONObject

/** Device tests use a private directory and count actual connection releases. */
class BridgeRegressionTest {
    private val app = InstrumentationRegistry.getInstrumentation().targetContext

    private val installation = MyGoCertAllowlist.Installation(1, 1L, 1L, setOf("fixture"))

    /** An update during binding must not send any transaction to the replaced service. */
    @Test fun bindingRejectsReplacedInstallation() {
        var current = installation
        val attempts = AtomicInteger()
        val server = object : Binder() {
            override fun onTransact(code: Int, data: Parcel, reply: Parcel?, flags: Int): Boolean {
                attempts.incrementAndGet()
                return false
            }
        }
        val ctx = object : ContextWrapper(app) {
            override fun bindService(service: Intent, conn: ServiceConnection, flags: Int): Boolean {
                current = current.copy(updated = current.updated + 1)
                conn.onServiceConnected(service.component, server)
                return true
            }
            override fun unbindService(conn: ServiceConnection) = Unit
        }
        val client = MyGoBridgeClient(ctx, 100L, { true }) { current }
        try {
            assertTrue(runCatching { client.openBridgeFd() }.isFailure)
            assertEquals(0, attempts.get())
            assertFalse(client.isBound())
        } finally {
            client.close()
        }
    }

    /** Only the destination is redirected. Android owns binding, dispatch, parceling and unbind. */
    @Test fun remoteBinderDelivery() {
        val binds = AtomicInteger()
        val releases = AtomicInteger()
        val fresh = AtomicInteger()
        val connections = mutableMapOf<ServiceConnection, ServiceConnection>()
        val context = object : ContextWrapper(app) {
            override fun bindService(service: Intent, conn: ServiceConnection, flags: Int): Boolean {
                val target = checkNotNull(service.component)
                val adapter = object : ServiceConnection {
                    override fun onServiceConnected(name: ComponentName, binder: android.os.IBinder) =
                        conn.onServiceConnected(target, binder)
                    override fun onServiceDisconnected(name: ComponentName) = conn.onServiceDisconnected(target)
                    override fun onBindingDied(name: ComponentName) = conn.onBindingDied(target)
                }
                synchronized(connections) { connections[conn] = adapter }
                binds.incrementAndGet()
                return app.bindService(Intent(app, RemoteBridgeFixture::class.java), adapter, flags)
            }
            override fun unbindService(conn: ServiceConnection) {
                app.unbindService(checkNotNull(synchronized(connections) { connections.remove(conn) }))
                releases.incrementAndGet()
            }
        }
        val client = MyGoBridgeClient(context, 100L, { true }) {
            fresh.incrementAndGet()
            installation
        }
        try {
            repeat(2) { cycle ->
                repeat(8) { index ->
                    val fd = ParcelFileDescriptor.adoptFd(client.openBridgeFd(5000L))
                    ParcelFileDescriptor.AutoCloseInputStream(fd).use { stream ->
                        if (index == 7) client.close()
                        assertEquals(42, stream.read())
                        assertEquals(-1, stream.read())
                    }
                }
                client.close()
                assertFalse(client.isBound())
                assertEquals(cycle + 1, binds.get())
                assertEquals(binds.get(), releases.get())
                assertEquals(2 * binds.get(), fresh.get())
            }
        } finally {
            client.close()
        }
    }

    /** Exercise PackageManager's actual signer set under both debug and release policy. */
    @Test fun activeSignerPolicy() {
        val policy = MyGoCertAllowlist
        val current = policy.readActiveCertSha256Set(app.packageManager, app.packageName)
        assertTrue(current.isNotEmpty())
        assertTrue(policy.verifyPackage(app, app.packageName))
        val release = object : ContextWrapper(app) {
            override fun getApplicationInfo() = android.content.pm.ApplicationInfo(app.applicationInfo).apply {
                flags = flags and android.content.pm.ApplicationInfo.FLAG_DEBUGGABLE.inv()
            }
        }
        assertFalse(policy.verifyPackage(release, app.packageName))
        assertFalse(policy.verifyPackage(app, "android"))
        assertNull(policy.verifyCallingUid(app, -1))
        assertNull(policy.verifyCallingUid(app, android.os.Process.SYSTEM_UID))
    }

    /** A dead binding must discard even a recent package result before the next open. */
    @Test fun bindingDeathInvalidatesPackageHint() {
        val reads = AtomicInteger()
        val protocol = MyGoBridgeProtocol
        val ctx = object : ContextWrapper(app) {
            override fun getApplicationContext(): Context = this
            override fun getPackageManager(): android.content.pm.PackageManager {
                reads.incrementAndGet()
                return app.packageManager
            }
            override fun bindService(service: Intent, conn: ServiceConnection, flags: Int): Boolean {
                conn.onBindingDied(service.component)
                return true
            }
            override fun unbindService(conn: ServiceConnection) = Unit
        }
        val client = MyGoBridgeClient(ctx, 100L, { true }) { installation }
        try {
            protocol.isHubInstalled(ctx, true)
            val first = reads.get()
            assertTrue(first > 0)
            protocol.isHubInstalled(ctx)
            assertEquals(first, reads.get())
            assertTrue(runCatching { client.openBridgeFd(1000L) }.isFailure)
            protocol.isHubInstalled(ctx)
            assertTrue(reads.get() > first)
        } finally {
            client.close()
            protocol.invalidateHubInstalledCache()
        }
    }

    /** Count platform calls through the production discovery and trust filters. */
    @Test fun discoveryRequiresEvidenceOfMissingActionIndex() {
        val consensus = MyGoIdentityConsensus
        val self = app.packageName
        val peer = "$self.peer"
        val rejected = "$self.rejected"
        fun provider(pkg: String) = ProviderInfo().apply {
            packageName = pkg
            name = MyGoIdentityProvider::class.java.name
            authority = pkg + consensus.AUTHORITY_SUFFIX
            enabled = true
            exported = true
        }
        val local = provider(self)
        val trusted = provider(peer)
        val untrusted = provider(rejected)
        fun checkDiscovery(
            action: List<ProviderInfo>,
            owner: ProviderInfo?,
            probes: Int,
            scans: Int,
            expected: Set<String> = emptySet(),
            denied: Boolean = false,
        ) {
            var queries = 0
            var resolutions = 0
            var enumerations = 0
            val verified = mutableListOf<String>()
            val result = consensus.discoverProviders(
                self,
                queryAction = {
                    queries++
                    if (denied) throw SecurityException()
                    action
                },
                resolveAuthority = {
                    resolutions++
                    assertEquals(self + consensus.AUTHORITY_SUFFIX, it)
                    owner
                },
                visibleProviders = {
                    enumerations++
                    sequenceOf(
                        local,
                        provider(peer).apply { enabled = false },
                        provider(peer).apply { exported = false },
                        provider(peer).apply { authority = self + consensus.AUTHORITY_SUFFIX },
                        untrusted, trusted, trusted,
                    )
                },
                verifyPackage = {
                    verified.add(it)
                    it == peer
                },
            )
            assertEquals(1, queries)
            assertEquals(probes, resolutions)
            assertEquals(scans, enumerations)
            assertEquals(expected, result)
            if (scans > 0) assertEquals(listOf(rejected, peer), verified)
        }
        checkDiscovery(emptyList(), null, 1, 0)
        checkDiscovery(listOf(local), local, 0, 0)
        checkDiscovery(listOf(local, untrusted), local, 0, 0)
        checkDiscovery(listOf(untrusted), null, 1, 0)
        checkDiscovery(listOf(trusted), local, 0, 0, setOf(peer))
        checkDiscovery(emptyList(), local, 0, 0, denied = true)
        checkDiscovery(emptyList(), provider(peer).apply { authority = local.authority }, 1, 0)
        checkDiscovery(emptyList(), provider(self).apply { authority = trusted.authority }, 1, 0)
        checkDiscovery(emptyList(), provider(self).apply { enabled = false }, 1, 0)
        checkDiscovery(emptyList(), provider(self).apply { exported = false }, 1, 0)
        checkDiscovery(emptyList(), provider(self).apply { name = "OtherProvider" }, 1, 0)
        checkDiscovery(emptyList(), local, 1, 1, setOf(peer))
    }

    /** A restored file must be isolated and listeners must observe external record changes. */
    @Test fun restoredAndExternallyChangedRecord() {
        val dir = java.nio.file.Files.createTempDirectory(app.cacheDir.toPath(), "identity").toFile()
        val ctx = object : ContextWrapper(app) { override fun getFilesDir() = dir }
        val consensus = MyGoIdentityConsensus
        val file = File(dir, consensus.FILE_NAME)
        consensus.invalidateCache()
        val changes = mutableListOf<String>()
        val subscription = consensus.addConvergenceListener { changes.add(it) }
        try {
            val local = consensus.resolveWithDiscovery(ctx, false) { emptySet() }
            changes.clear()
            val other = if (local.nodeId == "1".repeat(16)) "2".repeat(16) else "1".repeat(16)
            val json = JSONObject(file.readText()).put("node_id", other)
            file.writeText(json.toString())
            consensus.invalidateCache()
            consensus.resolveWithDiscovery(ctx, false) { emptySet() }
            assertTrue(changes == listOf(other))
            file.writeText(json.put("self_android_id", "restored").toString())
            consensus.invalidateCache()
            assertNull(consensus.readLocalValid(ctx))
            assertFalse(file.exists())
            assertTrue(File(dir, consensus.FILE_NAME + ".invalid").isFile)
            val recovered = consensus.resolveWithDiscovery(ctx, false) { emptySet() }
            assertEquals(local.nodeId, recovered.nodeId)
            consensus.invalidateCache()
            assertEquals(recovered, consensus.readLocalValid(ctx))
            val future = System.currentTimeMillis() + TimeUnit.HOURS.toMillis(2)
            file.writeText(JSONObject(file.readText()).put("created_at_ms", future).toString())
            consensus.invalidateCache()
            val offer = Bundle().apply {
                putString(consensus.EXTRA_CALLER_NODE_ID, other)
                putLong(consensus.EXTRA_CALLER_CREATED_AT_MS, future - 10000)
            }
            assertEquals(local.nodeId, consensus.handleIncomingCall(ctx, ctx.packageName, offer)?.nodeId)
            consensus.invalidateCache()
            assertEquals(future, consensus.readLocalValid(ctx)?.createdAtMs)
        } finally {
            subscription.close()
            consensus.invalidateCache()
            dir.deleteRecursively()
        }
    }

    /** All terminal callbacks must wake the opener and balance failed registrations. */
    @Test fun failedBindings() {
        for (mode in listOf("timeout", "null", "death", "rejected", "exception")) {
            val releases = AtomicInteger()
            val released = CountDownLatch(1)
            val ctx = object : ContextWrapper(app) {
                override fun bindService(service: Intent, conn: ServiceConnection, flags: Int): Boolean {
                    when (mode) {
                        "null" -> conn.onNullBinding(service.component)
                        "death" -> conn.onBindingDied(service.component)
                        "rejected" -> return false
                        "exception" -> throw SecurityException()
                    }
                    return true
                }
                override fun unbindService(conn: ServiceConnection) {
                    releases.incrementAndGet()
                    released.countDown()
                }
            }
            val client = MyGoBridgeClient(ctx, 100L, { true }) { installation }
            val error = runCatching { client.openBridgeFd(1000L) }.exceptionOrNull()
            assertTrue(error is java.io.IOException)
            assertEquals(mode == "timeout", error is java.net.SocketTimeoutException)
            client.close()
            assertTrue(released.await(2, TimeUnit.SECONDS))
            assertEquals(1, releases.get())
            assertFalse(client.isBound())
        }
    }

    /** An invisible process may never receive an Activity callback, even during a slow open. */
    @Test fun invisibleColdStart() {
        val lifecycle = Application()
        val instrumentation = InstrumentationRegistry.getInstrumentation()
        lateinit var client: MyGoBridgeClient
        val releases = AtomicInteger()
        val server = object : Binder() {
            override fun onTransact(code: Int, data: Parcel, reply: Parcel?, flags: Int): Boolean {
                checkNotNull(reply)
                data.enforceInterface(MyGoBridgeProtocol.INTERFACE_DESCRIPTOR)
                client.setKeepAliveInBackground(false)
                instrumentation.waitForIdleSync()
                reply.writeNoException()
                reply.writeInt(1)
                val pipe = ParcelFileDescriptor.createPipe()
                pipe[0].close()
                pipe[1].use { it.writeToParcel(reply, Parcelable.PARCELABLE_WRITE_RETURN_VALUE) }
                return true
            }
        }
        val ctx = object : ContextWrapper(app) {
            override fun bindService(service: Intent, conn: ServiceConnection, flags: Int): Boolean {
                conn.onServiceConnected(service.component, server)
                return true
            }
            override fun unbindService(conn: ServiceConnection) { releases.incrementAndGet() }
        }
        client = MyGoBridgeClient(ctx, 0L, { true }) { installation }
        try {
            client.attachLifecycle(lifecycle)
            instrumentation.waitForIdleSync()
            assertTrue(client.isIdleSuspended())
            val denied = runCatching { ParcelFileDescriptor.adoptFd(client.openBridgeFd()).close() }
            assertTrue(denied.exceptionOrNull() is java.io.IOException)
            client.wake()
            for (explicit in listOf(false, true)) {
                ParcelFileDescriptor.adoptFd(client.openBridgeFd(allowBackgroundWake = explicit)).use {
                    instrumentation.waitForIdleSync()
                    assertTrue(it.fileDescriptor.valid())
                    assertTrue(client.isIdleSuspended())
                    assertFalse(client.isBound())
                }
            }
            assertEquals(2, releases.get())
            client.attachLifecycle(lifecycle, onForegroundChanged = {})
            ParcelFileDescriptor.adoptFd(client.openBridgeFd()).close()
            instrumentation.waitForIdleSync()
            assertTrue(client.isBound())
            assertFalse(client.isIdleSuspended())
            client.setKeepAliveInBackground(true)
            client.attachLifecycle(lifecycle)
            instrumentation.waitForIdleSync()
            assertTrue(client.isBound())
            client.setKeepAliveInBackground(false)
            instrumentation.waitForIdleSync()
            assertEquals(3, releases.get())
        } finally {
            client.detachLifecycle()
            client.close()
        }
    }

    /** Unbind during a transaction must also close the as-yet undelivered reply FD. */
    @Test fun closeDuringReply() {
        val pipe = ParcelFileDescriptor.createPipe()
        lateinit var client: MyGoBridgeClient
        val releases = AtomicInteger()
        val released = CountDownLatch(1)
        val server = object : Binder() {
            override fun onTransact(code: Int, data: Parcel, reply: Parcel?, flags: Int): Boolean {
                checkNotNull(reply)
                data.enforceInterface(MyGoBridgeProtocol.INTERFACE_DESCRIPTOR)
                reply.writeNoException()
                reply.writeInt(1)
                pipe[1].writeToParcel(reply, Parcelable.PARCELABLE_WRITE_RETURN_VALUE)
                client.close()
                return true
            }
        }
        val ctx = object : ContextWrapper(app) {
            override fun bindService(service: Intent, conn: ServiceConnection, flags: Int): Boolean {
                conn.onServiceConnected(service.component, server)
                return true
            }
            override fun unbindService(conn: ServiceConnection) {
                releases.incrementAndGet()
                released.countDown()
            }
        }
        client = MyGoBridgeClient(ctx, 100L, { true }) { installation }
        try {
            val result = runCatching { client.openBridgeFd() }
            result.getOrNull()?.let { ParcelFileDescriptor.adoptFd(it).close() }
            assertTrue(result.isFailure)
            assertTrue(released.await(2, TimeUnit.SECONDS))
            assertEquals(1, releases.get())
            val poll = StructPollfd().apply { fd = pipe[0].fileDescriptor }
            assertEquals(1, Os.poll(arrayOf(poll), 500))
            assertTrue((poll.revents.toInt() and OsConstants.POLLHUP) != 0)
        } finally {
            pipe.forEach { it.close() }
        }
    }

    /** A blocked transact must release both waiters and discard its eventual pipe endpoint. */
    @Test fun queuedDeadlineAndLateReply() {
        val pipe = ParcelFileDescriptor.createPipe()
        val entered = CountDownLatch(1)
        val resume = CountDownLatch(1)
        val released = CountDownLatch(1)
        val binds = AtomicInteger()
        val server = object : Binder() {
            override fun onTransact(code: Int, data: Parcel, reply: Parcel?, flags: Int): Boolean {
                entered.countDown()
                check(resume.await(8, TimeUnit.SECONDS))
                checkNotNull(reply)
                reply.writeNoException()
                reply.writeInt(1)
                pipe[1].writeToParcel(reply, Parcelable.PARCELABLE_WRITE_RETURN_VALUE)
                return true
            }
        }
        val ctx = object : ContextWrapper(app) {
            override fun bindService(service: Intent, conn: ServiceConnection, flags: Int): Boolean {
                binds.incrementAndGet()
                conn.onServiceConnected(service.component, server)
                return true
            }
            override fun unbindService(conn: ServiceConnection) { released.countDown() }
        }
        val client = MyGoBridgeClient(ctx, 100L, { true }) { installation }
        fun open(ms: Long) = FutureTask<Boolean> {
            try {
                ParcelFileDescriptor.adoptFd(client.openBridgeFd(ms)).close()
                false
            } catch (_: java.net.SocketTimeoutException) {
                true
            }
        }.also { Thread(it).start() }
        try {
            val first = open(1500L)
            assertTrue(entered.await(1, TimeUnit.SECONDS))
            assertTrue(open(100L).get(1, TimeUnit.SECONDS))
            assertTrue(first.get(2, TimeUnit.SECONDS))
            assertTrue(released.await(2, TimeUnit.SECONDS))
            resume.countDown()
            val poll = StructPollfd().apply { fd = pipe[0].fileDescriptor }
            assertEquals(1, Os.poll(arrayOf(poll), 2000))
            assertTrue((poll.revents.toInt() and OsConstants.POLLHUP) != 0)
            assertEquals(1, binds.get())
        } finally {
            resume.countDown()
            client.close()
            pipe.forEach { it.close() }
        }
    }

    /** Invalidation discards a blocked sweep and coalesces simultaneous cold readers. */
    @Test fun coldStartAndInvalidation() {
        val dir = java.nio.file.Files.createTempDirectory(app.cacheDir.toPath(), "identity").toFile()
        val ctx = object : ContextWrapper(app) { override fun getFilesDir() = dir }
        val entered = CountDownLatch(1)
        val resume = CountDownLatch(1)
        val calls = AtomicInteger()
        val consensus = MyGoIdentityConsensus
        consensus.invalidateCache()
        val results = List(4) {
            FutureTask<String> {
                consensus.resolveWithDiscovery(ctx, false) {
                    if (calls.incrementAndGet() == 1) {
                        entered.countDown()
                        check(resume.await(5, TimeUnit.SECONDS))
                    }
                    emptySet()
                }.nodeId
            }
        }
        try {
            results.forEach { Thread(it).start() }
            assertTrue(entered.await(5, TimeUnit.SECONDS))
            consensus.invalidateCache()
            val winner = "3".repeat(16)
            val incoming = Bundle().apply {
                putString(consensus.EXTRA_CALLER_NODE_ID, winner)
                putLong(consensus.EXTRA_CALLER_CREATED_AT_MS, System.currentTimeMillis() - 60000)
            }
            assertEquals(winner, consensus.handleIncomingCall(ctx, ctx.packageName, incoming)?.nodeId)
            resume.countDown()
            results.forEach { assertEquals(winner, it.get(5, TimeUnit.SECONDS)) }
            assertEquals(2, calls.get())
            assertTrue(consensus.isConvergencePending())
            assertEquals(winner, consensus.readLocalValid(ctx)?.nodeId)
            consensus.invalidateCache()
            assertEquals(winner, consensus.readLocalValid(ctx)?.nodeId)
        } finally {
            resume.countDown()
            consensus.invalidateCache()
            dir.deleteRecursively()
        }
    }

    /** A close during bind must reclaim exactly once even if the callback arrives late. */
    @Test fun closeDuringBind() {
        val entered = CountDownLatch(1)
        val resume = CountDownLatch(1)
        val releases = AtomicInteger()
        val released = CountDownLatch(1)
        lateinit var pending: ServiceConnection
        val ctx = object : ContextWrapper(app) {
            override fun bindService(service: Intent, conn: ServiceConnection, flags: Int): Boolean {
                pending = conn
                entered.countDown()
                check(resume.await(5, TimeUnit.SECONDS))
                return true
            }
            override fun unbindService(conn: ServiceConnection) {
                assertSame(pending, conn)
                releases.incrementAndGet()
                released.countDown()
            }
        }
        val client = MyGoBridgeClient(ctx, 100L, { true }) { installation }
        val result = FutureTask<Boolean> { runCatching { client.openBridgeFd() }.isFailure }
        Thread(result).start()
        try {
            assertTrue(entered.await(5, TimeUnit.SECONDS))
            client.close()
            assertTrue(result.get(1, TimeUnit.SECONDS))
        } finally {
            resume.countDown()
        }
        assertTrue(released.await(2, TimeUnit.SECONDS))
        pending.onServiceConnected(ComponentName(MyGoBridgeProtocol.HUB_PACKAGE, MyGoBridgeProtocol.HUB_SERVICE), Binder())
        pending.onBindingDied(null)
        assertFalse(client.isBound())
        assertEquals(1, releases.get())
    }

    /** An interrupted replacement must preserve the earliest verified offer on disk. */
    @Test fun atomicRecoveryAndTieBreak() {
        val dir = java.nio.file.Files.createTempDirectory(app.cacheDir.toPath(), "identity").toFile()
        val ctx = object : ContextWrapper(app) { override fun getFilesDir() = dir }
        val consensus = MyGoIdentityConsensus
        consensus.invalidateCache()
        try {
            val timestamp = System.currentTimeMillis() - 10000
            for (digit in listOf("2", "1", "3")) {
                val args = Bundle().apply {
                    putString(consensus.EXTRA_CALLER_NODE_ID, digit.repeat(16))
                    putLong(consensus.EXTRA_CALLER_CREATED_AT_MS, timestamp)
                }
                consensus.handleIncomingCall(ctx, ctx.packageName, args)
            }
            val file = AtomicFile(File(dir, consensus.FILE_NAME))
            file.startWrite().use { it.write(0) }
            consensus.invalidateCache()
            assertEquals("1".repeat(16), consensus.readLocalValid(ctx)?.nodeId)
        } finally {
            consensus.invalidateCache()
            dir.deleteRecursively()
        }
    }
}
