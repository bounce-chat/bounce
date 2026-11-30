package chat.bounce.service

import android.app.job.JobInfo
import android.app.job.JobScheduler
import android.content.ComponentName
import android.content.Context
import android.util.Log

/**
 * Schedules and cancels the periodic [SyncJobService] used in polling mode.
 *
 * Uses Android's built-in [JobScheduler] directly (minSdk is 29): persisted
 * across reboots (manifest holds RECEIVE_BOOT_COMPLETED), network-constrained
 * so the device does not wake Tor when offline, and zero extra dependencies.
 */
object SyncScheduler {

    private const val TAG = "BounceSyncScheduler"
    private const val JOB_ID = 1001

    /**
     * Schedules periodic polling at [interval]. When [replace] is false and the
     * job is already scheduled at the same interval, leaves it alone so the
     * existing countdown is not reset on every process start.
     */
    fun schedule(context: Context, interval: PollInterval, replace: Boolean = false) {
        val scheduler = context.getSystemService(JobScheduler::class.java) ?: return
        if (!replace) {
            val existing = scheduler.getPendingJob(JOB_ID)
            if (existing != null && existing.intervalMillis == interval.millis) {
                return
            }
        }

        val info = JobInfo.Builder(JOB_ID, ComponentName(context, SyncJobService::class.java))
            .setPeriodic(interval.millis)
            .setRequiredNetworkType(JobInfo.NETWORK_TYPE_ANY)
            .setPersisted(true)
            .build()

        val result = scheduler.schedule(info)
        if (result == JobScheduler.RESULT_SUCCESS) {
            Log.i(TAG, "scheduled background poll every ${interval.minutes} min")
        } else {
            Log.w(TAG, "failed to schedule background poll (result=$result)")
        }
    }

    /** Idempotent entry point for startup and boot receivers. */
    fun ensureScheduled(context: Context) {
        if (PollingPreference.enabled.value) {
            schedule(context, PollingPreference.interval.value, replace = false)
        }
    }

    fun cancel(context: Context) {
        val scheduler = context.getSystemService(JobScheduler::class.java) ?: return
        scheduler.cancel(JOB_ID)
        Log.i(TAG, "cancelled background poll")
    }
}
