package chat.bounce.service

import android.content.Context
import android.content.SharedPreferences
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow

/**
 * How often the periodic background sync job wakes Bounce when polling mode is
 * enabled. Android's JobScheduler enforces a 15-minute floor on periodic jobs.
 */
enum class PollInterval(val minutes: Int) {
    MINUTES_15(15),
    MINUTES_30(30),
    MINUTES_60(60),
    ;

    val millis: Long get() = minutes * 60_000L

    companion object {
        fun fromMinutes(minutes: Int): PollInterval =
            entries.firstOrNull { it.minutes == minutes } ?: MINUTES_15
    }
}

/**
 * Local preference for whether Bounce stays connected via the foreground
 * service or polls on a schedule when the app is not open.
 *
 * Deliberately local to this device (SharedPreferences, never synced to other
 * devices), for the same reason [chat.bounce.ui.theme.ThemePreference] is: a
 * phone conserving battery has no business changing how a desktop runs.
 *
 * Polling mode requires an install that can unlock without user interaction
 * (no password set). Turning it on stops [BounceService] and schedules
 * [SyncJobService]; turning it off cancels [SyncJobService] and brings
 * [BounceService] straight back.
 */
object PollingPreference {

    private const val PREFS = "bounce.sync"
    private const val KEY_ENABLED = "polling_enabled"
    private const val KEY_INTERVAL_MINUTES = "polling_interval_minutes"

    private val _enabled = MutableStateFlow(false)
    val enabled: StateFlow<Boolean> = _enabled.asStateFlow()

    private val _interval = MutableStateFlow(PollInterval.MINUTES_15)
    val interval: StateFlow<PollInterval> = _interval.asStateFlow()

    @Volatile
    private var prefs: SharedPreferences? = null

    fun load(context: Context) {
        val store = context.applicationContext.getSharedPreferences(PREFS, Context.MODE_PRIVATE)
        prefs = store
        _enabled.value = store.getBoolean(KEY_ENABLED, false)
        _interval.value = PollInterval.fromMinutes(
            store.getInt(KEY_INTERVAL_MINUTES, PollInterval.MINUTES_15.minutes),
        )
    }

    fun setEnabled(context: Context, enabled: Boolean) {
        val app = context.applicationContext
        val store = prefs ?: app.getSharedPreferences(PREFS, Context.MODE_PRIVATE).also { prefs = it }
        _enabled.value = enabled
        store.edit().putBoolean(KEY_ENABLED, enabled).apply()

        if (enabled) {
            SyncScheduler.schedule(app, _interval.value, replace = true)
            BounceService.stop(app)
        } else {
            SyncScheduler.cancel(app)
            BounceService.start(app)
        }
    }

    fun setInterval(context: Context, interval: PollInterval) {
        val app = context.applicationContext
        val store = prefs ?: app.getSharedPreferences(PREFS, Context.MODE_PRIVATE).also { prefs = it }
        _interval.value = interval
        store.edit().putInt(KEY_INTERVAL_MINUTES, interval.minutes).apply()

        if (_enabled.value) {
            SyncScheduler.schedule(app, interval, replace = true)
        }
    }
}
