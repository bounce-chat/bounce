package chat.bounce.engine

import android.content.Context
import android.util.Log
import androidx.core.content.pm.ShortcutManagerCompat
import chat.bounce.BounceApplication
import chat.bounce.data.ChatRepository
import chat.bounce.data.EngineEventPump
import chat.bounce.goengine.Engine
import chat.bounce.goengine.Goengine
import chat.bounce.notifications.BounceMessageNotifier
import chat.bounce.service.BounceService
import chat.bounce.service.PollingPreference
import java.io.File
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.flow.filterNotNull
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.launch
import kotlinx.coroutines.sync.Mutex
import kotlinx.coroutines.sync.withLock
import kotlinx.coroutines.withContext

/**
 * Why the Go engine is currently being kept alive.
 *
 * The engine stays open while at least one lease is held. When the last lease
 * is released it shuts down: immediately for [SERVICE] and [POLL], and after a
 * short grace window for [FOREGROUND] and [ACTION] so photo pickers, quick app
 * switches and inline notification replies do not cold-restart Tor.
 */
enum class EngineLease {
    /** Held by [chat.bounce.service.BounceService] in continuous foreground-service mode. */
    SERVICE,

    /** Held by [chat.bounce.ui.MainActivity] while the UI is started. */
    FOREGROUND,

    /** Held by [chat.bounce.service.SyncJobService] during a periodic background poll. */
    POLL,

    /** Held briefly by [chat.bounce.notifications.NotificationActionReceiver] in polling mode. */
    ACTION,
}

/**
 * Process-scoped owner of the Go engine, its signal pump and its notification
 * handler.
 *
 * This must be a singleton for the life of the process, not a per-Activity or
 * per-Service object: the [EngineBridge] handed to Go is retained by Go's
 * refnum table, so rebinding it per component would leak whatever holds it.
 * Activities and ViewModels subscribe to the repository downstream; nothing
 * outside this package talks to Go directly.
 *
 * Owning the event pump and [BounceMessageNotifier] here (rather than inside
 * BounceService) gives continuous foreground-service mode, foreground UI in
 * polling mode, periodic background polls and notification actions one uniform
 * startup and teardown path - and lets a user opening the app mid-poll take
 * over the already-bootstrapped engine without restarting Tor.
 *
 * Everything the install keeps at rest is encrypted, so starting the engine
 * means unlocking the install first, and that can need the user: a password, a
 * recovery code, or a decision about data that can no longer be opened.
 * [lockReason] says which, the screens in ui/lock act on it, and until the
 * user has, there is no [client].
 */
object EngineHolder {

    private val startMutex = Mutex()
    private val leaseLock = Any()
    private val activeLeases = mutableSetOf<EngineLease>()
    private var idleStopJob: Job? = null

    @Volatile
    private var engine: Engine? = null

    @Volatile
    var bridge: EngineBridge? = null
        private set

    private var pumpJob: Job? = null
    private var notifier: BounceMessageNotifier? = null

    private val openClient = MutableStateFlow<EngineClient?>(null)

    val client: EngineClient? get() = openClient.value

    private val notOpenBecause = MutableStateFlow<String?>(null)

    /**
     * Why the install is not open: one of the Goengine.Error* codes, or the
     * text of an error that has no code. Null while the install is being
     * opened and once it is open.
     */
    val lockReason: StateFlow<String?> = notOpenBecause.asStateFlow()

    val isStarted: Boolean get() = client?.isReady == true

    /**
     * Records that [lease] needs the engine alive. Cancels any pending idle
     * shutdown, and if [lease] is not [EngineLease.POLL], interrupts any active
     * background sync wait so the caller can take over the live engine.
     */
    fun acquireLease(lease: EngineLease) {
        synchronized(leaseLock) {
            idleStopJob?.cancel()
            idleStopJob = null
            activeLeases.add(lease)
        }
        if (lease != EngineLease.POLL) {
            cancelWaitForSync()
            if (lease == EngineLease.FOREGROUND || lease == EngineLease.SERVICE) {
                engine?.publishHiddenService()
            }
        }
    }

    /**
     * Acquires [EngineLease.POLL] only if no non-poll lease is currently held.
     * Returns false when the UI, foreground service or a notification action
     * already owns the engine.
     */
    fun acquirePollLease(): Boolean = synchronized(leaseLock) {
        if (activeLeases.any { it != EngineLease.POLL }) {
            return false
        }
        idleStopJob?.cancel()
        idleStopJob = null
        activeLeases.add(EngineLease.POLL)
        true
    }

    fun hasNonPollLease(): Boolean = synchronized(leaseLock) {
        activeLeases.any { it != EngineLease.POLL }
    }

    /**
     * Called when the Activity enters the foreground: takes the [EngineLease.FOREGROUND]
     * lease, interrupts any in-flight background poll wait, and ensures the
     * engine is starting or running.
     */
    fun acquireForeground(context: Context) {
        acquireLease(EngineLease.FOREGROUND)
        val appContext = context.applicationContext
        // If BounceService was stopped manually while in continuous mode,
        // bringing the app back to the foreground brings it back too.
        if (!PollingPreference.enabled.value) {
            BounceService.start(appContext)
        }
        // Do not clobber LockedScreen while the user is typing a password or
        // recovery code (for example switching to a password manager and back).
        val reason = notOpenBecause.value
        if (client == null && (reason == null || reason == Goengine.ErrorKeystoreUnavailable)) {
            BounceApplication.scope.launch {
                start(appContext)
            }
        }
    }

    /**
     * Called when the Activity leaves the foreground. If no other lease holds
     * the engine (as in polling mode), schedules a shutdown after
     * [IDLE_GRACE_MS] so brief switches to the photo picker or another app do
     * not tear down Tor.
     */
    fun releaseForeground() {
        scheduleIdleStopIfUnleased(EngineLease.FOREGROUND)
    }

    /**
     * Releases [lease] and shuts down the engine when no leases remain.
     *
     * For [EngineLease.POLL] and [EngineLease.SERVICE] the stop runs inline
     * before returning, so a background poll finishes draining notifications
     * and closing Tor before releasing its job wakelock. For [EngineLease.ACTION]
     * a short grace period is used so an inline notification reply has time to
     * reach Tor.
     */
    suspend fun releaseLease(lease: EngineLease) {
        if (lease == EngineLease.FOREGROUND || lease == EngineLease.ACTION) {
            scheduleIdleStopIfUnleased(lease)
            return
        }
        val shouldStop = synchronized(leaseLock) {
            if (!activeLeases.remove(lease)) return@synchronized false
            if (activeLeases.isEmpty()) {
                idleStopJob?.cancel()
                idleStopJob = null
                true
            } else {
                false
            }
        }
        if (shouldStop) {
            stopIfUnleased()
        }
    }

    private fun scheduleIdleStopIfUnleased(lease: EngineLease) {
        synchronized(leaseLock) {
            if (!activeLeases.remove(lease)) return
            if (activeLeases.isNotEmpty()) return
            idleStopJob?.cancel()
            idleStopJob = BounceApplication.scope.launch {
                delay(IDLE_GRACE_MS)
                stopIfUnleased()
            }
        }
    }

    /** Unblocks any active [EngineClient.waitForSync] without stopping the engine. */
    fun cancelWaitForSync() {
        engine?.cancelWaitForSync()
    }

    /**
     * Starts the engine if it is not already running, loads the repository
     * snapshot, and starts the single event pump and message notifier.
     * Idempotent.
     *
     * [password] is empty on the first attempt: an install with a password
     * answers it with Goengine.ErrorPasswordRequired in [lockReason], and the
     * unlock screen calls again with what the user typed. Returns null when the
     * install did not open, with the reason in [lockReason].
     *
     * BLOCKING: unlocks the install, opens the database, loads the Tor keys
     * and starts the network stack. Suspends on Dispatchers.IO; never call
     * from the main thread without it.
     */
    suspend fun start(
        context: Context,
        password: String = "",
        backgroundOnly: Boolean = false,
    ): EngineClient? = startMutex.withLock {
        client?.let {
            if (!backgroundOnly) {
                engine?.publishHiddenService()
            }
            return@withLock it
        }
        // Avoid a redundant passwordless retry when two startup callers race
        // on a password-protected install and the first already set lockReason.
        if (password.isEmpty() && notOpenBecause.value == Goengine.ErrorPasswordRequired) {
            return@withLock null
        }
        notOpenBecause.value = null

        val deferHiddenService = backgroundOnly && !hasNonPollLease()
        val appContext = context.applicationContext
        val opened = withContext(Dispatchers.IO) {
            // Seq needs the app context before any bound call.
            go.Seq.setContext(appContext)

            val newBridge = EngineBridge()
            val newEngine = Goengine.newEngine()
            val configDir = Goengine.defaultConfigDir()

            Log.i(TAG, "starting bounce engine, binding version ${Goengine.BindingVersion}")
            try {
                newEngine.start(
                    configDir,
                    password,
                    secretStore(configDir),
                    ContentFileStore(appContext),
                    newBridge,
                    deferHiddenService,
                )
            } catch (e: Exception) {
                // The message is a code or an engine error, never anything the
                // user typed.
                Log.w(TAG, "the install did not open: ${e.message}")
                notOpenBecause.value = e.message?.takeIf { it.isNotBlank() } ?: e.toString()
                return@withContext null
            }

            Triple(newEngine, newBridge, EngineClient(newEngine))
        } ?: return@withLock null

        val (newEngine, newBridge, newClient) = opened
        val newNotifier = BounceMessageNotifier(appContext, newClient, ChatRepository)
        val pump = EngineEventPump(newClient, newBridge, ChatRepository, newNotifier)
        val newPump = pump.start(BounceApplication.scope)
        try {
            // The engine always emits InitialState as the first event on the
            // stream before any live network or handler events, so waiting for
            // it guarantees the repository is populated before callers proceed.
            pump.awaitInitialState()
        } catch (t: Throwable) {
            Log.e(TAG, "initial state load failed after engine start", t)
            withContext(Dispatchers.IO) {
                newEngine.stop()
                newBridge.close()
            }
            newPump.join()
            BounceMessageNotifier.clearActive(newNotifier)
            notOpenBecause.value = t.message?.takeIf { it.isNotBlank() } ?: t.toString()
            return@withLock null
        }

        engine = newEngine
        bridge = newBridge
        notifier = newNotifier
        pumpJob = newPump
        openClient.value = newClient

        // If the UI or foreground service acquired a lease while start() was
        // still opening Tor in outbound-only mode, publish the hidden service now.
        if (deferHiddenService && hasNonPollLease()) {
            newEngine.publishHiddenService()
        }

        // A password-protected install cannot unlock in the background, so if
        // polling was somehow still enabled when the user unlocked with a
        // password, return to foreground-service mode immediately.
        if (password.isNotEmpty() && PollingPreference.enabled.value) {
            PollingPreference.setEnabled(appContext, false)
        }

        newClient
    }

    /**
     * Suspends until the install is open. For an install that is waiting on
     * the user, that is when they have unlocked it from the app.
     */
    suspend fun awaitClient(): EngineClient = openClient.filterNotNull().first()

    /**
     * Opens a locked install with its recovery code and protects it afresh
     * with [newPassword], which may be empty for none. [start] is called with
     * the same password afterwards. Throws with a Goengine.Error* code as the
     * message when the code is not accepted.
     *
     * BLOCKING: stretches the new password.
     */
    suspend fun recover(context: Context, recoveryCode: String, newPassword: String) = startMutex.withLock {
        withContext(Dispatchers.IO) {
            go.Seq.setContext(context.applicationContext)
            val configDir = Goengine.defaultConfigDir()
            Goengine.recover(configDir, secretStore(configDir), recoveryCode, newPassword)
            notOpenBecause.value = null
        }
    }

    /**
     * Deletes everything a locked install keeps on this device, for one that
     * nothing can open any more. The [start] that follows is a first run.
     */
    suspend fun reset(context: Context) = startMutex.withLock {
        withContext(Dispatchers.IO) {
            val app = context.applicationContext
            go.Seq.setContext(app)
            Goengine.reset(Goengine.defaultConfigDir())
            notOpenBecause.value = null

            // The engine's own directory is gone, and with it everything the
            // app kept. What is left are the permissions kept so that large
            // files could be served from where the user keeps them, or
            // downloaded to where the user wanted them. No message refers to
            // them now.
            runCatching {
                app.contentResolver.persistedUriPermissions.forEach { app.contentResolver.releasePersisted(it.uri) }
            }.onFailure { Log.w(TAG, "could not give back file permissions", it) }

            // And the launcher's shortcuts, which carry the names and pictures
            // of the conversations that were just deleted.
            runCatching {
                val ids = ShortcutManagerCompat.getShortcuts(
                    app,
                    ShortcutManagerCompat.FLAG_MATCH_DYNAMIC or ShortcutManagerCompat.FLAG_MATCH_CACHED,
                ).map { it.id }
                if (ids.isNotEmpty()) {
                    ShortcutManagerCompat.removeDynamicShortcuts(app, ids)
                    ShortcutManagerCompat.removeLongLivedShortcuts(app, ids)
                }
            }.onFailure { Log.w(TAG, "could not remove conversation shortcuts", it) }
        }
    }

    private suspend fun stopIfUnleased() = startMutex.withLock {
        val stillHeld = synchronized(leaseLock) { activeLeases.isNotEmpty() }
        if (stillHeld) return@withLock
        stopLocked()
    }

    /** Unconditionally stops the engine. */
    suspend fun stop() = startMutex.withLock {
        stopLocked()
    }

    private suspend fun stopLocked() {
        val currentEngine = engine ?: return
        val currentBridge = bridge
        val currentPump = pumpJob
        val currentNotifier = notifier

        engine = null
        bridge = null
        pumpJob = null
        notifier = null
        openClient.value = null

        withContext(Dispatchers.IO) {
            // Stop Go first so no further signals are emitted into the bridge
            // channel, then close the channel and let the pump drain every
            // buffered signal (including NotificationPost from a poll) before
            // tearing down.
            currentEngine.cancelWaitForSync()
            currentEngine.stop()
            currentBridge?.close()
            currentPump?.join()
            currentNotifier?.let { BounceMessageNotifier.clearActive(it) }
            ChatRepository.resetLiveSessionState()
        }
    }

    private fun secretStore(configDir: String) = KeystoreSecretStore(File(configDir, KEYSTORE_FILE))

    private const val TAG = "BounceEngine"

    /** The engine's reset deletes this with the rest of its directory. */
    private const val KEYSTORE_FILE = "keystore.bin"

    /**
     * How long the engine stays open in polling mode after the Activity leaves
     * the foreground (or after a notification action), so photo pickers, quick
     * app switches and inline replies do not trigger a Tor cold restart.
     */
    private const val IDLE_GRACE_MS = 30_000L
}
