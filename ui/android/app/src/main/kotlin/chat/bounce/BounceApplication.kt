package chat.bounce

import android.app.Application
import chat.bounce.notifications.NotificationChannels
import chat.bounce.service.BounceService
import chat.bounce.service.PollingPreference
import chat.bounce.service.SyncScheduler
import chat.bounce.ui.i18n.LanguagePreference
import chat.bounce.ui.theme.ThemePreference
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob

/**
 * Process entry point.
 *
 * Bounce is single-process (see AndroidManifest): the Activity, the foreground
 * service and the Go engine all live here, so this class runs exactly once per
 * process and is the right place to establish the two things everything else
 * assumes exist - the notification channels and a running [BounceService].
 */
class BounceApplication : Application() {

    /**
     * Scope for work that must outlive whichever component started it.
     *
     * The motivating case is engine shutdown: [BounceService] tears the engine
     * down from onDestroy, by which point its own lifecycleScope has already
     * been cancelled, so the stop would never run if it were launched there.
     *
     * SupervisorJob because these jobs are unrelated to one another - a failed
     * engine shutdown must not cancel unrelated background work - and
     * Dispatchers.Default because nothing launched here should assume the main
     * thread; the engine facade switches to IO on its own.
     */
    val applicationScope: CoroutineScope = CoroutineScope(SupervisorJob() + Dispatchers.Default)

    override fun onCreate() {
        super.onCreate()
        current = this

        // Before any composition, so the first frame is drawn in the scheme and
        // language the user chose rather than flashing the system defaults.
        LanguagePreference.load(this)
        ThemePreference.load(this)
        PollingPreference.load(this)

        // Must precede the service start: startForeground() posts to the
        // service channel synchronously and a missing channel is fatal.
        NotificationChannels.ensure(this)

        // In polling mode, no foreground service runs; MainActivity opens the
        // engine while visible and SyncJobService wakes it on a schedule.
        // Otherwise start the continuous foreground service (swallowing
        // background-start refusal on API 31+ rather than crashing).
        if (PollingPreference.enabled.value) {
            SyncScheduler.ensureScheduled(this)
        } else {
            BounceService.start(this)
        }
    }

    companion object {
        // Not a leak: the Application instance is alive for as long as the
        // process is, which is exactly the lifetime of this field.
        private lateinit var current: BounceApplication

        /** Reach-through to [applicationScope] for components with no Application handle. */
        val scope: CoroutineScope get() = current.applicationScope
    }
}
