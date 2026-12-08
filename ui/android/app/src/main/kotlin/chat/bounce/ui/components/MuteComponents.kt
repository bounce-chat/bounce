package chat.bounce.ui.components

import android.content.Context
import android.text.format.DateFormat
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableLongStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.unit.dp
import chat.bounce.R
import chat.bounce.goengine.Goengine
import chat.bounce.ui.threads.MuteDuration
import kotlinx.coroutines.delay
import java.time.Instant
import java.time.LocalDate
import java.time.ZoneId
import java.time.format.DateTimeFormatter
import java.util.Date
import java.util.Locale

/**
 * Shared notification mute row used by both Contact Profile (DM) and Group Info.
 *
 * When unmuted, tapping opens [MuteDurationDialog]. When muted, the subtitle
 * displays when the mute expires (or that it is indefinite) and indicates that
 * tapping immediately unmutes the conversation.
 */
@Composable
fun MuteNotificationRow(
    mutedUntil: Long,
    onMute: (Long) -> Unit,
    onUnmute: () -> Unit,
    modifier: Modifier = Modifier,
) {
    val context = LocalContext.current
    var showingDialog by remember { mutableStateOf(false) }
    var nowSeconds by remember(mutedUntil) { mutableLongStateOf(System.currentTimeMillis() / 1000L) }

    // If a short timed mute expires while the screen is open, flip back to unmuted.
    LaunchedEffect(mutedUntil) {
        if (mutedUntil > 0L) {
            val remainingMs = mutedUntil * 1000L - System.currentTimeMillis()
            if (remainingMs in 1L..86_400_000L) {
                delay(remainingMs + 500L)
                nowSeconds = System.currentTimeMillis() / 1000L
            }
        }
    }

    val isForever = mutedUntil == Goengine.MutedForever
    val isTimedMute = mutedUntil > nowSeconds
    val isMuted = isForever || isTimedMute

    val title = stringResource(
        if (isMuted) R.string.thread_action_unmute else R.string.thread_action_mute
    )
    val subtitle = when {
        isForever -> stringResource(R.string.mute_forever_tap_to_unmute)
        isTimedMute -> stringResource(
            R.string.mute_until_tap_to_unmute,
            formatMutedUntil(context, mutedUntil),
        )
        else -> stringResource(R.string.mute_unmuted_subtitle)
    }

    Column(
        modifier = modifier
            .fillMaxWidth()
            .clickable { if (isMuted) onUnmute() else showingDialog = true }
            .padding(horizontal = 24.dp, vertical = 12.dp),
    ) {
        Text(text = title, style = MaterialTheme.typography.bodyLarge)
        Text(
            text = subtitle,
            style = MaterialTheme.typography.bodySmall,
            color = MaterialTheme.colorScheme.onSurfaceVariant,
        )
    }

    if (showingDialog) {
        MuteDurationDialog(
            onDismiss = { showingDialog = false },
            onPick = { duration ->
                showingDialog = false
                onMute(duration.mutedUntil())
            },
        )
    }
}

@Composable
fun MuteDurationDialog(
    onDismiss: () -> Unit,
    onPick: (MuteDuration) -> Unit,
) {
    AlertDialog(
        onDismissRequest = onDismiss,
        title = { Text(stringResource(R.string.mute_title)) },
        text = {
            Column {
                MuteDuration.entries.forEach { duration ->
                    Text(
                        text = stringResource(duration.label),
                        style = MaterialTheme.typography.bodyLarge,
                        modifier = Modifier
                            .fillMaxWidth()
                            .clickable { onPick(duration) }
                            .padding(vertical = 14.dp),
                    )
                }
            }
        },
        confirmButton = {
            TextButton(onClick = onDismiss) { Text(stringResource(R.string.action_cancel)) }
        },
    )
}

private fun formatMutedUntil(context: Context, epochSeconds: Long): String {
    val zone = ZoneId.systemDefault()
    val targetDate = Instant.ofEpochSecond(epochSeconds).atZone(zone).toLocalDate()
    val today = LocalDate.now(zone)
    val date = Date(epochSeconds * 1000L)
    val timeText = DateFormat.getTimeFormat(context).format(date)

    return when {
        targetDate == today -> timeText
        targetDate.isAfter(today) && targetDate.isBefore(today.plusDays(6)) -> {
            val weekday = DateTimeFormatter.ofPattern("EEE", Locale.getDefault()).format(targetDate)
            "$weekday, $timeText"
        }
        else -> "${DateFormat.getMediumDateFormat(context).format(date)}, $timeText"
    }
}
