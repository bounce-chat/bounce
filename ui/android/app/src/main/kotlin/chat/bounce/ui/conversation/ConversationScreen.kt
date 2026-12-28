package chat.bounce.ui.conversation

import android.content.ClipData
import android.content.ClipboardManager
import android.content.Context
import android.os.Build
import androidx.compose.animation.AnimatedVisibility
import androidx.compose.animation.core.LinearEasing
import androidx.compose.animation.core.RepeatMode
import androidx.compose.animation.core.animateFloat
import androidx.compose.animation.core.infiniteRepeatable
import androidx.compose.animation.core.rememberInfiniteTransition
import androidx.compose.animation.core.tween
import androidx.compose.animation.fadeIn
import androidx.compose.animation.fadeOut
import androidx.compose.animation.scaleIn
import androidx.compose.animation.scaleOut
import android.widget.Toast
import androidx.activity.compose.rememberLauncherForActivityResult
import androidx.activity.result.contract.ActivityResultContracts
import androidx.compose.foundation.background
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.WindowInsets
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.ime
import androidx.compose.foundation.layout.navigationBars
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.union
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.layout.windowInsetsPadding
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.LazyListState
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.lazy.rememberLazyListState
import androidx.compose.foundation.shape.CircleShape
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.filled.ArrowBack
import androidx.compose.material.icons.filled.KeyboardArrowDown
import androidx.compose.material.icons.filled.MoreVert
import androidx.compose.material.icons.outlined.DeleteSweep
import androidx.compose.material.icons.outlined.Info
import androidx.compose.material.icons.outlined.Notifications
import androidx.compose.material.icons.outlined.NotificationsOff
import androidx.compose.material.icons.outlined.Timer
import androidx.compose.material.icons.outlined.VisibilityOff
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.Badge
import androidx.compose.material3.DropdownMenu
import androidx.compose.material3.DropdownMenuItem
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Scaffold
import androidx.compose.material3.SmallFloatingActionButton
import androidx.compose.material3.SnackbarDuration
import androidx.compose.material3.SnackbarHost
import androidx.compose.material3.SnackbarHostState
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.material3.TopAppBar
import androidx.compose.material3.TopAppBarDefaults
import androidx.compose.runtime.Composable
import androidx.compose.runtime.DisposableEffect
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.derivedStateOf
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.runtime.setValue
import androidx.compose.runtime.snapshotFlow
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.res.pluralStringResource
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.text.style.TextAlign
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import androidx.lifecycle.Lifecycle
import androidx.lifecycle.LifecycleEventObserver
import androidx.lifecycle.compose.LocalLifecycleOwner
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import androidx.lifecycle.viewmodel.compose.viewModel
import chat.bounce.R
import chat.bounce.data.ConversationItem
import chat.bounce.engine.FileAttachment
import chat.bounce.engine.ImageAttachment
import chat.bounce.engine.User
import chat.bounce.goengine.Goengine
import chat.bounce.ui.components.Avatar
import chat.bounce.ui.components.NoteToSelfAvatar
import chat.bounce.ui.components.ImageViewerDialog
import chat.bounce.ui.components.MuteDurationDialog
import chat.bounce.ui.components.Retention
import chat.bounce.ui.components.retentionLabel
import chat.bounce.ui.theme.LocalBounceColors
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.distinctUntilChanged
import kotlinx.coroutines.flow.filter
import kotlinx.coroutines.launch
import java.time.Instant
import java.time.LocalDate
import java.time.ZoneId
import java.time.format.DateTimeFormatter

/**
 * One conversation: history, composer, and the engine's idea of "the thread the
 * user is looking at".
 *
 * The history is a reverseLayout LazyColumn, so index 0 is the newest message
 * at the bottom of the screen and the row list is built newest-first. That is
 * also why a date separator is emitted *after* the earliest item of a day - in
 * reverse it lands above it.
 */
@OptIn(ExperimentalMaterial3Api::class, ExperimentalLayoutApi::class)
@Composable
fun ConversationScreen(
    threadId: String,
    onBack: () -> Unit,
    onOpenThreadInfo: (String) -> Unit,
    /** The details screen for one group member, reached from their avatar. */
    onOpenUserProfile: (String) -> Unit,
    /**
     * The DM with one group member, reached from their avatar. Expected to
     * *replace* this conversation rather than stack on it, so Back from the DM
     * returns to the inbox.
     */
    onOpenDirectMessage: (String) -> Unit,
) {
    val context = LocalContext.current
    val factory = remember(threadId) { ConversationViewModel.factory(threadId, context) }
    val viewModel: ConversationViewModel = viewModel(key = threadId, factory = factory)
    val state by viewModel.uiState.collectAsStateWithLifecycle()

    // Close cleanly if the group is deleted, left, blocked, removed, or rolled back while open.
    LaunchedEffect(state.removed) {
        if (state.removed) onBack()
    }

    val lifecycleOwner = LocalLifecycleOwner.current
    DisposableEffect(lifecycleOwner, viewModel) {
        val observer = LifecycleEventObserver { _, event ->
            if (event == Lifecycle.Event.ON_PAUSE) {
                viewModel.flushDraftToRepository()
            }
        }
        lifecycleOwner.lifecycle.addObserver(observer)
        onDispose { lifecycleOwner.lifecycle.removeObserver(observer) }
    }

    val listState = rememberLazyListState()
    val scope = rememberCoroutineScope()
    val snackbars = remember { SnackbarHostState() }

    val rows = remember(state.items) { buildRows(state.items) }
    val atBottom by remember { derivedStateOf { !listState.canScrollBackward } }

    // Whether the view should follow new messages down.
    //
    // Deliberately NOT just `atBottom`: inserting a row at index 0 of a
    // reverseLayout list re-anchors on the previously-first item, so the moment
    // a message lands the list has drifted up by that message's height and
    // atBottom is already false. Reading it then would turn following off every
    // time a message arrived. This only changes when the user themselves
    // finishes a scroll.
    var followBottom by remember { mutableStateOf(true) }
    LaunchedEffect(listState) {
        snapshotFlow { listState.isScrollInProgress }
            .distinctUntilChanged()
            .filter { scrolling -> !scrolling }
            .collect { followBottom = !listState.canScrollBackward }
    }

    // Re-pin once the new row actually exists. Sending is asynchronous - the
    // message only appears when the engine echoes it back via
    // DisplaySentDirectMessage - so scrolling at the moment of send scrolls to
    // where the bottom used to be.
    val newestKey = rows.firstOrNull()?.key
    LaunchedEffect(newestKey) {
        if (newestKey != null && followBottom) listState.scrollToItem(0)
    }

    // Aggressive scroll-ahead: in reverseLayout, index 0 is newest and rows.lastIndex is oldest.
    // As soon as the user enters the last loaded page (within 200 rows of the oldest loaded row),
    // prefetch the next page above so scrolling stays uninterrupted.
    val rowCount = rows.size
    LaunchedEffect(listState, rowCount) {
        snapshotFlow { listState.layoutInfo.visibleItemsInfo.lastOrNull()?.index ?: 0 }
            .distinctUntilChanged()
            .collect { lastVisible ->
                val remainingAbove = (rowCount - 1) - lastVisible
                if (rowCount > 0 && remainingAbove <= 200 && (lastVisible > 0 || rowCount < 100)) {
                    viewModel.loadOlderHistory()
                }
            }
    }

    // Minute tick so recent "now" bubble timestamps roll over to clock time and
    // date separators / weekday bubbles stay current across midnight.
    var nowEpochSeconds by remember { mutableStateOf(System.currentTimeMillis() / 1000L) }
    LaunchedEffect(Unit) {
        while (true) {
            delay(60_000L)
            nowEpochSeconds = System.currentTimeMillis() / 1000L
        }
    }

    // Attachments awaiting a destination. A message can carry several files, so
    // one picker names a single file and the other picks a folder for the rest.
    var pendingAttachments by remember { mutableStateOf<List<Pair<String, String>>>(emptyList()) }

    // Files that could not be attached. Said once, where the user can act on
    // it: the attach button is on this screen.
    LaunchedEffect(viewModel) {
        val limitMegabytes = (Goengine.EmbeddedFileLimit / (1024 * 1024)).toInt()
        viewModel.attachmentRefusals.collect { refusal ->
            val one = refusal.names.size == 1
            val message = when (refusal) {
                is AttachmentRefusal.TooLargeToShare ->
                    if (one) {
                        context.getString(R.string.conv_share_too_large_one, refusal.names.first(), limitMegabytes)
                    } else {
                        context.getString(R.string.conv_share_too_large_many, refusal.names.size, limitMegabytes)
                    }

                is AttachmentRefusal.Unreadable ->
                    if (one) {
                        context.getString(R.string.conv_attachment_unreadable_one, refusal.names.first())
                    } else {
                        context.getString(R.string.conv_attachment_unreadable_many, refusal.names.size)
                    }
            }
            snackbars.showSnackbar(message, duration = SnackbarDuration.Long)
        }
    }

    val savedLabel = stringResource(R.string.conv_save_succeeded)
    val saveFailedLabel = stringResource(R.string.conv_save_failed)

    fun reportSaved(saved: Int, total: Int) {
        scope.launch {
            snackbars.showSnackbar(if (saved == total) savedLabel else saveFailedLabel)
        }
    }

    val saveOneLauncher = rememberLauncherForActivityResult(
        ActivityResultContracts.CreateDocument(SAVE_ANY_MIME),
    ) { destination ->
        val one = pendingAttachments.firstOrNull()
        pendingAttachments = emptyList()
        if (destination != null && one != null) {
            viewModel.exportAttachment(one.first, destination) { ok -> reportSaved(if (ok) 1 else 0, 1) }
        }
    }

    val saveManyLauncher = rememberLauncherForActivityResult(
        ActivityResultContracts.OpenDocumentTree(),
    ) { tree ->
        val batch = pendingAttachments
        pendingAttachments = emptyList()
        if (tree != null && batch.isNotEmpty()) {
            viewModel.exportAttachmentsToTree(tree, batch, ::reportSaved)
        }
    }

    // The large file waiting for the user to say where it should be downloaded
    // to. Saveable, because the save dialog is another app's screen and this
    // one can be torn down while it is open.
    var pendingDownload by rememberSaveable { mutableStateOf<String?>(null) }
    val downloadPlaceUnusable = stringResource(R.string.conv_download_place_unusable)
    val downloadLauncher = rememberLauncherForActivityResult(CreateLocalDocument()) { destination ->
        val fileId = pendingDownload
        pendingDownload = null
        if (destination != null && fileId != null) {
            viewModel.downloadFile(fileId, destination) {
                scope.launch { snackbars.showSnackbar(downloadPlaceUnusable, duration = SnackbarDuration.Long) }
            }
        }
    }

    // The video the user tapped and the blob backing it, or null.
    var playingVideo by remember { mutableStateOf<Pair<FileAttachment, String>?>(null) }

    var viewerImages by remember { mutableStateOf<List<ImageAttachment>>(emptyList()) }
    var viewerIndex by remember { mutableStateOf(0) }
    var cardFor by remember { mutableStateOf<User?>(null) }

    // The engine suppresses notifications for a thread you are actively reading,
    // and this is the only signal it has for "actively".
    LaunchedEffect(atBottom) { viewModel.setScrolledDown(atBottom) }

    LaunchedEffect(listState) {
        snapshotFlow { listState.layoutInfo.visibleItemsInfo.mapNotNull { it.key as? String } }
            .distinctUntilChanged()
            .collect { keys -> keys.forEach(viewModel::markRead) }
    }

    Scaffold(
        modifier = Modifier.fillMaxSize(),
        contentWindowInsets = WindowInsets(0, 0, 0, 0),
        snackbarHost = { SnackbarHost(snackbars) },
        topBar = {
            ConversationTopBar(
                state = state,
                onBack = onBack,
                onOpenInfo = { onOpenThreadInfo(threadId) },
                onMute = viewModel::setMutedUntil,
                onSetRetention = viewModel::setRetention,
                onHideChat = {
                    viewModel.hideChat()
                    onBack()
                },
                onClearHistory = viewModel::clearHistory,
            )
        },
        bottomBar = {
            Column(
                Modifier.windowInsetsPadding(WindowInsets.ime.union(WindowInsets.navigationBars)),
            ) {
                TypingIndicatorRow(state.typingNames)
                Composer(
                    text = state.draft,
                    attachments = state.pendingAttachments,
                    composerState = state.composer,
                    onTextChange = viewModel::updateDraft,
                    onAttachmentsPicked = viewModel::addAttachments,
                    onRemoveAttachment = viewModel::removeAttachment,
                    onSend = {
                        viewModel.send(state.draft, state.pendingAttachments)
                        // Sending always re-follows; the scroll itself happens
                        // when the sent message arrives.
                        followBottom = true
                    },
                )
            }
        },
    ) { padding ->
        Box(
            Modifier
                .fillMaxSize()
                .padding(padding)
                .background(MaterialTheme.colorScheme.background),
        ) {
            if (rows.isEmpty() && !state.loading) {
                EmptyConversation()
            }

            LazyColumn(
                state = listState,
                reverseLayout = true,
                contentPadding = PaddingValues(vertical = 8.dp),
                modifier = Modifier.fillMaxSize(),
            ) {
                items(rows, key = { it.key }, contentType = { it::class }) { row ->
                    when (row) {
                        is ConversationRow.Bubble -> {
                            val copiedLabel = stringResource(R.string.copied_to_clipboard)
                            ChatBubble(
                                message = row.message,
                                outgoing = row.message.authorId == state.currentUserId,
                                isGroup = state.isGroup,
                                author = state.users[row.message.authorId],
                                currentUserId = state.currentUserId,
                                grouping = row.grouping,
                                fileProgress = state.fileProgress,
                                onImageClick = { attachment ->
                                    viewerImages = row.message.imageAttachments
                                    viewerIndex = row.message.imageAttachments.indexOf(attachment).coerceAtLeast(0)
                                },
                                onAuthorClick = { authorId ->
                                    cardFor = state.users[authorId]
                                },
                                onDownloadFile = {
                                    pendingDownload = it.id
                                    downloadLauncher.launch(it.name)
                                },
                                onCancelDownload = { viewModel.cancelDownload(it.id) },
                                onPlayVideo = { file, path -> playingVideo = file to path },
                                onCopyText = { text ->
                                    copyToClipboard(context, text)
                                    // Android 13+ already shows its own copy confirmation.
                                    if (Build.VERSION.SDK_INT < Build.VERSION_CODES.TIRAMISU) {
                                        scope.launch { snackbars.showSnackbar(copiedLabel) }
                                    }
                                },
                                onSaveAttachment = { file ->
                                    pendingAttachments = listOf(file.id to file.name)
                                    saveOneLauncher.launch(file.name)
                                },
                                onSaveAttachments = { items ->
                                    pendingAttachments = items
                                    // One file gets a name field; several get a
                                    // folder, rather than a picker each.
                                    if (items.size == 1) saveOneLauncher.launch(items.first().second)
                                    else if (items.isNotEmpty()) saveManyLauncher.launch(null)
                                },
                                nowEpochSeconds = nowEpochSeconds,
                            )
                        }

                        is ConversationRow.System -> SystemRow(event = row.event)

                        is ConversationRow.DayHeader -> DateSeparator(row.timestamp, nowEpochSeconds)
                    }
                }
            }

            AnimatedVisibility(
                visible = !atBottom,
                enter = fadeIn() + scaleIn(),
                exit = fadeOut() + scaleOut(),
                modifier = Modifier
                    .align(Alignment.BottomEnd)
                    .padding(end = 16.dp, bottom = 16.dp),
            ) {
                JumpToBottom(unreadCount = state.unreadCount) {
                    followBottom = true
                    scope.launch { listState.jumpToBottom() }
                    viewModel.markAllRead()
                }
            }
        }
    }

    playingVideo?.let { (file, path) ->
        VideoPlayerDialog(
            path = path,
            title = file.name,
            // Shares the picker and the result toast with every other save in
            // the screen, so a video saved from the player behaves exactly like
            // one saved from its bubble.
            onSave = {
                pendingAttachments = listOf(file.id to file.name)
                saveOneLauncher.launch(file.name)
            },
            onDismiss = { playingVideo = null },
        )
    }

    if (viewerImages.isNotEmpty()) {
        ImageViewerDialog(
            images = viewerImages,
            initialIndex = viewerIndex,
            onSave = { attachment, destination ->
                viewModel.exportAttachment(attachment.id, destination) { saved ->
                    // Toast rather than the Scaffold's snackbar: the viewer is a
                    // Dialog drawn over it, so a snackbar would be hidden behind
                    // the very screen that triggered it.
                    Toast.makeText(
                        context,
                        context.getString(
                            if (saved) R.string.conv_save_succeeded else R.string.conv_save_failed,
                        ),
                        Toast.LENGTH_SHORT,
                    ).show()
                }
            },
            onDismiss = { viewerImages = emptyList() },
        )
    }

    cardFor?.let { user ->
        UserCard(
            user = user,
            // The viewer works off ImageAttachment, and an avatar is not one -
            // it is a bare file ID with no dimensions or BlurHash recorded. The
            // viewer only needs the ID to decode; width/height are used to clamp
            // panning and fall back to the container when zero, and the name only
            // seeds the save dialog's filename.
            onViewImage = { fileId ->
                cardFor = null
                viewerImages = listOf(ImageAttachment(id = fileId, name = ""))
                viewerIndex = 0
            },
            onMessage = {
                cardFor = null
                viewModel.openDirectMessageWith(user.id, onOpenDirectMessage)
            },
            onViewDetails = {
                cardFor = null
                onOpenUserProfile(user.id)
            },
            onDismiss = { cardFor = null },
        )
    }
}

// --- top bar ----------------------------------------------------------------

@OptIn(ExperimentalMaterial3Api::class)
@Composable
private fun ConversationTopBar(
    state: ConversationUiState,
    onBack: () -> Unit,
    onOpenInfo: () -> Unit,
    onMute: (Long) -> Unit,
    onSetRetention: (Long) -> Unit,
    onHideChat: () -> Unit,
    onClearHistory: () -> Unit,
) {
    var menuOpen by remember { mutableStateOf(false) }
    var muteDialog by remember { mutableStateOf(false) }
    var retentionDialog by remember { mutableStateOf(false) }
    var hideDialog by remember { mutableStateOf(false) }
    var clearDialog by remember { mutableStateOf(false) }
    val bounce = LocalBounceColors.current

    TopAppBar(
        colors = TopAppBarDefaults.topAppBarColors(
            containerColor = MaterialTheme.colorScheme.surface,
        ),
        navigationIcon = {
            IconButton(onClick = onBack) {
                Icon(
                    imageVector = Icons.AutoMirrored.Filled.ArrowBack,
                    contentDescription = stringResource(R.string.conv_back),
                )
            }
        },
        title = {
            Row(
                verticalAlignment = Alignment.CenterVertically,
                // fillMaxWidth so the dead space between the name and the
                // overflow button is part of the target rather than a gap that
                // silently does nothing. The overflow icon is a sibling in the
                // actions slot, so it keeps its own hit area.
                //
                // Not clickable on a note-to-self thread: there is no contact
                // profile to open, and the engine excludes the local profile
                // from its user list, so the destination can only render "this
                // contact is not on this device".
                modifier = Modifier
                    .fillMaxWidth()
                    .then(
                        if (state.isSelfThread) Modifier
                        else Modifier.clickable(onClick = onOpenInfo),
                    ),
            ) {
                if (state.isSelfThread) {
                    NoteToSelfAvatar(size = 36.dp)
                } else {
                    Avatar(
                        id = state.threadId,
                        name = state.title,
                        images = state.avatarImages,
                        size = 36.dp,
                    )
                }
                Spacer(Modifier.width(10.dp))
                Column {
                    Text(
                        text = if (state.isSelfThread) stringResource(R.string.contacts_note_to_self) else state.title,
                        style = MaterialTheme.typography.titleMedium,
                        maxLines = 1,
                        overflow = TextOverflow.Ellipsis,
                    )
                    if (!state.isSelfThread) {
                        val subtitle = when {
                            state.isGroup -> pluralStringResource(
                                R.plurals.conv_member_count,
                                state.memberCount,
                                state.memberCount,
                            )
                            state.online -> stringResource(R.string.conv_online)
                            else -> stringResource(R.string.conv_offline)
                        }
                        Text(
                            text = subtitle,
                            style = MaterialTheme.typography.labelSmall,
                            color = if (!state.isGroup && state.online) bounce.online else MaterialTheme.colorScheme.onSurfaceVariant,
                            maxLines = 1,
                        )
                    }
                }
            }
        },
        actions = {
            IconButton(onClick = { menuOpen = true }) {
                Icon(Icons.Filled.MoreVert, contentDescription = stringResource(R.string.conv_more_options))
            }
            DropdownMenu(expanded = menuOpen, onDismissRequest = { menuOpen = false }) {
                if (state.isSelfThread) {
                    DropdownMenuItem(
                        text = { Text(stringResource(R.string.conv_disappearing_messages)) },
                        leadingIcon = { Icon(Icons.Outlined.Timer, contentDescription = null) },
                        onClick = {
                            menuOpen = false
                            retentionDialog = true
                        },
                    )
                    DropdownMenuItem(
                        text = { Text(stringResource(R.string.conv_clear_history)) },
                        leadingIcon = { Icon(Icons.Outlined.DeleteSweep, contentDescription = null) },
                        onClick = {
                            menuOpen = false
                            clearDialog = true
                        },
                    )
                    DropdownMenuItem(
                        text = { Text(stringResource(R.string.thread_action_hide)) },
                        leadingIcon = { Icon(Icons.Outlined.VisibilityOff, contentDescription = null) },
                        onClick = {
                            menuOpen = false
                            hideDialog = true
                        },
                    )
                } else {
                    DropdownMenuItem(
                        text = { Text(stringResource(R.string.conv_view_info)) },
                        leadingIcon = { Icon(Icons.Outlined.Info, contentDescription = null) },
                        onClick = {
                            menuOpen = false
                            onOpenInfo()
                        },
                    )
                    DropdownMenuItem(
                        text = {
                            Text(stringResource(if (state.muted) R.string.conv_unmute else R.string.conv_mute))
                        },
                        leadingIcon = {
                            Icon(
                                imageVector = if (state.muted) Icons.Outlined.Notifications else Icons.Outlined.NotificationsOff,
                                contentDescription = null,
                            )
                        },
                        onClick = {
                            menuOpen = false
                            if (state.muted) onMute(0L) else muteDialog = true
                        },
                    )
                    DropdownMenuItem(
                        text = { Text(stringResource(R.string.conv_clear_history)) },
                        leadingIcon = { Icon(Icons.Outlined.DeleteSweep, contentDescription = null) },
                        onClick = {
                            menuOpen = false
                            clearDialog = true
                        },
                    )
                }
            }
        },
    )

    if (muteDialog) {
        MuteDurationDialog(
            onDismiss = { muteDialog = false },
            onPick = { duration ->
                muteDialog = false
                onMute(duration.mutedUntil())
            },
        )
    }

    if (retentionDialog) {
        RetentionDialog(
            current = state.retention,
            onDismiss = { retentionDialog = false },
            onPick = { seconds ->
                retentionDialog = false
                onSetRetention(seconds)
            },
        )
    }

    if (hideDialog) {
        ConfirmDialog(
            title = stringResource(R.string.confirm_hide_title),
            message = stringResource(R.string.confirm_hide_note_to_self_body),
            confirmLabel = stringResource(R.string.thread_action_hide),
            onConfirm = {
                hideDialog = false
                onHideChat()
            },
            onDismiss = { hideDialog = false },
        )
    }

    if (clearDialog) {
        ConfirmDialog(
            title = stringResource(R.string.confirm_clear_history_title),
            message = stringResource(R.string.confirm_clear_history_body),
            confirmLabel = stringResource(R.string.conv_clear),
            onConfirm = {
                clearDialog = false
                onClearHistory()
            },
            onDismiss = { clearDialog = false },
        )
    }
}

// --- history furniture ------------------------------------------------------

@Composable
private fun DateSeparator(epochSeconds: Long, nowEpochSeconds: Long) {
    Row(
        modifier = Modifier
            .fillMaxWidth()
            .padding(vertical = 12.dp),
        horizontalArrangement = Arrangement.Center,
    ) {
        Surface(
            shape = CircleShape,
            color = MaterialTheme.colorScheme.surfaceVariant,
        ) {
            Text(
                text = dateLabel(epochSeconds, nowEpochSeconds),
                style = MaterialTheme.typography.labelSmall,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
                modifier = Modifier.padding(horizontal = 12.dp, vertical = 5.dp),
            )
        }
    }
}

@Composable
private fun dateLabel(epochSeconds: Long, nowEpochSeconds: Long): String {
    val zone = ZoneId.systemDefault()
    val date = Instant.ofEpochSecond(epochSeconds.coerceIn(0L, 4102444800L)).atZone(zone).toLocalDate()
    val today = Instant.ofEpochSecond(nowEpochSeconds.coerceIn(0L, 4102444800L)).atZone(zone).toLocalDate()
    return when {
        date == today -> stringResource(R.string.conv_today)
        date == today.minusDays(1) -> stringResource(R.string.conv_yesterday)
        date.isAfter(today.minusDays(7)) -> date.format(weekdayFormatter)
        date.year == today.year -> date.format(monthDayFormatter)
        else -> date.format(fullDateFormatter)
    }
}

@Composable
private fun TypingIndicatorRow(names: List<String>) {
    if (names.isEmpty()) return

    val label = when (names.size) {
        1 -> stringResource(R.string.conv_typing_one, names[0])
        2 -> stringResource(R.string.conv_typing_two, names[0], names[1])
        else -> stringResource(R.string.conv_typing_many)
    }
    val transition = rememberInfiniteTransition(label = "typing")

    Row(
        modifier = Modifier
            .fillMaxWidth()
            .padding(start = 16.dp, end = 16.dp, top = 4.dp, bottom = 2.dp),
        verticalAlignment = Alignment.CenterVertically,
    ) {
        repeat(3) { index ->
            val alpha by transition.animateFloat(
                initialValue = 0.25f,
                targetValue = 1f,
                animationSpec = infiniteRepeatable(
                    animation = tween(600, delayMillis = index * 200, easing = LinearEasing),
                    repeatMode = RepeatMode.Reverse,
                ),
                label = "typing-dot-$index",
            )
            Box(
                Modifier
                    .size(5.dp)
                    .background(
                        color = MaterialTheme.colorScheme.onSurfaceVariant.copy(alpha = alpha),
                        shape = CircleShape,
                    ),
            )
            Spacer(Modifier.width(3.dp))
        }
        Spacer(Modifier.width(5.dp))
        Text(
            text = label,
            style = MaterialTheme.typography.labelSmall,
            color = MaterialTheme.colorScheme.onSurfaceVariant,
            maxLines = 1,
            overflow = TextOverflow.Ellipsis,
        )
    }
}

@Composable
private fun JumpToBottom(unreadCount: Int, onClick: () -> Unit) {
    Box {
        SmallFloatingActionButton(
            onClick = onClick,
            containerColor = MaterialTheme.colorScheme.surfaceContainerHighest,
            contentColor = MaterialTheme.colorScheme.onSurface,
        ) {
            Icon(
                imageVector = Icons.Filled.KeyboardArrowDown,
                contentDescription = stringResource(R.string.conv_jump_to_bottom),
            )
        }
        if (unreadCount > 0) {
            Badge(
                containerColor = MaterialTheme.colorScheme.primary,
                modifier = Modifier.align(Alignment.TopEnd),
            ) {
                Text(
                    if (unreadCount > 999) stringResource(R.string.thread_unread_overflow)
                    else unreadCount.toString()
                )
            }
        }
    }
}

@Composable
private fun EmptyConversation() {
    Column(
        modifier = Modifier
            .fillMaxSize()
            .padding(32.dp),
        verticalArrangement = Arrangement.Center,
        horizontalAlignment = Alignment.CenterHorizontally,
    ) {
        Text(
            text = stringResource(R.string.conv_empty_title),
            style = MaterialTheme.typography.titleMedium,
            color = MaterialTheme.colorScheme.onSurfaceVariant,
        )
        Spacer(Modifier.size(6.dp))
        Text(
            text = stringResource(R.string.conv_empty_subtitle),
            style = MaterialTheme.typography.bodySmall,
            color = MaterialTheme.colorScheme.onSurfaceVariant,
            textAlign = TextAlign.Center,
        )
    }
}

// --- dialogs ----------------------------------------------------------------

@Composable
private fun RetentionDialog(
    current: Long,
    onDismiss: () -> Unit,
    onPick: (Long) -> Unit,
) {
    val options = remember(current) {
        if (current in Retention.presets) Retention.presets else Retention.presets + current
    }
    AlertDialog(
        onDismissRequest = onDismiss,
        title = { Text(stringResource(R.string.conv_disappearing_messages)) },
        text = {
            Column {
                options.forEach { seconds ->
                    Text(
                        text = retentionLabel(seconds),
                        style = MaterialTheme.typography.bodyLarge,
                        color = if (seconds == current) MaterialTheme.colorScheme.primary else MaterialTheme.colorScheme.onSurface,
                        modifier = Modifier
                            .fillMaxWidth()
                            .clickable { onPick(seconds) }
                            .padding(vertical = 14.dp),
                    )
                }
            }
        },
        confirmButton = {},
        dismissButton = {
            TextButton(onClick = onDismiss) { Text(stringResource(R.string.action_cancel)) }
        },
    )
}

@Composable
private fun ConfirmDialog(
    title: String,
    message: String,
    confirmLabel: String,
    onConfirm: () -> Unit,
    onDismiss: () -> Unit,
) {
    AlertDialog(
        onDismissRequest = onDismiss,
        title = { Text(title) },
        text = { Text(message) },
        confirmButton = {
            TextButton(onClick = onConfirm) {
                Text(confirmLabel, color = MaterialTheme.colorScheme.error)
            }
        },
        dismissButton = {
            TextButton(onClick = onDismiss) { Text(stringResource(R.string.action_cancel)) }
        },
    )
}

// --- row model --------------------------------------------------------------

private sealed interface ConversationRow {
    val key: String

    data class Bubble(
        val message: ConversationItem.Message,
        val grouping: BubbleGrouping,
    ) : ConversationRow {
        override val key: String get() = message.id
    }

    data class System(val event: ConversationItem.SystemEvent) : ConversationRow {
        override val key: String get() = event.id
    }

    data class DayHeader(val epochDay: Long, val timestamp: Long) : ConversationRow {
        override val key: String get() = "date-$epochDay"
    }
}

/**
 * Turns the chronological history into the newest-first row list the reversed
 * LazyColumn wants, inserting a date separator each time the day changes and
 * tagging every bubble with its position in its author's run.
 */
private fun buildRows(items: List<ConversationItem>): List<ConversationRow> {
    if (items.isEmpty()) return emptyList()

    val zone = ZoneId.systemDefault()
    val days = LongArray(items.size) { epochDay(items[it].sortTime, zone) }
    val rows = ArrayList<ConversationRow>(items.size + 8)

    for (index in items.indices.reversed()) {
        when (val item = items[index]) {
            is ConversationItem.Message ->
                rows.add(ConversationRow.Bubble(item, grouping(items, days, index)))
            is ConversationItem.SystemEvent ->
                rows.add(ConversationRow.System(item))
        }
        if (index == 0 || days[index - 1] != days[index]) {
            rows.add(ConversationRow.DayHeader(days[index], items[index].sortTime))
        }
    }
    return rows
}

private fun grouping(items: List<ConversationItem>, days: LongArray, index: Int): BubbleGrouping {
    val message = items[index] as ConversationItem.Message
    val previous = items.getOrNull(index - 1) as? ConversationItem.Message
    val next = items.getOrNull(index + 1) as? ConversationItem.Message

    val continuesFrom = previous != null &&
        previous.authorId == message.authorId &&
        message.writtenAt - previous.writtenAt <= MERGE_WINDOW_SECONDS &&
        days[index - 1] == days[index]
    val continuesInto = next != null &&
        next.authorId == message.authorId &&
        next.writtenAt - message.writtenAt <= MERGE_WINDOW_SECONDS &&
        days[index + 1] == days[index]

    return BubbleGrouping(firstInRun = !continuesFrom, lastInRun = !continuesInto)
}

/** ConversationItem has no shared timestamp accessor assumed here; this derives one. */
private val ConversationItem.sortTime: Long
    get() = when (this) {
        is ConversationItem.Message -> writtenAt
        is ConversationItem.SystemEvent -> timestamp
    }

private fun epochDay(epochSeconds: Long, zone: ZoneId): Long =
    Instant.ofEpochSecond(epochSeconds).atZone(zone).toLocalDate().toEpochDay()

private fun copyToClipboard(context: Context, text: String) {
    val clipboard = context.getSystemService(Context.CLIPBOARD_SERVICE) as? ClipboardManager ?: return
    clipboard.setPrimaryClip(ClipData.newPlainText("bounce-message", text))
}

private val weekdayFormatter: DateTimeFormatter = DateTimeFormatter.ofPattern("EEEE")
private val monthDayFormatter: DateTimeFormatter = DateTimeFormatter.ofPattern("MMMM d")
private val fullDateFormatter: DateTimeFormatter = DateTimeFormatter.ofPattern("MMMM d, yyyy")

/** The desktop client merges bubbles from one author inside a 5 minute window. */
private const val MERGE_WINDOW_SECONDS = 300L

/**
 * Scrolls to the newest message without the stutter of a long animated scroll.
 *
 * animateScrollToItem walks the list, and because chat rows are variable height
 * LazyColumn cannot know the distance up front - it measures as it goes and
 * repeatedly re-targets, which reads as several pauses on the way down. Jumping
 * to within a screenful first makes the distance known and bounded, so only the
 * final stretch animates.
 */
private suspend fun LazyListState.jumpToBottom() {
    if (firstVisibleItemIndex > SMOOTH_SCROLL_ITEMS) scrollToItem(SMOOTH_SCROLL_ITEMS)
    animateScrollToItem(0)
}

private const val SMOOTH_SCROLL_ITEMS = 12

/** A wildcard MIME so one CreateDocument launcher covers any attachment type. */
private const val SAVE_ANY_MIME = "*/*"
