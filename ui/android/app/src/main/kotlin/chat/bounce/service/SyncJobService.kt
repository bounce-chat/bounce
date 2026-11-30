package chat.bounce.service

import android.app.job.JobParameters
import android.app.job.JobService
import android.util.Log
import chat.bounce.BounceApplication
import chat.bounce.engine.EngineHolder
import chat.bounce.engine.EngineLease
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.Job
import kotlinx.coroutines.NonCancellable
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext

/**
 * Periodic background sync job for polling mode.
 *
 * Opens the Go engine without a password (through [EngineHolder], sharing the
 * same event pump and notification pipeline as the live app) in outbound-only
 * mode (hidden service and canary deferred), waits for at least one sync device
 * to finish the bidirectional frame reference flow or until [POLL_TIMEOUT_MS]
 * elapses, and then releases its lease.
 *
 * If the user opens the app mid-poll, [EngineHolder] interrupts `waitForSync`,
 * publishes the hidden service on the live Tor client, and keeps the engine
 * alive for the UI instead of tearing it down.
 */
class SyncJobService : JobService() {

    @Volatile
    private var syncJob: Job? = null

    override fun onStartJob(params: JobParameters): Boolean {
        if (!PollingPreference.enabled.value) {
            SyncScheduler.cancel(this)
            return false
        }
        if (EngineHolder.hasNonPollLease()) {
            Log.d(TAG, "skipping background poll: engine already active for UI or service")
            return false
        }

        val appContext = applicationContext
        syncJob = BounceApplication.scope.launch {
            val acquired = EngineHolder.acquirePollLease()
            if (!acquired) {
                jobFinished(params, false)
                return@launch
            }
            try {
                val client = EngineHolder.start(appContext, backgroundOnly = true)
                if (client == null) {
                    Log.i(TAG, "background poll skipped: install did not open (${EngineHolder.lockReason.value})")
                    return@launch
                }
                if (EngineHolder.hasNonPollLease()) {
                    Log.d(TAG, "background poll handed off to foreground UI before wait")
                    return@launch
                }
                val synced = runCatching {
                    client.waitForSync(POLL_TIMEOUT_MS)
                }.onFailure { e ->
                    Log.w(TAG, "background poll wait failed", e)
                }.getOrDefault(false)
                Log.i(TAG, "background poll finished (synced=$synced)")
            } catch (e: CancellationException) {
                throw e
            } finally {
                withContext(NonCancellable) {
                    EngineHolder.releaseLease(EngineLease.POLL)
                    jobFinished(params, false)
                }
            }
        }
        return true
    }

    override fun onStopJob(params: JobParameters): Boolean {
        Log.i(TAG, "system stopped background poll early")
        EngineHolder.cancelWaitForSync()
        syncJob?.cancel()
        syncJob = null
        // Wait for the next scheduled interval rather than spinning in a retry loop.
        return false
    }

    private companion object {
        const val TAG = "BounceSyncJob"
        const val POLL_TIMEOUT_MS = 60_000L
    }
}
