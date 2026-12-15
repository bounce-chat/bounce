package chat.bounce.ui.conversation

import android.content.Context
import android.net.Uri
import android.util.Log
import android.os.SystemClock
import androidx.annotation.StringRes
import androidx.documentfile.provider.DocumentFile
import androidx.lifecycle.ViewModel
import androidx.lifecycle.ViewModelProvider
import androidx.lifecycle.viewModelScope
import androidx.lifecycle.viewmodel.initializer
import androidx.lifecycle.viewmodel.viewModelFactory
import chat.bounce.BounceApplication
import chat.bounce.R
import chat.bounce.data.ChatRepository
import chat.bounce.data.PendingShare
import chat.bounce.data.ConversationItem
import chat.bounce.data.ThreadSummary
import chat.bounce.engine.EngineClient
import chat.bounce.engine.ContentFileStore
import chat.bounce.engine.EngineHolder
import chat.bounce.engine.FileAttachment
import chat.bounce.engine.ImageAttachment
import chat.bounce.engine.Group
import chat.bounce.engine.OutgoingAttachment
import chat.bounce.engine.User
import chat.bounce.engine.releasePersisted
import chat.bounce.goengine.Goengine
import chat.bounce.notifications.BounceMessageNotifier
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.channels.Channel
import kotlinx.coroutines.delay
import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.SharingStarted
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.combine
import kotlinx.coroutines.flow.distinctUntilChanged
import kotlinx.coroutines.flow.map
import kotlinx.coroutines.flow.receiveAsFlow
import kotlinx.coroutines.flow.stateIn
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import kotlinx.coroutines.withTimeoutOrNull
import java.io.FileNotFoundException
import java.io.InputStream

/**
 * State and engine plumbing for one open conversation.
 *
 * The engine treats "which thread is on screen" as first-class state: it drives
 * connection priority, read state, and whether a message is worth a
 * notification. That means this ViewModel is not a passive projection - opening
 * and closing it are engine transactions, and [setScrolledDown] is the signal
 * the core uses to decide that a message you are already looking at should not
 * buzz your phone.
 *
 * Assumptions about the data layer (owned by the data agent), stated here so a
 * mismatch is a one-line fix rather than a hunt:
 *
 *   object ChatRepository {
 *       val profile: StateFlow<User?>
 *       val users: StateFlow<Map<String, User>>          // by user UUID
 *       val groups: StateFlow<Map<String, Group>>        // by group UUID
 *       val threads: StateFlow<List<ThreadSummary>>
 *       val messagesByThread: StateFlow<Map<String, List<ConversationItem>>>  // oldest first
 *       val typing: StateFlow<Map<String, Set<String>>>  // threadId -> user UUIDs
 *       val drafts: StateFlow<Map<String, String>>       // threadId -> text
 *       val fileProgress: StateFlow<Map<String, Double>> // fileId -> 0..1
 *   }
 *   ThreadSummary: id, name, isGroup, unreadCount, online
 *   ConversationItem.Message: id, author, writtenAt, text, seen, undeliverable,
 *       expiresAt, imageAttachments, fileAttachments, readReceipts, deliveredTo
 *   ConversationItem.SystemEvent: see SystemRow.kt
 */
class ConversationViewModel(
    private val threadId: String,
    context: Context,
) : ViewModel() {

    private val appContext = context.applicationContext

    /** Text the user has typed here, which always wins over a synced draft. */
    private val localDraft = MutableStateFlow("")
    private val pending = MutableStateFlow<List<PendingAttachment>>(emptyList())

    /**
     * Files that could not be attached, for the screen to tell the user about.
     * A channel rather than a shared flow because a share can be turned away
     * before the screen has started collecting, and a shared flow with nobody
     * listening drops what it is given.
     */
    private val refusals = Channel<AttachmentRefusal>(Channel.BUFFERED)
    val attachmentRefusals: Flow<AttachmentRefusal> = refusals.receiveAsFlow()

    private var draftPushJob: Job? = null
    private var lastLocalEdit = 0L
    private var lastDraftPublish = 0L
    private var lastTypingSignal = 0L
    private var lastScrolledDown: Boolean? = null
    private var sawGroup = false
    private var sentInSession = false
    private val markedRead = mutableSetOf<String>()

    /**
     * onCleared() runs after viewModelScope is cancelled, so the "no thread is
     * open" hand-off needs a scope that outlives this object.
     */
    private val teardownScope = CoroutineScope(SupervisorJob() + Dispatchers.IO)

    /**
     * Groups are the only threads whose id appears in the group map, so this is
     * both the thread-kind test and the routing switch for every paired
     * DM/group engine call.
     */
    private val isGroup: Boolean get() = ChatRepository.groups.value.containsKey(threadId)

    private val repoSlice = combine(
        ChatRepository.messagesByThread,
        ChatRepository.threads,
        ChatRepository.users,
        ChatRepository.groups,
        ChatRepository.profile,
    ) { messages, threads, users, groups, profile ->
        RepoSlice(
            items = messages[threadId].orEmpty(),
            summary = threads.firstOrNull { it.id == threadId },
            users = users,
            group = groups[threadId],
            me = profile?.id.orEmpty(),
            profile = profile,
        )
    }

    private val localSlice = combine(
        ChatRepository.typing,
        ChatRepository.fileProgress,
        localDraft,
        pending,
    ) { typing, progress, draft, attachments ->
        LocalSlice(typing[threadId].orEmpty(), progress, draft, attachments)
    }

    val uiState: StateFlow<ConversationUiState> = combine(repoSlice, localSlice) { repo, local ->
        build(repo, local)
    }.stateIn(
        scope = viewModelScope,
        started = SharingStarted.WhileSubscribed(STOP_TIMEOUT_MS),
        initialValue = ConversationUiState(threadId = threadId),
    )

    init {
        activeThreadId = threadId
        // Opening a thread reads everything in it. Done here as well as in the
        // engine call below so the badge clears immediately rather than waiting
        // for a round trip that never reports back.
        ChatRepository.markThreadRead(threadId)
        viewModelScope.launch {
            val client = engine() ?: return@launch
            dismissThreadNotification()
            client.setActiveThread(threadId)
            val now = System.currentTimeMillis() / 1000
            // Recorded locally too: the engine's setters write its database and
            // emit nothing, so without this the inbox would not reorder a
            // drafted thread until the next launch.
            ChatRepository.setLastOpened(threadId, now)
            if (isGroup) {
                client.groupConnectionDesired(threadId)
                client.setGroupLastOpened(threadId, now)
                client.markAllGroupMessagesAsRead(threadId)
            } else {
                client.userConnectionDesired(threadId)
                client.setDMLastOpened(threadId, now)
                client.markAllDirectMessagesAsRead(threadId)
            }
            // Older threads load a small initial tail (15 items) at startup;
            // immediately prefetch the first full page in the background.
            if (ChatRepository.hasMoreHistory(threadId) && ChatRepository.itemsIn(threadId).size < 100) {
                loadOlderHistory()
            }
        }

        // Collected rather than read once: a share can arrive while this
        // conversation is already open, in which case the ViewModel is retained
        // and init has long since finished. PendingShare.claim only yields a
        // payload addressed to this thread, so every other conversation's
        // collector sees it and declines.
        viewModelScope.launch {
            PendingShare.pending.collect { pending ->
                if (pending?.threadId != threadId) return@collect
                val payload = PendingShare.claim(threadId) ?: return@collect
                if (payload.uris.isNotEmpty()) attach(payload.uris, shared = true)
                // Appended, so a share does not silently discard something the
                // user had already typed here.
                if (payload.text.isNotBlank()) {
                    val existing = localDraft.value
                    updateDraft(if (existing.isBlank()) payload.text else "$existing\n${payload.text}")
                }
            }
        }

        viewModelScope.launch {
            ChatRepository.drafts
                .map { it[threadId].orEmpty() }
                .distinctUntilChanged()
                .collect { synced ->
                    // Drafts replicate across devices. Adopting one while the
                    // user is mid-sentence would yank the text out from under
                    // them, so a synced draft only lands during a lull.
                    if (System.currentTimeMillis() - lastLocalEdit > DRAFT_ADOPT_QUIET_MS) {
                        localDraft.value = synced
                    }
                }
        }
    }

    fun loadOlderHistory() {
        val cursor = ChatRepository.nextHistoryCursor(threadId) ?: return
        if (!ChatRepository.tryBeginLoadOlder(threadId)) return
        viewModelScope.launch {
            val client = engine()
            if (client == null) {
                ChatRepository.cancelLoadOlder(threadId)
                return@launch
            }
            try {
                client.loadThreadHistory(
                    threadId = threadId,
                    isGroup = isGroup,
                    beforeTimestamp = cursor.timestamp,
                    beforeSavedAt = cursor.savedAt,
                    beforeId = cursor.id,
                    limit = HISTORY_PAGE_SIZE,
                )
            } catch (_: Exception) {
                ChatRepository.cancelLoadOlder(threadId)
            }
        }
    }

    override fun onCleared() {
        val text = localDraft.value
        draftPushJob?.cancel()
        // Synchronously, so leaving the screen mid-keystroke cannot strand a
        // draft that the debounce had not published yet.
        ChatRepository.setDraft(threadId, text)
        // Attachments still in the composer are not kept, so neither is the
        // permission taken to serve any of them in place.
        val unsent = pending.value
        teardownScope.launch {
            unsent.forEach { giveBackPermission(it) }
            val client = engine() ?: return@launch
            client.updateDraft(threadId, text)
            // Navigation destroys the outgoing entry after the incoming one is
            // created, so blindly clearing here would wipe the thread the user
            // just opened.
            if (activeThreadId == threadId) {
                activeThreadId = ""
                client.setActiveThread("")
            }
        }
    }

    // --- composing ---------------------------------------------------------

    fun updateDraft(text: String) {
        val wasBlank = localDraft.value.isBlank()
        val isNowBlank = text.isBlank()
        localDraft.value = text
        lastLocalEdit = System.currentTimeMillis()
        signalTyping()

        if (!isNowBlank) {
            if (wasBlank) {
                // Publish the empty -> non-empty transition immediately (once, not
                // per keystroke) so the thread lifts to index 0 before the user
                // can hit Back inside the debounce window.
                ChatRepository.setLastOpened(threadId, System.currentTimeMillis() / 1000)
                ChatRepository.setDraft(threadId, text)
            }
            ChatRepository.requestThreadListScrollToTop(threadId)
        } else if (!wasBlank) {
            ChatRepository.setDraft(threadId, "")
            if (!sentInSession) {
                ChatRepository.clearThreadListScrollToTop(threadId)
            }
        }

        // Trailing debounce with a ceiling. Rescheduling on every keystroke means
        // a fast typist never reaches the delay and the draft is never published
        // at all, so the wait also shrinks as time since the last publish grows
        // and reaches zero at DRAFT_MAX_INTERVAL_MS. Typing pauses publish
        // promptly; sustained typing publishes on a steady beat.
        draftPushJob?.cancel()
        val sincePublish = System.currentTimeMillis() - lastDraftPublish
        val wait = minOf(
            DRAFT_DEBOUNCE_MS,
            (DRAFT_MAX_INTERVAL_MS - sincePublish).coerceAtLeast(0L),
        )
        draftPushJob = viewModelScope.launch {
            delay(wait)
            publishDraft(localDraft.value)
        }
    }

    /**
     * Flushes the in-memory draft into [ChatRepository] as soon as the screen
     * pauses (e.g. when navigating back), before the exit animation finishes
     * and [onCleared] runs, so the thread list immediately shows the full draft.
     */
    fun flushDraftToRepository() {
        val text = localDraft.value
        if (ChatRepository.drafts.value[threadId].orEmpty() == text) return
        if (text.isNotBlank()) {
            ChatRepository.setLastOpened(threadId, System.currentTimeMillis() / 1000)
        }
        ChatRepository.setDraft(threadId, text)
    }

    /**
     * Hands the draft to the rest of the app.
     *
     * The repository write is not an optimistic guess at what the engine will
     * say - the engine never says anything. UpdateDraft caches and replicates,
     * and the Draft event only ever arrives from *another* device, so a draft
     * typed here reaches this device's own thread list only if we put it there.
     *
     * Batched onto the same schedule as the engine call rather than done per
     * keystroke because ChatRepository.threads is SharingStarted.Eagerly, so
     * every write rebuilds every ThreadSummary whether the inbox is on screen or
     * not.
     */
    private suspend fun publishDraft(text: String) {
        lastDraftPublish = System.currentTimeMillis()
        if (text.isNotBlank()) {
            ChatRepository.setLastOpened(threadId, System.currentTimeMillis() / 1000)
        }
        ChatRepository.setDraft(threadId, text)
        engine()?.updateDraft(threadId, text)
    }

    fun send(text: String, attachments: List<PendingAttachment>) {
        val body = text.trim().limitCodePoints(MAX_CHARACTERS)
        if (body.isEmpty() && attachments.isEmpty()) return

        sentInSession = true
        val sentIds = attachments.mapTo(HashSet()) { it.id }
        localDraft.value = ""
        pending.update { current -> current.filterNot { it.id in sentIds } }
        draftPushJob?.cancel()
        // The text just became a message, so the row must stop advertising it as
        // unsent. Cleared here rather than left to the engine round trip, which
        // never reports back.
        ChatRepository.setDraft(threadId, "")
        // Raised here rather than after the engine call: this thread is about to
        // become the newest in the list, and the request has to be standing by
        // the time the user backs out - which can happen before a blocking send
        // returns.
        ChatRepository.requestThreadListScrollToTop(threadId)

        // The engine reports the sent message when it has finished sending, which for a large attachment is
        // after hashing the whole file, and for one it has to copy in, after the copy. The message is shown
        // from the composer's own data if that takes noticeably long; a quick send is drawn once, as the real
        // message. See ChatRepository.beginPendingSend.
        // The handle is also the send's action ID, which the engine echoes on both DisplaySent* and ActionResult
        // so the report finds this pending send and not merely the oldest one on the thread.
        val handle = EngineClient.newActionId()
        ChatRepository.beginPendingSend(
            ConversationItem.Message(
                id = handle,
                threadId = threadId,
                authorId = ChatRepository.currentUserId,
                text = body,
                writtenAt = System.currentTimeMillis() / 1000,
                seen = true,
                undeliverable = false,
                outgoing = true,
                imageAttachments = attachments.filter { it.isImage }
                    .map { ImageAttachment(id = it.id, name = it.name, size = it.size.coerceAtLeast(0)) },
                fileAttachments = attachments.filterNot { it.isImage }
                    .map { FileAttachment(id = it.id, name = it.name, size = it.size.coerceAtLeast(0)) },
            ),
        )
        viewModelScope.launch {
            delay(PENDING_SEND_DELAY_MS)
            ChatRepository.showPendingSend(threadId, handle)
        }

        viewModelScope.launch {
            val client = engine() ?: return@launch
            val outgoing = attachments.map {
                OutgoingAttachment(
                    id = it.id,
                    location = it.location,
                    name = it.name,
                    // Zero asks the engine to find the size out for itself
                    size = it.size.coerceAtLeast(0),
                    inPlace = it.whenLarge == LargeFile.IN_PLACE,
                    copyIn = it.whenLarge == LargeFile.COPY,
                )
            }
            val sent = runCatching {
                if (isGroup) {
                    client.sendGroupMessage(threadId, body, outgoing, handle)
                } else {
                    client.sendDirectMessage(threadId, body, outgoing, handle)
                }
            }
            if (sent.isFailure) {
                Log.e(TAG, "message was not sent", sent.exceptionOrNull())
                ChatRepository.failPendingSend(threadId, handle)
            }
            client.updateDraft(threadId, "")
        }
    }

    /**
     * Adds files the user picked with one of the composer's pickers.
     *
     * Nothing is copied. Each attachment keeps the content URI it was picked
     * as, and the engine reads it through that when the message is sent; see
     * [takeAttachment] for how it is decided what happens to a large one.
     */
    fun addAttachments(uris: List<Uri>) = attach(uris, shared = false)

    private fun attach(uris: List<Uri>, shared: Boolean) {
        if (uris.isEmpty()) return
        viewModelScope.launch(Dispatchers.IO) {
            // Every step asks another app's provider, and a provider can throw
            // anything. One that does costs its own attachment, not the app.
            val taken = uris.map { uri ->
                runCatching { takeAttachment(appContext, uri, shared) }.getOrElse {
                    Log.w(TAG, "could not take an attachment, authority=${uri.authority}", it)
                    Intake.Unreadable(UNNAMED_ATTACHMENT)
                }
            }

            val ready = taken.filterIsInstance<Intake.Ready>().map { it.attachment }
            if (ready.isNotEmpty()) pending.update { it + ready }

            val tooLarge = taken.filterIsInstance<Intake.TooLargeToShare>().map { it.name }
            if (tooLarge.isNotEmpty()) refusals.send(AttachmentRefusal.TooLargeToShare(tooLarge))
            val unreadable = taken.filterIsInstance<Intake.Unreadable>().map { it.name }
            if (unreadable.isNotEmpty()) refusals.send(AttachmentRefusal.Unreadable(unreadable))
        }
    }

    fun removeAttachment(id: String) {
        val removed = pending.value.firstOrNull { it.id == id }
        pending.update { current -> current.filterNot { it.id == id } }
        if (removed != null) teardownScope.launch { giveBackPermission(removed) }
    }

    /**
     * Gives back the permission that was taken to serve [attachment] in place,
     * for an attachment that is not going to be sent after all. One that is
     * sent keeps it: from then on it is the engine that says when the file is
     * finished with, through [ContentFileStore.release].
     */
    private fun giveBackPermission(attachment: PendingAttachment) {
        if (attachment.tookPermission) appContext.contentResolver.releasePersisted(attachment.uri)
    }

    // --- reading -----------------------------------------------------------

    fun markRead(itemId: String) {
        if (!markedRead.add(itemId)) return
        val item = ChatRepository.messagesByThread.value[threadId]
            ?.firstOrNull { it.id == itemId } as? ConversationItem.Message ?: return
        // System rows never count as unread, so only messages are marked.
        if (item.seen) return
        // Locally too, not just in the engine. MarkAsRead persists and broadcasts
        // a read receipt but never loops a MessageSeen event back to this device
        // - that callback only fires for receipts from *other* sync devices - so
        // without this the item stays unseen in memory and the thread list's
        // unread badge only ever grows.
        ChatRepository.markSeen(itemId)
        val frameType = if (isGroup) Goengine.TypeGroupMessage else Goengine.TypeDirectMessage
        viewModelScope.launch { engine()?.markAsRead(itemId, frameType) }
    }

    fun markAllRead() {
        ChatRepository.markThreadRead(threadId)
        viewModelScope.launch {
            val client = engine() ?: return@launch
            dismissThreadNotification()
            if (isGroup) client.markAllGroupMessagesAsRead(threadId)
            else client.markAllDirectMessagesAsRead(threadId)
        }
    }

    /**
     * Opens the DM with a group member and hands the thread ID back to navigate.
     *
     * setOpenDM is what puts the thread in the inbox - a contact you have never
     * messaged has no row until then - and the engine answers it with SetDMState.
     * The callback fires immediately rather than after the engine call, because
     * the conversation screen can build itself from an empty thread and blocking
     * navigation on a bound call would stall the tap for as long as it takes.
     */
    fun openDirectMessageWith(userId: String, onOpened: (String) -> Unit) {
        BounceApplication.scope.launch {
            val client = engine() ?: return@launch
            runCatching {
                client.setOpenDM(userId, true)
                client.userConnectionDesired(userId)
            }.onFailure { Log.w(TAG, "open DM $userId failed", it) }
        }
        onOpened(userId)
    }

    fun setScrolledDown(value: Boolean) {
        if (lastScrolledDown == value) return
        lastScrolledDown = value
        viewModelScope.launch { engine()?.setScrolledDown(threadId, value) }
    }

    // --- attachments -------------------------------------------------------

    /**
     * Downloads a file too large to embed into the document the user created
     * for it with the system's save dialog.
     *
     * The engine writes each chunk straight into [destination] as it arrives
     * and the file stays there, the user's own, when the message is deleted.
     * Nothing is kept in the app's storage. [onRefused] is called when the
     * place the user chose cannot be downloaded to; see
     * [takeDownloadDestination].
     */
    fun downloadFile(fileId: String, destination: Uri, onRefused: () -> Unit) {
        viewModelScope.launch {
            val client = engine()
            val usable = client != null && withContext(Dispatchers.IO) {
                // A provider answers these calls, and one that throws must not
                // take the screen down with it.
                runCatching { takeDownloadDestination(appContext, destination) }
                    .onFailure { Log.w(TAG, "could not use a download destination, authority=${destination.authority}", it) }
                    .getOrDefault(false)
            }
            if (client == null || !usable) {
                // The save dialog has already created the document, empty.
                withContext(Dispatchers.IO) { discardDownloadDestination(appContext, destination) }
                if (client != null) onRefused()
                return@launch
            }
            client.downloadFileToDisk(fileId, destination.toString())
        }
    }

    /**
     * Copies an attachment the app already holds out to a location the user
     * picked.
     *
     * Deliberately not [downloadFile], which is a different operation despite
     * the similar name: that one asks the engine to fetch a large file from
     * peers, and what it writes is the only copy. This one copies a file that
     * is already here: a small one out of the engine's own storage, or a large
     * one to a second place. Both go through a destination Uri from the system
     * picker, because that is the only way an app holding no storage permission
     * can write somewhere the user can find.
     *
     * The source is wherever the engine says the file is, which for a large
     * file is the place it was attached from or downloaded to.
     */
    fun exportAttachment(fileId: String, destination: Uri, onResult: (Boolean) -> Unit) {
        viewModelScope.launch {
            val client = engine()
            if (client == null) {
                onResult(false)
                return@launch
            }
            val source = client.fileSource(fileId)
            val saved = withContext(Dispatchers.IO) {
                runCatching {
                    if (source.isNullOrEmpty()) {
                        Log.w(TAG, "no on-disk path for attachment $fileId")
                        return@runCatching false
                    }
                    appContext.contentResolver.openOutputStream(destination)?.use { out ->
                        // Streamed rather than read through the engine: an
                        // attachment can be hundreds of megabytes and
                        // GetFileData would materialize all of it as a byte[]
                        // crossing JNI.
                        openLocation(source).use { it.copyTo(out) }
                        true
                    } == true
                }.getOrElse {
                    Log.w(TAG, "could not export attachment $fileId", it)
                    false
                }
            }
            onResult(saved)
        }
    }

    /**
     * Exports several attachments into a directory the user picked.
     *
     * A message can carry more than one file, and CreateDocument names exactly
     * one, so asking for a folder once beats putting the user through a picker
     * per attachment. Reports how many of how many landed rather than a bare
     * success: a partial write is the interesting case and silently claiming
     * success would hide it.
     */
    fun exportAttachmentsToTree(
        tree: Uri,
        attachments: List<Pair<String, String>>,
        onResult: (saved: Int, total: Int) -> Unit,
    ) {
        viewModelScope.launch {
            val client = engine()
            if (client == null) {
                onResult(0, attachments.size)
                return@launch
            }
            // Resolved before switching to IO so each path is one engine call,
            // not one per retry inside the count loop.
            val sources = attachments.associate { (id, _) -> id to client.fileSource(id) }
            val saved = withContext(Dispatchers.IO) {
                val dir = DocumentFile.fromTreeUri(appContext, tree)
                if (dir == null) 0 else attachments.count { (id, name) ->
                    runCatching {
                        val source = sources[id]
                        if (source.isNullOrEmpty()) {
                            Log.w(TAG, "no on-disk path for attachment $id")
                            return@runCatching false
                        }
                        val doc = dir.createFile(mimeForFileName(name), name) ?: return@runCatching false
                        appContext.contentResolver.openOutputStream(doc.uri)?.use { out ->
                            openLocation(source).use { it.copyTo(out) }
                            true
                        } == true
                    }.getOrElse {
                        Log.w(TAG, "could not export attachment $id", it)
                        false
                    }
                }
            }
            onResult(saved, attachments.size)
        }
    }

    /**
     * Stops a large download and removes what had arrived of it.
     *
     * The engine reports nothing when a download is cancelled, so the row is
     * taken out of its downloading state here: before the call, so the tap is
     * answered at once, and again after it, because a chunk that landed in
     * between will have reported progress.
     */
    fun cancelDownload(fileId: String) {
        ChatRepository.clearFileProgress(fileId)
        viewModelScope.launch {
            engine()?.cancelDownload(fileId)
            ChatRepository.clearFileProgress(fileId)
        }
    }

    // --- thread management -------------------------------------------------

    fun setRetention(seconds: Long) {
        viewModelScope.launch {
            val client = engine() ?: return@launch
            if (isGroup) client.setGroupRetention(threadId, seconds)
            else client.setDMRetention(threadId, seconds)
        }
    }

    fun hideChat() {
        // Launched on the application scope because ConversationScreen pops
        // immediately after invoking hideChat(), cancelling viewModelScope.
        BounceApplication.scope.launch {
            val client = engine() ?: return@launch
            if (!isGroup) {
                runCatching { client.setOpenDM(threadId, false) }
                    .onFailure { Log.w(TAG, "hide chat $threadId failed", it) }
            }
        }
    }

    fun setMutedUntil(until: Long) {
        viewModelScope.launch {
            val client = engine() ?: return@launch
            if (isGroup) client.setGroupMutedUntil(threadId, until)
            else client.setDMMutedUntil(threadId, until)
        }
    }

    fun clearHistory() {
        viewModelScope.launch {
            val client = engine() ?: return@launch
            if (isGroup) client.clearGroupChatHistory(threadId)
            else client.clearDMChatHistory(threadId)
        }
    }

    // --- internals ---------------------------------------------------------

    private fun signalTyping() {
        // The core already debounces before it puts a typing frame on the wire;
        // this throttle only keeps us off the JNI boundary on every keystroke.
        val now = SystemClock.elapsedRealtime()
        if (now - lastTypingSignal < TYPING_THROTTLE_MS) return
        lastTypingSignal = now
        viewModelScope.launch {
            val client = engine() ?: return@launch
            if (isGroup) client.typingInGroup(threadId) else client.typingInDirectMessage(threadId)
        }
    }

    /**
     * Takes this thread's notification out of the shade, because reading the
     * messages on this device is what the notification was for.
     *
     * The engine clears a notification itself for a *single* message - MarkAsRead
     * calls ClearNotification - but MarkAll*MessagesAsRead does not, and that is
     * what both local read paths use. Hence the asymmetry this fixes: the same
     * messages read on another sync device did clear the notification, because
     * that arrives here as a read receipt and the receipt handler clears.
     *
     * Handled here rather than in the engine because a notification is per
     * thread, so one cancel is the whole job where the engine would have to emit
     * a clear per message. Note this means the desktop client still has the
     * original behaviour.
     *
     * Call sites invoke this only after [engine] has resolved: the notifier is
     * created by the same service that owns the engine, so before that there is
     * nothing to call. A notification left in the shade by a process that has
     * since been reclaimed still cancels correctly - clearThread cancels by id
     * and does not need the in-memory history that was lost with the process.
     */
    private suspend fun dismissThreadNotification() {
        BounceMessageNotifier.current?.clearThread(threadId)
    }

    /**
     * The service may still be starting the engine when a notification deep
     * link lands us here, so calls wait for it rather than being dropped.
     */
    private suspend fun engine(): EngineClient? = withTimeoutOrNull(ENGINE_WAIT_MS) {
        var client = EngineHolder.client
        while (client == null) {
            delay(ENGINE_POLL_MS)
            client = EngineHolder.client
        }
        client
    }

    /**
     * Opens a file for reading from the content URI [EngineClient.fileSource]
     * gave for it: the user's own for a large file, the app's own provider for
     * one the engine keeps, which decrypts as it is read.
     */
    private fun openLocation(source: String): InputStream =
        appContext.contentResolver.openInputStream(Uri.parse(source))
            ?: throw FileNotFoundException("the provider returned no stream")

    private fun build(repo: RepoSlice, local: LocalSlice): ConversationUiState {
        val group = repo.group
        if (group != null) sawGroup = true
        val user = repo.users[threadId]
        val isGroupThread = repo.summary?.isGroup ?: (group != null)
        val amAdmin = group != null && repo.me in group.admins
        val amMember = group == null || group.users.any { it.id == repo.me }

        val composer = when {
            group != null && group.isPendingInvite -> ComposerState.Disabled(R.string.conv_composer_invite_pending)
            group != null && !amMember -> ComposerState.Disabled(R.string.conv_composer_removed)
            group != null && group.restrictPosting && !amAdmin -> ComposerState.Disabled(R.string.conv_composer_restricted)
            user?.blocked == true -> ComposerState.Disabled(R.string.conv_composer_blocked)
            else -> ComposerState.Enabled
        }

        val mutedUntil = group?.mutedUntil ?: user?.state?.mutedUntil ?: 0L
        val typing = local.typing - repo.me
        val isSelf = threadId == repo.me && repo.me.isNotEmpty()
        val self = repo.profile?.takeIf { isSelf }
        val retention = group?.retention ?: self?.state?.retention ?: user?.state?.retention ?: 0L

        return ConversationUiState(
            threadId = threadId,
            loading = !sawGroup && repo.summary == null && group == null && user == null && !isSelf,
            removed = sawGroup && group == null,
            // `self` first: a note-to-self thread has no entry in `users` -
            // InitialState.Users is queried with `profile = false` - and no
            // summary at all until it has messages, so without the profile
            // fallback the header renders blank.
            title = self?.displayName ?: repo.summary?.name ?: group?.name ?: user?.displayName.orEmpty(),
            isGroup = isGroupThread,
            avatarImages = self?.images ?: group?.images ?: user?.images ?: emptyList(),
            items = repo.items,
            users = repo.users,
            currentUserId = repo.me,
            isSelfThread = isSelf,
            online = repo.summary?.online == true,
            memberCount = group?.users?.size ?: 0,
            unreadCount = repo.summary?.unreadCount ?: 0,
            muted = mutedUntil == Goengine.MutedForever || mutedUntil > System.currentTimeMillis() / 1000,
            retention = retention,
            blocked = user?.blocked == true,
            typingNames = typing.mapNotNull { repo.users[it]?.displayName?.takeIf(String::isNotBlank) },
            draft = local.draft,
            pendingAttachments = local.pending,
            fileProgress = local.fileProgress,
            composer = composer,
        )
    }

    private data class RepoSlice(
        val items: List<ConversationItem>,
        val summary: ThreadSummary?,
        val users: Map<String, User>,
        val group: Group?,
        val me: String,
        val profile: User?,
    )

    private data class LocalSlice(
        val typing: Set<String>,
        val fileProgress: Map<String, Double>,
        val draft: String,
        val pending: List<PendingAttachment>,
    )

    companion object {
        val MAX_CHARACTERS: Int = Goengine.MaximumMessageCharacters.toInt()

        private const val DRAFT_DEBOUNCE_MS = 300L

        /**
         * How long a send may take before the message is drawn from the
         * composer's data rather than waited for. Text and small files come
         * back from the engine well inside this, so they never flicker through
         * a pending state; a large file being hashed shows pending instead.
         */
        private const val PENDING_SEND_DELAY_MS = 300L

        /**
         * Longest a draft can go unpublished while the user keeps typing.
         * UpdateDraft is cheap on the engine side - marshal, sign, cache, no
         * database write - so this is about bounding how much is lost if the
         * process dies, not about protecting the engine.
         */
        private const val DRAFT_MAX_INTERVAL_MS = 2_000L
        private const val DRAFT_ADOPT_QUIET_MS = 3_000L
        private const val TYPING_THROTTLE_MS = 4_000L
        private const val STOP_TIMEOUT_MS = 5_000L
        private const val ENGINE_WAIT_MS = 30_000L
        private const val ENGINE_POLL_MS = 100L
        private const val HISTORY_PAGE_SIZE = 200

        /**
         * The thread this process last told the engine about. Shared because
         * two ConversationViewModels overlap during a thread-to-thread
         * navigation and only the newest one owns the active-thread slot.
         */
        @Volatile
        private var activeThreadId: String = ""

        fun factory(threadId: String, context: Context): ViewModelProvider.Factory = viewModelFactory {
            initializer { ConversationViewModel(threadId, context) }
        }
    }
}

/**
 * A file the user picked but has not sent yet. Nothing has been copied: [uri]
 * is where the file is, and the engine reads it from there when the message is
 * sent.
 *
 * @param size in bytes, or negative when the provider does not say.
 * @param whenLarge what the engine does with the file if it is over its embed
 *   limit.
 * @param tookPermission true when attaching this took the lasting permission
 *   to read [uri], which is given back if the attachment is never sent.
 */
data class PendingAttachment(
    val id: String,
    val uri: Uri,
    val name: String,
    val size: Long,
    val isImage: Boolean,
    val whenLarge: LargeFile,
    val tookPermission: Boolean = false,
)

/** Files that were not attached, with the names they would have had. */
sealed interface AttachmentRefusal {
    val names: List<String>

    /** Shared in from another app, and too large to be read while the share lasts. */
    data class TooLargeToShare(override val names: List<String>) : AttachmentRefusal

    /** Could not be opened at all. */
    data class Unreadable(override val names: List<String>) : AttachmentRefusal
}

sealed interface ComposerState {
    data object Enabled : ComposerState

    data class Disabled(@StringRes val reason: Int) : ComposerState
}

data class ConversationUiState(
    val threadId: String = "",
    val loading: Boolean = true,
    val removed: Boolean = false,
    val title: String = "",
    val isGroup: Boolean = false,
    val avatarImages: List<String> = emptyList(),
    val items: List<ConversationItem> = emptyList(),
    val users: Map<String, User> = emptyMap(),
    val currentUserId: String = "",
    val isSelfThread: Boolean = false,
    val online: Boolean = false,
    val memberCount: Int = 0,
    val unreadCount: Int = 0,
    val muted: Boolean = false,
    val retention: Long = 0L,
    val blocked: Boolean = false,
    val typingNames: List<String> = emptyList(),
    val draft: String = "",
    val pendingAttachments: List<PendingAttachment> = emptyList(),
    val fileProgress: Map<String, Double> = emptyMap(),
    val composer: ComposerState = ComposerState.Enabled,
)

/** Truncates on code points, matching the engine's rune-count limit. */
internal fun String.limitCodePoints(max: Int): String =
    if (codePointCount(0, length) <= max) this else substring(0, offsetByCodePoints(0, max))

private const val TAG = "BounceConversation"

/**
 * Best-effort MIME from the filename. SAF needs a type to create a document;
 * getting it wrong only affects which app claims the file by default, so an
 * unknown extension falls back to a generic binary rather than guessing.
 */
private fun mimeForFileName(name: String): String =
    android.webkit.MimeTypeMap.getSingleton()
        .getMimeTypeFromExtension(name.substringAfterLast('.', "").lowercase())
        ?: "application/octet-stream"
