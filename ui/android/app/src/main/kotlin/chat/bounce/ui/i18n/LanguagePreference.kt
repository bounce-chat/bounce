package chat.bounce.ui.i18n

import android.app.Activity
import android.content.Context
import android.content.ContextWrapper
import android.content.res.Configuration
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.filled.ArrowDropDown
import androidx.compose.material3.DropdownMenu
import androidx.compose.material3.DropdownMenuItem
import androidx.compose.material3.Icon
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalContext
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import chat.bounce.R
import chat.bounce.notifications.NotificationChannels
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import java.util.Locale

data class LocaleOption(
    val tag: String,
    val label: String,
)

/**
 * The user's selected UI language, stored locally on this device.
 *
 * Defaults to English ("en") regardless of the system locale so Bounce starts
 * in a consistent language until the user explicitly chooses another from the
 * bundled translations generated into `R.array.available_locale_*`.
 */
object LanguagePreference {

    private const val PREFS = "bounce.ui"
    private const val KEY_LANGUAGE = "language_tag"
    const val DEFAULT_TAG = "en"

    private val _tag = MutableStateFlow(DEFAULT_TAG)
    val tag: StateFlow<String> = _tag.asStateFlow()

    fun load(context: Context): String {
        val store = context.applicationContext.getSharedPreferences(PREFS, Context.MODE_PRIVATE)
        val stored = store.getString(KEY_LANGUAGE, null)
        val available = availableLocales(context)
        val resolved = available.firstOrNull { it.tag == stored }?.tag ?: DEFAULT_TAG
        _tag.value = resolved
        Locale.setDefault(Locale.forLanguageTag(resolved))
        return resolved
    }

    fun set(context: Context, tag: String) {
        val available = availableLocales(context)
        val resolved = available.firstOrNull { it.tag == tag }?.tag ?: DEFAULT_TAG
        _tag.value = resolved
        Locale.setDefault(Locale.forLanguageTag(resolved))
        // commit() synchronously so an immediate Activity.recreate() reads the
        // new tag inside attachBaseContext without racing apply().
        context.applicationContext
            .getSharedPreferences(PREFS, Context.MODE_PRIVATE)
            .edit()
            .putString(KEY_LANGUAGE, resolved)
            .commit()
        NotificationChannels.ensure(context.applicationContext)
    }

    fun availableLocales(context: Context): List<LocaleOption> {
        val tags = context.resources.getStringArray(R.array.available_locale_tags)
        val labels = context.resources.getStringArray(R.array.available_locale_labels)
        val count = minOf(tags.size, labels.size)
        if (count == 0) {
            return listOf(LocaleOption(DEFAULT_TAG, "🇺🇸 English"))
        }
        return List(count) { i -> LocaleOption(tags[i], labels[i]) }
    }

    fun wrapContext(base: Context, tag: String = this.tag.value): Context {
        val locale = Locale.forLanguageTag(tag.ifBlank { DEFAULT_TAG })
        val config = Configuration(base.resources.configuration)
        config.setLocale(locale)
        config.setLayoutDirection(locale)
        return base.createConfigurationContext(config)
    }
}

@Composable
fun LanguagePicker(modifier: Modifier = Modifier) {
    val context = LocalContext.current
    val currentTag by LanguagePreference.tag.collectAsStateWithLifecycle()
    val options = remember(context) { LanguagePreference.availableLocales(context) }
    var expanded by remember { mutableStateOf(false) }

    val currentLabel = options.firstOrNull { it.tag == currentTag }?.label
        ?: options.first().label

    Box(modifier = modifier) {
        OutlinedButton(onClick = { expanded = true }, modifier = Modifier.fillMaxWidth()) {
            Text(currentLabel, modifier = Modifier.weight(1f))
            Icon(Icons.Filled.ArrowDropDown, contentDescription = null)
        }
        DropdownMenu(expanded = expanded, onDismissRequest = { expanded = false }) {
            options.forEach { option ->
                DropdownMenuItem(
                    text = { Text(option.label) },
                    onClick = {
                        expanded = false
                        if (option.tag != currentTag) {
                            LanguagePreference.set(context, option.tag)
                            context.findActivity()?.recreate()
                        }
                    },
                )
            }
        }
    }
}

private tailrec fun Context.findActivity(): Activity? = when (this) {
    is Activity -> this
    is ContextWrapper -> baseContext.findActivity()
    else -> null
}
