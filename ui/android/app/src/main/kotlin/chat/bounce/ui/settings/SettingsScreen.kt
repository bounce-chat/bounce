package chat.bounce.ui.settings

import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.verticalScroll
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.filled.ArrowBack
import androidx.compose.material.icons.filled.ArrowDropDown
import androidx.compose.material.icons.filled.Check
import androidx.compose.material.icons.filled.Close
import androidx.compose.material.icons.filled.Edit
import androidx.compose.material3.DropdownMenu
import androidx.compose.material3.DropdownMenuItem
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.HorizontalDivider
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.Scaffold
import androidx.compose.material3.Switch
import androidx.compose.material3.Text
import androidx.compose.material3.TopAppBar
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.produceState
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.unit.dp
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import chat.bounce.BuildConfig
import chat.bounce.R
import chat.bounce.data.ChatRepository
import chat.bounce.engine.EngineClient
import chat.bounce.engine.EngineHolder
import chat.bounce.service.PollInterval
import chat.bounce.service.PollingPreference
import chat.bounce.ui.components.Avatar
import chat.bounce.ui.components.AvatarPickerButton
import chat.bounce.ui.components.LabelledRetentionPicker
import chat.bounce.ui.components.rememberAvatarPicker
import chat.bounce.ui.i18n.LanguagePicker
import chat.bounce.ui.theme.ThemeChoice
import chat.bounce.ui.theme.ThemePreference
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.launch

/**
 * Global preferences.
 *
 * Every control writes through to the engine immediately - there is no Save
 * button, matching the desktop client - and the visible value comes back from
 * `ChatRepository.settings`, so a change made on another device shows up here
 * without any extra plumbing.
 *
 */
@OptIn(ExperimentalMaterial3Api::class)
@Composable
fun SettingsScreen(onBack: () -> Unit) {
    val context = LocalContext.current
    val scope = rememberCoroutineScope()
    val settings by ChatRepository.settings.collectAsStateWithLifecycle()
    val profile by ChatRepository.profile.collectAsStateWithLifecycle()
    // Local to this device, so they come from SharedPreferences rather than the
    // engine - see ThemePreference and PollingPreference for why they do not sync.
    val themeChoice by ThemePreference.choice.collectAsStateWithLifecycle()
    val pollingEnabled by PollingPreference.enabled.collectAsStateWithLifecycle()
    val pollInterval by PollingPreference.interval.collectAsStateWithLifecycle()
    val securityStatus by ChatRepository.securityStatus.collectAsStateWithLifecycle()
    // Blank for the frame or two before the engine answers, which reads better
    // than a placeholder that flickers into a real version.
    val engineVersion by produceState("") {
        value = EngineHolder.client?.versionString().orEmpty()
    }

    Scaffold(
        topBar = {
            TopAppBar(
                title = { Text(stringResource(R.string.settings_title)) },
                navigationIcon = {
                    IconButton(onClick = onBack) {
                        Icon(
                            Icons.AutoMirrored.Filled.ArrowBack,
                            contentDescription = stringResource(R.string.action_back),
                        )
                    }
                },
            )
        },
    ) { padding ->
        Column(
            modifier = Modifier
                .padding(padding)
                .fillMaxSize()
                .verticalScroll(rememberScrollState()),
        ) {
            ProfileSection(
                id = profile?.id.orEmpty(),
                name = profile?.displayName.orEmpty(),
                images = profile?.images ?: emptyList(),
                scope = scope,
            )

            HorizontalDivider()
            SectionTitle(stringResource(R.string.settings_disappearing))
            Column(Modifier.padding(start = 24.dp, end = 24.dp, bottom = 20.dp)) {
                Text(
                    text = stringResource(R.string.settings_disappearing_help),
                    style = MaterialTheme.typography.bodySmall,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
                Spacer(Modifier.height(16.dp))
                LabelledRetentionPicker(
                    label = stringResource(R.string.settings_default_dm_retention),
                    value = settings.defaultDMRetention,
                    onValueChange = { value -> scope.engine { it.setNewDMRetention(value) } },
                )
                Spacer(Modifier.height(16.dp))
                LabelledRetentionPicker(
                    label = stringResource(R.string.settings_default_group_retention),
                    value = settings.defaultGroupRetention,
                    onValueChange = { value -> scope.engine { it.setNewGroupRetention(value) } },
                )
            }

            HorizontalDivider()
            SectionTitle(stringResource(R.string.settings_privacy))
            SwitchRow(
                title = stringResource(R.string.settings_read_receipts),
                subtitle = stringResource(R.string.settings_read_receipts_help),
                checked = settings.defaultSendReadReceipts,
                onCheckedChange = { value -> scope.engine { it.setReadReceiptsByDefault(value) } },
            )
            SwitchRow(
                title = stringResource(R.string.settings_typing_indicators),
                subtitle = stringResource(R.string.settings_typing_indicators_help),
                checked = settings.defaultSendTypingIndicators,
                onCheckedChange = { value ->
                    scope.engine { it.setTypingIndicatorsByDefault(value) }
                },
            )

            Column(Modifier.padding(start = 24.dp, end = 24.dp, top = 8.dp, bottom = 20.dp)) {
                Text(
                    text = stringResource(R.string.settings_auto_join),
                    style = MaterialTheme.typography.bodyLarge,
                )
                Spacer(Modifier.height(6.dp))
                AutoJoinPicker(
                    value = settings.autoJoinGroups,
                    onValueChange = { value -> scope.engine { it.setAutoJoinGroups(value) } },
                )
            }

            HorizontalDivider()
            SectionTitle(stringResource(R.string.settings_new_group_defaults))
            SwitchRow(
                title = stringResource(R.string.new_group_restrict_user_management),
                checked = settings.newGroupRestrictUserManagement,
                onCheckedChange = { value ->
                    scope.engine { it.setNewGroupRestrictUserManagement(value) }
                },
            )
            SwitchRow(
                title = stringResource(R.string.new_group_restrict_group_edits),
                checked = settings.newGroupRestrictGroupEdits,
                onCheckedChange = { value ->
                    scope.engine { it.setNewGroupRestrictGroupEdits(value) }
                },
            )
            SwitchRow(
                title = stringResource(R.string.new_group_restrict_posting),
                checked = settings.newGroupRestrictPosting,
                onCheckedChange = { value -> scope.engine { it.setNewGroupRestrictPosting(value) } },
            )
            Spacer(Modifier.height(10.dp))

            HorizontalDivider()
            SectionTitle(stringResource(R.string.security_title))
            SecuritySection()

            HorizontalDivider()
            SectionTitle(stringResource(R.string.settings_background_sync))
            val passwordSet = securityStatus?.passwordSet == true
            val pollingAllowed = securityStatus != null && !passwordSet
            SwitchRow(
                title = stringResource(R.string.settings_polling_enable),
                subtitle = stringResource(
                    if (passwordSet) {
                        R.string.settings_polling_disabled_password
                    } else {
                        R.string.settings_polling_help
                    },
                ),
                checked = pollingEnabled && !passwordSet,
                enabled = pollingAllowed,
                onCheckedChange = { enabled -> PollingPreference.setEnabled(context, enabled) },
            )
            if (pollingEnabled && !passwordSet) {
                Column(Modifier.padding(start = 24.dp, end = 24.dp, top = 8.dp, bottom = 20.dp)) {
                    Text(
                        text = stringResource(R.string.settings_polling_interval),
                        style = MaterialTheme.typography.bodyLarge,
                    )
                    Spacer(Modifier.height(6.dp))
                    PollIntervalPicker(
                        value = pollInterval,
                        onValueChange = { PollingPreference.setInterval(context, it) },
                    )
                    Spacer(Modifier.height(4.dp))
                    Text(
                        text = stringResource(R.string.settings_device_only_help),
                        style = MaterialTheme.typography.bodySmall,
                        color = MaterialTheme.colorScheme.onSurfaceVariant,
                    )
                }
            } else {
                Spacer(Modifier.height(10.dp))
            }

            HorizontalDivider()
            SectionTitle(stringResource(R.string.settings_appearance))
            Column(Modifier.padding(start = 24.dp, end = 24.dp, bottom = 20.dp)) {
                Text(
                    text = stringResource(R.string.settings_theme),
                    style = MaterialTheme.typography.bodyLarge,
                )
                Spacer(Modifier.height(6.dp))
                ThemePicker(
                    value = themeChoice,
                    onValueChange = { ThemePreference.set(it) },
                )
                Spacer(Modifier.height(16.dp))
                Text(
                    text = stringResource(R.string.settings_language),
                    style = MaterialTheme.typography.bodyLarge,
                )
                Spacer(Modifier.height(6.dp))
                LanguagePicker()
                Spacer(Modifier.height(4.dp))
                Text(
                    text = stringResource(R.string.settings_device_only_help),
                    style = MaterialTheme.typography.bodySmall,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
            }

            HorizontalDivider()
            SectionTitle(stringResource(R.string.settings_about))
            Column(Modifier.padding(horizontal = 24.dp)) {
                Text(
                    // Both halves: the APK version says which release this is,
                    // the engine's string says which build is actually running -
                    // and after a hand-installed debug build those disagree,
                    // which is exactly when a bug report needs to say so. The
                    // engine's half already begins with "Version".
                    text = if (engineVersion.isBlank()) {
                        stringResource(
                            R.string.settings_version_app_only,
                            BuildConfig.VERSION_NAME,
                        )
                    } else {
                        stringResource(
                            R.string.settings_version,
                            engineVersion,
                            BuildConfig.VERSION_NAME,
                        )
                    },
                    style = MaterialTheme.typography.bodySmall,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
            }
            Spacer(Modifier.height(32.dp))
        }
    }
}

@Composable
private fun ProfileSection(
    id: String,
    name: String,
    images: List<String>,
    scope: CoroutineScope,
) {
    var editing by remember { mutableStateOf(false) }
    var draft by remember(name) { mutableStateOf(name) }
    var avatar by remember { mutableStateOf<ByteArray?>(null) }

    val pickAvatar = rememberAvatarPicker { bytes ->
        if (bytes != null) {
            avatar = bytes
            scope.engine { it.updateProfileImage(bytes) }
        }
    }

    // Once the engine has stored the new image it comes back as a normal
    // attachment on the profile, so the local preview is dropped to avoid two
    // sources of truth for the same picture.
    LaunchedEffect(images) { avatar = null }

    Row(
        modifier = Modifier.fillMaxWidth().padding(24.dp),
        verticalAlignment = Alignment.CenterVertically,
    ) {
        AvatarPickerButton(
            picked = avatar,
            size = 72.dp,
            contentDescription = stringResource(R.string.settings_change_photo),
            onClick = pickAvatar,
        ) {
            Avatar(fileIds = images, fallbackId = id, fallbackName = name, size = 72.dp)
        }

        Box(Modifier.weight(1f).padding(start = 16.dp)) {
            if (editing) {
                OutlinedTextField(
                    value = draft,
                    onValueChange = { draft = it.trimStart().take(MAX_NAME_LENGTH) },
                    label = { Text(stringResource(R.string.settings_your_name)) },
                    singleLine = true,
                    trailingIcon = {
                        Row {
                            IconButton(onClick = { draft = name; editing = false }) {
                                Icon(
                                    Icons.Filled.Close,
                                    contentDescription = stringResource(R.string.action_cancel),
                                )
                            }
                            IconButton(
                                enabled = draft.isNotBlank() && draft != name,
                                onClick = {
                                    val wanted = draft.trim()
                                    editing = false
                                    scope.engine { it.updateProfileName(wanted) }
                                },
                            ) {
                                Icon(
                                    Icons.Filled.Check,
                                    contentDescription = stringResource(R.string.action_save),
                                )
                            }
                        }
                    },
                    modifier = Modifier.fillMaxWidth(),
                )
            } else {
                Row(
                    modifier = Modifier.fillMaxWidth().clickable { editing = true },
                    verticalAlignment = Alignment.CenterVertically,
                ) {
                    Text(
                        text = name,
                        style = MaterialTheme.typography.titleMedium,
                        modifier = Modifier.weight(1f),
                    )
                    Icon(
                        Icons.Filled.Edit,
                        contentDescription = stringResource(R.string.settings_edit_name),
                        tint = MaterialTheme.colorScheme.onSurfaceVariant,
                    )
                }
            }
        }
    }
}

@Composable
private fun AutoJoinPicker(value: Int, onValueChange: (Int) -> Unit) {
    var expanded by remember { mutableStateOf(false) }
    val labels = listOf(
        stringResource(R.string.settings_auto_join_known),
        stringResource(R.string.settings_auto_join_never),
        stringResource(R.string.settings_auto_join_always),
    )

    Box {
        OutlinedButton(onClick = { expanded = true }, modifier = Modifier.fillMaxWidth()) {
            Text(labels.getOrElse(value) { labels[0] }, modifier = Modifier.weight(1f))
            Icon(Icons.Filled.ArrowDropDown, contentDescription = null)
        }
        DropdownMenu(expanded = expanded, onDismissRequest = { expanded = false }) {
            labels.forEachIndexed { index, label ->
                DropdownMenuItem(
                    text = { Text(label) },
                    onClick = {
                        expanded = false
                        if (index != value) onValueChange(index)
                    },
                )
            }
        }
    }
}

@Composable
private fun ThemePicker(value: ThemeChoice, onValueChange: (ThemeChoice) -> Unit) {
    var expanded by remember { mutableStateOf(false) }
    // Paired with the enum rather than indexed, so reordering the entries cannot
    // silently relabel them the way AutoJoinPicker's positional list would.
    val options = listOf(
        ThemeChoice.SYSTEM to stringResource(R.string.settings_theme_system),
        ThemeChoice.LIGHT to stringResource(R.string.settings_theme_light),
        ThemeChoice.DARK to stringResource(R.string.settings_theme_dark),
    )
    val label = options.firstOrNull { it.first == value }?.second ?: options[0].second

    Box {
        OutlinedButton(onClick = { expanded = true }, modifier = Modifier.fillMaxWidth()) {
            Text(label, modifier = Modifier.weight(1f))
            Icon(Icons.Filled.ArrowDropDown, contentDescription = null)
        }
        DropdownMenu(expanded = expanded, onDismissRequest = { expanded = false }) {
            options.forEach { (choice, text) ->
                DropdownMenuItem(
                    text = { Text(text) },
                    onClick = {
                        expanded = false
                        if (choice != value) onValueChange(choice)
                    },
                )
            }
        }
    }
}

@Composable
private fun PollIntervalPicker(value: PollInterval, onValueChange: (PollInterval) -> Unit) {
    var expanded by remember { mutableStateOf(false) }
    val options = listOf(
        PollInterval.MINUTES_15 to stringResource(R.string.settings_polling_interval_15),
        PollInterval.MINUTES_30 to stringResource(R.string.settings_polling_interval_30),
        PollInterval.MINUTES_60 to stringResource(R.string.settings_polling_interval_60),
    )
    val label = options.firstOrNull { it.first == value }?.second ?: options[0].second

    Box {
        OutlinedButton(onClick = { expanded = true }, modifier = Modifier.fillMaxWidth()) {
            Text(label, modifier = Modifier.weight(1f))
            Icon(Icons.Filled.ArrowDropDown, contentDescription = null)
        }
        DropdownMenu(expanded = expanded, onDismissRequest = { expanded = false }) {
            options.forEach { (choice, text) ->
                DropdownMenuItem(
                    text = { Text(text) },
                    onClick = {
                        expanded = false
                        if (choice != value) onValueChange(choice)
                    },
                )
            }
        }
    }
}

@Composable
private fun SectionTitle(title: String) {
    Text(
        text = title,
        style = MaterialTheme.typography.titleSmall,
        color = MaterialTheme.colorScheme.primary,
        modifier = Modifier.padding(start = 24.dp, end = 24.dp, top = 20.dp, bottom = 8.dp),
    )
}

@Composable
private fun SwitchRow(
    title: String,
    checked: Boolean,
    onCheckedChange: (Boolean) -> Unit,
    subtitle: String? = null,
    enabled: Boolean = true,
) {
    Row(
        modifier = Modifier
            .fillMaxWidth()
            .clickable(enabled = enabled) { onCheckedChange(!checked) }
            .padding(horizontal = 24.dp, vertical = 10.dp),
        verticalAlignment = Alignment.CenterVertically,
    ) {
        Column(Modifier.weight(1f).padding(end = 16.dp)) {
            Text(
                text = title,
                style = MaterialTheme.typography.bodyLarge,
                color = if (enabled) {
                    MaterialTheme.colorScheme.onSurface
                } else {
                    MaterialTheme.colorScheme.onSurface.copy(alpha = 0.38f)
                },
            )
            if (subtitle != null) {
                Text(
                    text = subtitle,
                    style = MaterialTheme.typography.bodySmall,
                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                )
            }
        }
        Switch(checked = checked, onCheckedChange = onCheckedChange, enabled = enabled)
    }
}

/**
 * Fire-and-forget engine write.
 *
 * Settings changes are echoed back through `SetSettings`, so the UI never waits
 * on the call; failures leave the switch showing the value the engine still
 * holds, which is the truthful outcome.
 */
private fun CoroutineScope.engine(block: suspend (EngineClient) -> Unit) {
    launch {
        val client = EngineHolder.client ?: return@launch
        runCatching { block(client) }
    }
}

private const val MAX_NAME_LENGTH = 128
