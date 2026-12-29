package chat.bounce.data

import android.util.Log
import java.util.concurrent.ConcurrentHashMap
import java.util.concurrent.atomic.AtomicReference
import chat.bounce.engine.BulkUpdate
import chat.bounce.engine.DMState
import chat.bounce.engine.Device
import chat.bounce.engine.EngineClient
import chat.bounce.engine.Group
import chat.bounce.engine.GroupActorUpdate
import chat.bounce.engine.HistoryCursor
import chat.bounce.engine.InitialState
import chat.bounce.engine.Listener
import chat.bounce.engine.ReadReceipt
import chat.bounce.engine.SecurityStatus
import chat.bounce.engine.Settings
import chat.bounce.engine.User
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.channels.BufferOverflow
import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.MutableSharedFlow
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.SharedFlow
import kotlinx.coroutines.flow.SharingStarted
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asSharedFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.flow.combine
import kotlinx.coroutines.flow.stateIn
import kotlinx.coroutines.flow.update

/** Where the engine is in a first-run catch-up from a paired device. */
sealed interface InitialSyncState {
    data object Idle : InitialSyncState
    data object Starting : InitialSyncState
    data class Progress(
        val fraction: Double,
        val completed: Int = 0,
        val total: Int = 0,
    ) : InitialSyncState
    data object Preparing : InitialSyncState
    data object Complete : InitialSyncState

    /** True while the UI should show a blocking "setting up" state. */
    val isRunning: Boolean
        get() = this is Starting || this is Progress || this is Preparing
}

/**
 * Things the UI must *react* to rather than render: they have no resting state,
 * so they cannot live in a StateFlow without the UI having to remember whether
 * it has already handled them.
 */
sealed interface RepositoryEffect {
    data class ShowError(val message: String) : RepositoryEffect
    data class GroupDeleted(
        val groupId: String,
        val actorId: String,
        val groupName: String = "",
        val actorName: String = "",
    ) : RepositoryEffect
    data class RemovedFromGroup(
        val groupId: String,
        val actorId: String,
        val groupName: String = "",
        val actorName: String = "",
        val wasInvite: Boolean = false,
    ) : RepositoryEffect

    /** The invite was rolled back by consensus; the group never really existed. */
    data class GroupRolledBack(val groupId: String) : RepositoryEffect

    data class SyncDeviceRejected(val peer: String) : RepositoryEffect

    /** The other device answered, and this one could not use the profile it sent. */
    data class SyncDeviceProfileRefused(val reason: String) : RepositoryEffect
    data class SyncDeviceAccepted(val userId: String, val references: Boolean) : RepositoryEffect
    data object SyncDeviceAdded : RepositoryEffect
    data class AddUserRejected(val peer: String) : RepositoryEffect
    data class UserAdded(val userId: String, val displayName: String = "") : RepositoryEffect
    data object EncryptedDeviceAdded : RepositoryEffect
    data object EncryptedDeviceRejected : RepositoryEffect

    /**
     * A device key hash stopped matching. The device can still be seen but must
     * not be managed until the user re-verifies it.
     */
    data class EncryptedDeviceManageable(val deviceId: String, val manageable: Boolean) :
        RepositoryEffect

    /** This device's access was revoked from another device; the app is now useless. */
    data object ThisDeviceRevoked : RepositoryEffect

    /** The profile was created on this device; onboarding is finished. */
    data class ProfileCreated(val userId: String) : RepositoryEffect

    /** The engine is shutting down of its own accord. */
    data object EngineQuit : RepositoryEffect
}

/**
 * The single in-memory view of the engine's state.
 *
 * Process-scoped for the same reason [chat.bounce.engine.EngineHolder] is: the
 * foreground service keeps running with no Activity, and the state it
 * accumulates while backgrounded has to still be there when an Activity is
 * recreated. A ViewModel-scoped repository would throw away every message
 * received while the UI was gone, then need a full reload to get it back.
 *
 * THREADING - all mutators are safe to call from any thread. Writes go through
 * MutableStateFlow.update, which is an atomic compare-and-set, so a mutator's
 * lambda may run more than once and must stay free of side effects. In practice
 * [EngineEventPump] is the only writer for engine-driven state, so contention is
 * limited to optimistic UI updates racing the pump.
 */
object ChatRepository {

    // Owns the derived `threads` flow. Never cancelled: the object outlives every
    // Activity and Service, and a cancelled scope would silently stop updating.
    private val scope = CoroutineScope(SupervisorJob() + Dispatchers.Default)

    private val _profile = MutableStateFlow<User?>(null)
    val profile: StateFlow<User?> = _profile.asStateFlow()

    private val _initialStateLoaded = MutableStateFlow(false)

    /**
     * True once [applyInitialState] has installed a snapshot from the engine.
     *
     * The startup gate needs this and cannot infer it from anything else. A null
     * [profile] is ambiguous on its own - it means either "this is a first run"
     * or "the snapshot has not arrived yet" - and EngineHolder.client goes
     * non-null the instant the engine object exists, which is *before*
     * GetInitialState is even called, let alone returned. Guessing across that
     * window shows the first-run flow to an existing user.
     */
    val initialStateLoaded: StateFlow<Boolean> = _initialStateLoaded.asStateFlow()

    private val _settings = MutableStateFlow(Settings())
    val settings: StateFlow<Settings> = _settings.asStateFlow()

    private val _users = MutableStateFlow<Map<String, User>>(emptyMap())
    val users: StateFlow<Map<String, User>> = _users.asStateFlow()

    private val _groups = MutableStateFlow<Map<String, Group>>(emptyMap())
    val groups: StateFlow<Map<String, Group>> = _groups.asStateFlow()

    private val _devices = MutableStateFlow<List<Device>>(emptyList())
    val devices: StateFlow<List<Device>> = _devices.asStateFlow()

    /** Encrypted device IDs currently reported as unmanageable, awaiting user decision. */
    private val _unmanageableDevices = MutableStateFlow<Set<String>>(emptySet())
    val unmanageableDevices: StateFlow<Set<String>> = _unmanageableDevices.asStateFlow()

    fun setDeviceUnmanageable(deviceId: String, unmanageable: Boolean) {
        _unmanageableDevices.update { current ->
            if (unmanageable) current + deviceId else current - deviceId
        }
    }

    /** Thread ID to items, oldest first. */
    private val _messagesByThread = MutableStateFlow<Map<String, List<ConversationItem>>>(emptyMap())
    val messagesByThread: StateFlow<Map<String, List<ConversationItem>>> =
        _messagesByThread.asStateFlow()

    /** Thread ID -> whether older history remains in the engine database. */
    private val _threadHasMore = MutableStateFlow<Map<String, Boolean>>(emptyMap())

    /** Thread ID -> engine-provided exclusive cursor for the next LoadThreadHistory page. */
    private val _threadNextCursor = MutableStateFlow<Map<String, HistoryCursor>>(emptyMap())

    /** Thread IDs currently waiting on an in-flight LoadThreadHistory page. */
    private val _threadLoadingOlder = MutableStateFlow<Set<String>>(emptySet())

    /** Thread ID -> count of unread incoming messages that live in unloaded older pages. */
    private val _unloadedUnread = MutableStateFlow<Map<String, Int>>(emptyMap())

    private val itemComparator = compareBy<ConversationItem>({ it.timestamp }, { it.savedAt }, { it.id })

    private val _drafts = MutableStateFlow<Map<String, String>>(emptyMap())
    val drafts: StateFlow<Map<String, String>> = _drafts.asStateFlow()

    /**
     * When each thread was last opened, thread ID to unix seconds.
     *
     * Held here rather than read off the User/Group DTOs because
     * SetDMLastOpened and SetGroupLastOpened write the engine's database and
     * emit nothing, so the DTOs only carry a value that is correct as of the
     * last snapshot. Seeded from that snapshot, then maintained by whoever opens
     * a thread.
     */
    private val _lastOpened = MutableStateFlow<Map<String, Long>>(emptyMap())
    val lastOpened: StateFlow<Map<String, Long>> = _lastOpened.asStateFlow()

    fun setLastOpened(threadId: String, timestamp: Long) {
        _lastOpened.update { it + (threadId to timestamp) }
    }

    /** Thread ID to the users currently typing in it. Threads with nobody typing are absent. */
    private val _typing = MutableStateFlow<Map<String, Set<String>>>(emptyMap())
    val typing: StateFlow<Map<String, Set<String>>> = _typing.asStateFlow()

    private val _onlineUsers = MutableStateFlow<Set<String>>(emptySet())
    val onlineUsers: StateFlow<Set<String>> = _onlineUsers.asStateFlow()

    private val _networkOnline = MutableStateFlow(false)
    val networkOnline: StateFlow<Boolean> = _networkOnline.asStateFlow()

    private val _securityStatus = MutableStateFlow<SecurityStatus?>(null)
    val securityStatus: StateFlow<SecurityStatus?> = _securityStatus.asStateFlow()

    /**
     * True once the network has connected at least once during the current
     * engine session. Distinguishes the initial startup bootstrap ("Connecting
     * to the network…") from a later disconnect ("Network connection lost").
     */
    private val _networkHasBeenOnline = MutableStateFlow(false)
    val networkHasBeenOnline: StateFlow<Boolean> = _networkHasBeenOnline.asStateFlow()

    /**
     * This install has been revoked by another of the user's devices.
     *
     * Terminal: the engine refuses to start the network while the revoked row is
     * in its database, so this never goes back to false within a session and is
     * deliberately left out of [clear] - dropping it during an engine restart
     * would show "offline" for the reconnect that is never going to happen.
     */
    private val _deviceRevoked = MutableStateFlow(false)
    val deviceRevoked: StateFlow<Boolean> = _deviceRevoked.asStateFlow()

    /**
     * Thread ID of a conversation that just moved to the top of the inbox (by
     * sending a message or typing a draft), or null when no scroll-to-top is
     * pending.
     *
     * Holding the target thread ID rather than a plain boolean lets the thread
     * list keep index 0 pinned until that thread actually lands at index 0,
     * avoiding Compose's LazyColumn key-anchoring race when the inbox state
     * refreshes a frame after returning from the conversation.
     */
    private val _scrollThreadListToTop = MutableStateFlow<String?>(null)
    val scrollThreadListToTop: StateFlow<String?> = _scrollThreadListToTop.asStateFlow()

    /**
     * Sending or drafting moves [threadId] to the top of the list, so the inbox
     * should be showing the top when the user returns to it rather than
     * wherever they had scrolled to before opening the conversation.
     */
    fun requestThreadListScrollToTop(threadId: String) {
        _scrollThreadListToTop.value = threadId
    }

    fun clearThreadListScrollToTop(threadId: String) {
        _scrollThreadListToTop.update { current -> if (current == threadId) null else current }
    }

    /**
     * Another of our own devices is currently in the foreground. The engine
     * already uses this to suppress notifications; the UI uses it to explain why
     * this device is quiet.
     */
    private val _anotherDeviceActive = MutableStateFlow(false)
    val anotherDeviceActive: StateFlow<Boolean> = _anotherDeviceActive.asStateFlow()

    private val _initialSync = MutableStateFlow<InitialSyncState>(InitialSyncState.Idle)
    val initialSync: StateFlow<InitialSyncState> = _initialSync.asStateFlow()

    /**
     * Device name entered during the "link to an existing profile" onboarding
     * flow. Held here rather than only inside OnboardingScreen so EngineEventPump
     * applies and broadcasts it once sync finishes, even if the screen leaves
     * composition while importing.
     */
    private val pendingLinkDeviceName = AtomicReference<String?>(null)

    fun setPendingLinkDeviceName(name: String?) {
        pendingLinkDeviceName.set(name)
    }

    fun consumePendingLinkDeviceName(): String? = pendingLinkDeviceName.getAndSet(null)

    /** File UUID to download fraction in 0..1. */
    private val _fileProgress = MutableStateFlow<Map<String, Double>>(emptyMap())
    val fileProgress: StateFlow<Map<String, Double>> = _fileProgress.asStateFlow()

    /**
     * A message-ID index over [messagesByThread].
     *
     * Notifications look a message up by ID on every post, and MessageDelivered
     * fires once per (message, recipient) - both would otherwise scan every
     * thread. Kept as a ConcurrentHashMap rather than a StateFlow because
     * nothing observes it as a flow and copying a 20k+ immutable map on every
     * event is quadratic under outgoing sync bursts.
     */
    private val messageIndex = ConcurrentHashMap<String, ConversationItem.Message>()

    /**
     * Messages this device is sending that the engine has not reported back yet,
     * oldest first per thread. The engine answers sends in order, so the next
     * DisplaySent* on a thread completes the oldest pending send there.
     *
     * A pending send is only *shown* if it is still outstanding after a short
     * delay (see ConversationViewModel.send): a text-only message comes back
     * from the engine inside that window and is drawn once, as the real thing,
     * while one with a large attachment to hash shows as pending first.
     */
    private class PendingSend(val item: ConversationItem.Message, var shown: Boolean = false)
    private val pendingSends = HashMap<String, ArrayDeque<PendingSend>>()

    // DROP_OLDEST rather than suspend: an effect emitted from the pump must never
    // block the engine's event stream because no Activity is currently collecting.
    private val _effects = MutableSharedFlow<RepositoryEffect>(
        replay = 0,
        extraBufferCapacity = 64,
        onBufferOverflow = BufferOverflow.DROP_OLDEST,
    )
    val effects: SharedFlow<RepositoryEffect> = _effects.asSharedFlow()

    /** Empty until a profile exists. Read directly rather than collected; it changes once. */
    val currentUserId: String get() = _profile.value?.id.orEmpty()

    private data class ThreadInputs(
        val users: Map<String, User>,
        val groups: Map<String, Group>,
        val items: Map<String, List<ConversationItem>>,
        val unloadedUnread: Map<String, Int>,
        val loaded: Boolean,
    )

    // Two-stage combine: the typed overloads stop at five flows and the derivation
    // needs six. Gating on _initialStateLoaded keeps threads empty while
    // applyInitialState is writing each backing flow, so LazyColumn never renders
    // a half-populated fallback-sorted list and anchors on the wrong key.
    private val threadInputs: Flow<ThreadInputs> =
        combine(users, groups, messagesByThread, _unloadedUnread, _initialStateLoaded) { u, g, items, unloaded, loaded ->
            if (!loaded) ThreadInputs(emptyMap(), emptyMap(), emptyMap(), emptyMap(), loaded = false)
            else ThreadInputs(u, g, items, unloaded, loaded = true)
        }

    /**
     * Every visible conversation, newest activity first.
     *
     * Eagerly started: the notification layer and the service read
     * `threads.value` synchronously when there is no UI collecting.
     */
    val threads: StateFlow<List<ThreadSummary>> =
        combine(threadInputs, drafts, onlineUsers, profile, lastOpened) {
                input, draftText, online, me, opened ->
            buildThreads(input, draftText, online, me, opened)
        }.stateIn(scope, SharingStarted.Eagerly, emptyList())

    // --- lookups ---------------------------------------------------------------

    fun messageById(id: String): ConversationItem.Message? = messageIndex[id]

    fun threadFor(threadId: String): ThreadSummary? = threads.value.firstOrNull { it.id == threadId }

    fun itemsIn(threadId: String): List<ConversationItem> =
        _messagesByThread.value[threadId].orEmpty()

    fun userById(id: String): User? = _users.value[id]

    fun groupById(id: String): Group? = _groups.value[id]

    /** True when the thread exists and is a group rather than a DM. */
    fun isGroup(threadId: String): Boolean = _groups.value.containsKey(threadId)

    fun hasMoreHistory(threadId: String): Boolean = _threadHasMore.value[threadId] == true

    /**
     * Atomically claims an in-flight older-history load for [threadId].
     * Returns false if no more history exists or a page request is already running.
     */
    fun tryBeginLoadOlder(threadId: String): Boolean {
        if (_threadHasMore.value[threadId] != true) return false
        var claimed = false
        _threadLoadingOlder.update { current ->
            if (threadId in current) {
                claimed = false
                current
            } else {
                claimed = true
                current + threadId
            }
        }
        return claimed
    }

    fun cancelLoadOlder(threadId: String) {
        _threadLoadingOlder.update { it - threadId }
    }

    /** Returns the engine-provided cursor for the next older page in [threadId], or null if none. */
    fun nextHistoryCursor(threadId: String): HistoryCursor? =
        _threadNextCursor.value[threadId]?.takeIf { it.isSet }

    // --- bulk load -------------------------------------------------------------

    /** Full replace applied from the opening InitialState event on the stream. */
    fun applyInitialState(state: InitialState) {
        val myId = state.profile?.id.orEmpty()

        _settings.value = state.settings
        _securityStatus.value = state.securityStatus
        _networkOnline.value = state.networkOnline
        _networkHasBeenOnline.value = state.networkOnline
        _devices.value = state.syncDevices
        _users.value = buildMap {
            state.users.forEach { put(it.id, it) }
            state.profile?.let { put(it.id, it) }
        }
        _groups.value = state.groups.associateBy { it.id }
        _drafts.value = state.drafts.associate { it.thread to it.text }
        _lastOpened.value = buildMap {
            state.users.forEach { put(it.id, it.state.lastOpened) }
            state.groups.forEach { put(it.id, it.lastOpened) }
            state.profile?.let { put(it.id, it.state.lastOpened) }
        }
        _fileProgress.value = state.fileProgress.associate { it.id to it.progress }
        // Presence and typing are deliberately left alone: both are edge-triggered
        // by the engine and absent from the snapshot, so resetting them here would
        // mark every contact offline until their next transition.

        val hasMoreMap = HashMap<String, Boolean>(state.threadStates.size)
        val nextCursorMap = HashMap<String, HistoryCursor>(state.threadStates.size)
        for (ts in state.threadStates) {
            if (ts.hasMore && ts.nextCursor.isSet) {
                hasMoreMap[ts.thread] = true
                nextCursorMap[ts.thread] = ts.nextCursor
            }
        }
        _threadHasMore.value = hasMoreMap
        _threadNextCursor.value = nextCursorMap
        _threadLoadingOlder.value = emptySet()

        val items = conversationItemsFrom(state, myId, scopedThreadId = null, hasMoreByThread = hasMoreMap)
        val grouped = items.groupBy { it.threadId }
            .mapValues { (_, list) -> list.sortedWith(itemComparator) }
        _messagesByThread.value = grouped
        messageIndex.clear()
        for (item in items) {
            if (item is ConversationItem.Message) messageIndex[item.id] = item
        }

        val unloadedMap = HashMap<String, Int>()
        for (ts in state.threadStates) {
            val loadedUnread = unreadCount(grouped[ts.thread].orEmpty())
            val rem = ts.unreadCount - loadedUnread
            if (rem > 0) unloadedMap[ts.thread] = rem
        }
        _unloadedUnread.value = unloadedMap

        if (state.deviceRevoked) markDeviceRevoked()

        // Last, deliberately. BounceNavHost's startup gate watches both profile
        // and initialStateLoaded, and threadInputs stays empty until loaded is
        // true, so flipping these at the end ensures the inbox's first rendered
        // frame already has every message and final sort order installed.
        _profile.value = state.profile
        _initialStateLoaded.value = true
    }

    /**
     * Merges a scoped snapshot - delivered by the engine's `DMHistory` event -
     * into the existing item lists without touching users, groups or settings.
     */
    fun applyDMHistory(userId: String, state: InitialState) {
        if (state.fileProgress.isNotEmpty()) {
            _fileProgress.update { current ->
                current + state.fileProgress.associate { it.id to it.progress }
            }
        }
        val items = conversationItemsFrom(state, currentUserId, scopedThreadId = userId)
        val sorted = items.sortedWith(itemComparator)
        val prev = _messagesByThread.value[userId].orEmpty()
        prev.forEach { messageIndex.remove(it.id) }
        _messagesByThread.update { it + (userId to sorted) }
        for (item in sorted) {
            if (item is ConversationItem.Message) messageIndex[item.id] = item
        }
        _threadLoadingOlder.update { it - userId }
        val ts = state.threadStates.firstOrNull { it.thread == userId && !it.isGroup }
        if (ts != null) {
            val more = ts.hasMore && ts.nextCursor.isSet
            _threadHasMore.update { if (more) it + (userId to true) else it - userId }
            _threadNextCursor.update { if (more) it + (userId to ts.nextCursor) else it - userId }
            val rem = ts.unreadCount - unreadCount(sorted)
            _unloadedUnread.update { if (rem > 0) it + (userId to rem) else it - userId }
        } else {
            _threadHasMore.update { it - userId }
            _threadNextCursor.update { it - userId }
            _unloadedUnread.update { it - userId }
        }
    }

    /**
     * Merges an older page delivered by `LoadThreadHistory` into [threadId]
     * without affecting other threads.
     */
    fun applyThreadHistoryPage(
        threadId: String,
        isGroup: Boolean,
        hasMore: Boolean,
        nextCursor: HistoryCursor,
        state: InitialState,
    ) {
        if (state.fileProgress.isNotEmpty()) {
            _fileProgress.update { current ->
                current + state.fileProgress.associate { it.id to it.progress }
            }
        }
        val incoming = conversationItemsFrom(state, currentUserId, scopedThreadId = threadId)
        var newlyAddedUnread = 0
        if (incoming.isNotEmpty()) {
            val existingIds = _messagesByThread.value[threadId].orEmpty().mapTo(HashSet()) { it.id }
            for (item in incoming) {
                if (item is ConversationItem.Message && !item.seen && !item.outgoing && item.id !in existingIds) {
                    newlyAddedUnread++
                }
            }
            _messagesByThread.update { current ->
                val deduped = LinkedHashMap<String, ConversationItem>()
                current[threadId].orEmpty().forEach { deduped[it.id] = it }
                incoming.forEach { deduped[it.id] = it }
                current + (threadId to deduped.values.sortedWith(itemComparator))
            }
            for (item in incoming) {
                if (item is ConversationItem.Message) messageIndex[item.id] = item
            }
        }
        val more = hasMore && nextCursor.isSet
        _threadHasMore.update { if (more) it + (threadId to true) else it - threadId }
        _threadNextCursor.update { if (more) it + (threadId to nextCursor) else it - threadId }
        _unloadedUnread.update { current ->
            if (!more) {
                current - threadId
            } else if (newlyAddedUnread > 0) {
                val rem = (current[threadId] ?: 0) - newlyAddedUnread
                if (rem > 0) current + (threadId to rem) else current - threadId
            } else {
                current
            }
        }
        _threadLoadingOlder.update { it - threadId }
    }

    fun setSecurityStatus(status: SecurityStatus) {
        _securityStatus.value = status
    }

    /** Applies the aggregate the engine sends after replaying a catch-up. */
    fun applyBulkUpdate(update: BulkUpdate) {
        val myId = currentUserId
        val items = buildList {
            update.directMessages.values.forEach { msgs ->
                msgs?.forEach { add(it.toConversationItem(myId)) }
            }
            update.groupMessages.values.forEach { msgs ->
                msgs?.forEach { add(it.toConversationItem(myId)) }
            }
        }
        // Counts, because a batch that silently loses messages is invisible
        // otherwise: the engine only announces a message once per catch-up, and
        // anything dropped here never reappears until the next one.
        val before = _messagesByThread.value.values.sumOf { it.size }
        addItems(items)
        val after = _messagesByThread.value.values.sumOf { it.size }
        Log.i(
            TAG,
            "bulk update: ${update.directMessages.values.sumOf { it?.size ?: 0 }} dm + " +
                "${update.groupMessages.values.sumOf { it?.size ?: 0 }} gm -> ${items.size} items, " +
                "held ${before} -> ${after} (+${after - before} new, ${items.size - (after - before)} already present)",
        )

        // Receipts and seen-markers are applied in ONE pass, not one at a time.
        // Each individual mutateMessage copies the entire message index and
        // dirties _messagesByThread, which forces `threads` - eagerly started,
        // and rescanning every item of every thread - to recompute. A catch-up
        // carrying S markers therefore used to cost O(S x total messages),
        // which is why a device with a lot of history appeared to stall and
        // then complete all at once.
        val receiptsByTarget = update.readReceipts.values.filterNotNull().flatten().groupBy { it.target }
        val seen = update.seen.toHashSet()
        val touched = receiptsByTarget.keys + seen
        if (touched.isEmpty()) return

        editMessages(touched) { message ->
            var next = message
            receiptsByTarget[message.id]?.forEach { receipt ->
                if (next.readReceipts.none { it.id == receipt.id }) {
                    next = next.copy(readReceipts = next.readReceipts + receipt)
                }
            }
            if (message.id in seen && !next.seen) next = next.copy(seen = true)
            next
        }
    }

    /**
     * Applies one transform to many messages with a single state update.
     *
     * [mutateMessage] is the right shape for a single event but the wrong shape
     * for a batch: its per-call cost is proportional to the total number of
     * messages held, so calling it in a loop is quadratic.
     */
    private fun editMessages(
        messageIds: Set<String>,
        transform: (ConversationItem.Message) -> ConversationItem.Message,
    ) {
        val threadIds = messageIds.mapNotNullTo(HashSet()) { messageIndex[it]?.threadId }
        if (threadIds.isEmpty()) return

        val edited = HashMap<String, ConversationItem.Message>()
        _messagesByThread.update { current ->
            edited.clear()
            var next: MutableMap<String, List<ConversationItem>>? = null
            for (threadId in threadIds) {
                val list = current[threadId] ?: continue
                var changed = false
                val replacement = list.map { item ->
                    if (item is ConversationItem.Message && item.id in messageIds) {
                        val updated = transform(item)
                        if (updated != item) {
                            changed = true
                            edited[updated.id] = updated
                        }
                        updated
                    } else {
                        item
                    }
                }
                if (changed) {
                    if (next == null) next = current.toMutableMap()
                    next[threadId] = replacement
                }
            }
            next ?: current
        }
        edited.forEach { (id, message) -> messageIndex[id] = message }
    }

    /** Drops everything. Call when the engine stops so a restart cannot show stale state. */
    fun clear() {
        _initialStateLoaded.value = false
        _profile.value = null
        _settings.value = Settings()
        _securityStatus.value = null
        _users.value = emptyMap()
        _groups.value = emptyMap()
        _unmanageableDevices.value = emptySet()
        _devices.value = emptyList()
        _messagesByThread.value = emptyMap()
        _threadHasMore.value = emptyMap()
        _threadNextCursor.value = emptyMap()
        _threadLoadingOlder.value = emptySet()
        _unloadedUnread.value = emptyMap()
        messageIndex.clear()
        _drafts.value = emptyMap()
        _lastOpened.value = emptyMap()
        _typing.value = emptyMap()
        _onlineUsers.value = emptySet()
        _networkOnline.value = false
        _networkHasBeenOnline.value = false
        _anotherDeviceActive.value = false
        _scrollThreadListToTop.value = null
        _initialSync.value = InitialSyncState.Idle
        pendingLinkDeviceName.set(null)
        _fileProgress.value = emptyMap()
    }

    // --- effects ---------------------------------------------------------------

    /** Non-suspending so the pump and JNI-adjacent code can never be blocked by it. */
    fun emit(effect: RepositoryEffect) {
        _effects.tryEmit(effect)
    }

    // --- profile, settings, users, groups, devices -----------------------------

    fun setProfile(user: User) {
        _profile.value = user
        upsertUser(user)
    }

    fun setSettings(settings: Settings) {
        _settings.value = settings
    }

    fun upsertUser(user: User) {
        _users.update { it + (user.id to user) }
        if (user.id == _profile.value?.id) _profile.value = user
    }

    /**
     * Records a user learned in passing - a group invitee we have no DM with -
     * without clobbering the richer record of an existing contact.
     */
    fun addUserIfAbsent(user: User) {
        if (user.id.isEmpty()) return
        _users.update { if (it.containsKey(user.id)) it else it + (user.id to user) }
    }

    fun setDMState(userId: String, state: DMState) {
        _users.update { current ->
            val existing = current[userId] ?: return@update current
            current + (userId to existing.copy(state = state))
        }
        _profile.update { current ->
            if (current != null && current.id == userId) current.copy(state = state) else current
        }
    }

    fun upsertGroup(group: Group) {
        _groups.update { it + (group.id to group) }
        // A group snapshot is the only place some members' names ever arrive.
        group.users.forEach(::addUserIfAbsent)
        group.invites.forEach(::addUserIfAbsent)
    }

    fun removeGroup(groupId: String) {
        _groups.update { it - groupId }
        _drafts.update { it - groupId }
        _typing.update { it - groupId }
        val removed = _messagesByThread.value[groupId].orEmpty()
        _messagesByThread.update { it - groupId }
        _threadHasMore.update { it - groupId }
        _threadNextCursor.update { it - groupId }
        _threadLoadingOlder.update { it - groupId }
        _unloadedUnread.update { it - groupId }
        if (removed.isNotEmpty()) {
            removed.forEach { messageIndex.remove(it.id) }
        }
    }

    fun upsertDevice(device: Device) {
        _devices.update { current ->
            val index = current.indexOfFirst { it.id == device.id }
            if (index < 0) current + device else current.toMutableList().also { it[index] = device }
        }
    }

    fun removeDevice(deviceId: String) {
        _devices.update { current -> current.filterNot { it.id == deviceId } }
        _unmanageableDevices.update { it - deviceId }
    }

    fun renameDevice(deviceId: String, name: String) {
        updateDevice(deviceId) { it.copy(name = name) }
    }

    fun setDeviceLastSeen(deviceId: String, lastSeen: Long) {
        updateDevice(deviceId) { it.copy(lastSeen = lastSeen) }
    }

    fun setDeviceOnline(deviceId: String, online: Boolean) {
        updateDevice(deviceId) { it.copy(online = online) }
    }

    fun addDeviceListener(deviceId: String, listener: Listener) {
        updateDevice(deviceId) { dev ->
            if (dev.listeners.any { it.network == listener.network }) dev
            else dev.copy(listeners = dev.listeners + listener)
        }
    }

    private fun updateDevice(deviceId: String, transform: (Device) -> Device) {
        _devices.update { current ->
            val index = current.indexOfFirst { it.id == deviceId }
            if (index < 0) current
            else current.toMutableList().also { it[index] = transform(it[index]) }
        }
    }

    fun setUserOnline(userId: String, online: Boolean) {
        _onlineUsers.update { if (online) it + userId else it - userId }
    }

    /**
     * Records the revocation and forces the network flag down with it.
     *
     * The engine has already torn Tor down by the time this is called, but it
     * reports that by simply never emitting NetworkOnline again rather than by
     * emitting an offline event, so without this the last value observed would
     * stay true and the banner would never appear.
     */
    fun markDeviceRevoked() {
        _deviceRevoked.value = true
        _networkOnline.value = false
        emit(RepositoryEffect.ThisDeviceRevoked)
    }

    fun setNetworkOnline(online: Boolean) {
        // A revoked device is never coming back online; ignoring a late event
        // keeps a race between the revocation and an in-flight status update
        // from clearing the banner.
        if (_deviceRevoked.value) return
        _networkOnline.value = online
        if (online) _networkHasBeenOnline.value = true
    }

    /**
     * Resets ephemeral live-connection state when the engine stops cleanly
     * (for example after a background poll or idle shutdown in polling mode),
     * while keeping persisted threads/messages intact so reopening the app does
     * not flash blank. Without this, peers, typing indicators and linked devices
     * that were connected in the previous engine session would appear stale
     * ("Connected") on the next open before Tor reconnects.
     */
    fun resetLiveSessionState() {
        _networkOnline.value = false
        _networkHasBeenOnline.value = false
        _onlineUsers.value = emptySet()
        _typing.value = emptyMap()
        _anotherDeviceActive.value = false
        _devices.update { list -> list.map { if (it.online) it.copy(online = false) else it } }
    }

    fun setAnotherDeviceActive(active: Boolean) {
        _anotherDeviceActive.value = active
    }

    fun setInitialSync(state: InitialSyncState) {
        _initialSync.value = state
    }

    // --- drafts, typing, files -------------------------------------------------

    fun setDraft(threadId: String, text: String) {
        _drafts.update { if (text.isEmpty()) it - threadId else it + (threadId to text) }
    }

    fun setTyping(userId: String, threadId: String, typing: Boolean) {
        _typing.update { current ->
            val existing = current[threadId].orEmpty()
            val next = if (typing) existing + userId else existing - userId
            when {
                next == existing -> current
                next.isEmpty() -> current - threadId
                else -> current + (threadId to next)
            }
        }
    }

    /**
     * How much of a large download has arrived. Never the whole of it: only
     * [fileCompleted] says that.
     *
     * The engine reports the arrival of the last chunk before it has checked
     * the finished file and recorded it as downloaded, and a bubble asks the
     * engine whether its file is here each time this value changes. Were that
     * report allowed to say 1.0, the bubble would ask too early and be told no,
     * and [fileCompleted] setting 1.0 a moment later would change nothing, so
     * it would never ask again: a finished download would sit there offering to
     * be downloaded.
     */
    fun setFileProgress(fileId: String, fraction: Double) {
        _fileProgress.update { it + (fileId to fraction.coerceAtMost(LAST_CHUNK_ARRIVED)) }
    }

    /**
     * A download was cancelled, so it is no longer under way. The engine sends
     * no event for this, which is why the caller says so.
     */
    fun clearFileProgress(fileId: String) {
        _fileProgress.update { it - fileId }
    }

    /**
     * The file is now complete on disk. Nothing is evicted from [ImageCache]:
     * it only ever caches successful decodes, so a file that was missing was
     * never cached in the first place.
     */
    fun fileCompleted(fileId: String) {
        _fileProgress.update { it + (fileId to 1.0) }
    }

    // --- conversation items ----------------------------------------------------

    fun addItem(item: ConversationItem) {
        _messagesByThread.update { current ->
            current + (item.threadId to insertSorted(current[item.threadId].orEmpty(), item))
        }
        if (item is ConversationItem.Message) {
            messageIndex[item.id] = item
        }
    }

    /**
     * Bulk insert. Rebuilds each affected thread once instead of per item, which
     * matters on a first sync where this arrives with the whole account history.
     */
    fun addItems(items: Collection<ConversationItem>) {
        if (items.isEmpty()) return
        val byThread = items.groupBy { it.threadId }
        _messagesByThread.update { current ->
            val merged = current.toMutableMap()
            for ((threadId, incoming) in byThread) {
                val deduped = LinkedHashMap<String, ConversationItem>()
                merged[threadId].orEmpty().forEach { deduped[it.id] = it }
                incoming.forEach { deduped[it.id] = it }
                merged[threadId] = deduped.values.sortedWith(itemComparator)
            }
            merged
        }
        for (item in items) {
            if (item is ConversationItem.Message) messageIndex[item.id] = item
        }
    }

    /** Registers a send; [item] carries the composer's data under a local handle id. */
    fun beginPendingSend(item: ConversationItem.Message) {
        synchronized(pendingSends) {
            pendingSends.getOrPut(item.threadId) { ArrayDeque() }.addLast(PendingSend(item))
        }
    }

    /** Draws the pending message, if the engine has not reported it back yet. */
    fun showPendingSend(threadId: String, handle: String) {
        val toShow = synchronized(pendingSends) {
            val ps = pendingSends[threadId]?.firstOrNull { it.item.id == handle } ?: return
            ps.shown = true
            ps.item.copy(pending = true)
        }
        addItem(toShow)
    }

    /**
     * The engine reported a message this device sent, echoing the handle the send was given as [actionId]: it
     * replaces that pending send. Sends on one thread finish in any order, so the oldest is not necessarily it. A
     * report that references no pending send - one sent from another of this user's devices - is just added.
     */
    fun completePendingSend(real: ConversationItem.Message, actionId: String) {
        val finished = synchronized(pendingSends) {
            val queue = pendingSends[real.threadId]
            val ps = queue?.firstOrNull { it.item.id == actionId }
            if (ps != null) queue.remove(ps)
            ps
        }
        if (finished != null && finished.shown) deleteItem(finished.item.id)
        addItem(real)
    }

    /** The engine refused the send; whatever was drawn for it goes away. */
    fun failPendingSend(threadId: String, handle: String) {
        val failed = synchronized(pendingSends) {
            val queue = pendingSends[threadId] ?: return
            val ps = queue.firstOrNull { it.item.id == handle } ?: return
            queue.remove(ps)
            ps
        }
        if (failed.shown) deleteItem(handle)
    }

    /** Removes an item from whichever thread holds it. IDs are globally unique. */
    fun deleteItem(itemId: String) {
        val knownThreadId = messageIndex.remove(itemId)?.threadId
        _messagesByThread.update { current ->
            if (knownThreadId != null) {
                val list = current[knownThreadId] ?: return@update current
                val filtered = list.filterNot { it.id == itemId }
                if (filtered.size == list.size) return@update current
                return@update current + (knownThreadId to filtered)
            }
            var changed = false
            val next = current.mapValues { (_, list) ->
                val filtered = list.filterNot { it.id == itemId }
                if (filtered.size != list.size) changed = true
                filtered
            }
            if (changed) next else current
        }
    }

    /**
     * Drops everything a clear-history frame covers. The frame carries the cut-off
     * rather than a list of IDs, and the per-item DeleteItem callbacks that
     * accompany it are not guaranteed for every thread type.
     */
    fun clearThreadBefore(threadId: String, clearTime: Long) {
        val currentList = _messagesByThread.value[threadId].orEmpty()
        if (currentList.isEmpty() || clearTime >= currentList.first().timestamp) {
            _unloadedUnread.update { it - threadId }
        }
        val removed = currentList.filter { it.timestamp <= clearTime }
        if (removed.isEmpty()) return
        _messagesByThread.update { current ->
            val list = current[threadId] ?: return@update current
            current + (threadId to list.filter { it.timestamp > clearTime })
        }
        removed.forEach { messageIndex.remove(it.id) }
    }

    fun markSeen(messageId: String) {
        mutateMessage(messageId) { if (it.seen) it else it.copy(seen = true) }
    }

    fun markUndeliverable(messageId: String) {
        mutateMessage(messageId) { it.copy(undeliverable = true) }
    }

    fun markDelivered(messageId: String, userId: String) {
        mutateMessage(messageId) {
            if (userId in it.deliveredTo) it else it.copy(deliveredTo = it.deliveredTo + userId)
        }
    }

    /**
     * Applies a burst of MessageDelivered events in a single pass. An outgoing
     * initial sync emits one event per ACKed message, so applying them one at a
     * time would rebuild affected threads and [threads] thousands of times.
     */
    fun markDeliveredBatch(deliveries: List<Pair<String, String>>) {
        if (deliveries.isEmpty()) return
        val addedByMessage = HashMap<String, MutableSet<String>>()
        for ((messageId, userId) in deliveries) {
            val existing = messageIndex[messageId] ?: continue
            if (userId in existing.deliveredTo) continue
            addedByMessage.getOrPut(messageId) { HashSet() }.add(userId)
        }
        if (addedByMessage.isEmpty()) return
        editMessages(addedByMessage.keys) { message ->
            val extra = addedByMessage[message.id] ?: return@editMessages message
            var delivered = message.deliveredTo
            var changed = false
            for (u in extra) {
                if (u !in delivered) {
                    delivered = delivered + u
                    changed = true
                }
            }
            if (changed) message.copy(deliveredTo = delivered) else message
        }
    }

    fun addReadReceipt(receipt: ReadReceipt) {
        mutateMessage(receipt.target) { message ->
            if (message.readReceipts.any { it.id == receipt.id }) message
            else message.copy(readReceipts = message.readReceipts + receipt)
        }
    }

    /** Local-only: the engine is told separately via markAllDirectMessagesAsRead. */
    fun markThreadRead(threadId: String) {
        _unloadedUnread.update { it - threadId }
        val unread = _messagesByThread.value[threadId].orEmpty()
            .filterIsInstance<ConversationItem.Message>()
            .filter { !it.seen && !it.outgoing }
        if (unread.isEmpty()) return
        val unreadIds = unread.mapTo(HashSet()) { it.id }
        _messagesByThread.update { current ->
            val list = current[threadId] ?: return@update current
            current + (threadId to list.map {
                if (it is ConversationItem.Message && it.id in unreadIds) it.copy(seen = true) else it
            })
        }
        unread.forEach { messageIndex[it.id] = it.copy(seen = true) }
    }

    private fun mutateMessage(
        messageId: String,
        transform: (ConversationItem.Message) -> ConversationItem.Message,
    ) {
        val existing = messageIndex[messageId] ?: return
        if (transform(existing) == existing) return
        val threadId = existing.threadId
        var updated: ConversationItem.Message? = null
        _messagesByThread.update { current ->
            updated = null
            val list = current[threadId] ?: return@update current
            val index = list.indexOfFirst { it is ConversationItem.Message && it.id == messageId }
            if (index < 0) return@update current
            val prev = list[index] as ConversationItem.Message
            val next = transform(prev)
            if (next == prev) return@update current
            updated = next
            current + (threadId to list.toMutableList().also { it[index] = next })
        }
        updated?.let { message -> messageIndex[messageId] = message }
    }

    /**
     * Items are held oldest-first. New arrivals are almost always the newest, so
     * the common case is an append; the scan only runs for out-of-order catch-up
     * frames.
     */
    private fun insertSorted(
        list: List<ConversationItem>,
        item: ConversationItem,
    ): List<ConversationItem> {
        val existing = list.indexOfFirst { it.id == item.id }
        if (existing >= 0) {
            // An item's timestamp is immutable, so replacing in place keeps the order.
            return list.toMutableList().also { it[existing] = item }
        }
        if (list.isEmpty() || itemComparator.compare(list.last(), item) <= 0) return list + item
        val insertAt = list.indexOfFirst { itemComparator.compare(it, item) > 0 }
        return list.toMutableList().also { it.add(if (insertAt < 0) list.size else insertAt, item) }
    }

    // --- derivation ------------------------------------------------------------

    private fun buildThreads(
        input: ThreadInputs,
        draftText: Map<String, String>,
        online: Set<String>,
        me: User?,
        opened: Map<String, Long>,
    ): List<ThreadSummary> {
        if (!input.loaded) return emptyList()
        val myId = me?.id.orEmpty()
        // The row's timestamp is the newest thing that actually happened in the
        // conversation. When a thread has no items yet, prefer the deterministic
        // introduction/creation timestamp (identical across synced devices) over
        // LastActivity, which is a local peering heuristic stamped at row creation.
        val out = ArrayList<ThreadSummary>(input.groups.size + input.users.size)

        for (group in input.groups.values) {
            val items = input.items[group.id].orEmpty()
            val groupFallback = maxOf(group.acceptedAt, group.invitedAt, group.createdAt)
                .takeIf { it > 0L } ?: group.lastActivity
            out += ThreadSummary(
                id = group.id,
                name = group.name,
                isGroup = true,
                avatarFileId = group.images.lastOrNull(),
                lastActivity = items.lastOrNull()?.timestamp ?: groupFallback,
                lastMessagePreview = previewOf(items),
                lastSystemEvent = lastSystemEventOf(items),
                unreadCount = unreadCount(items) + (input.unloadedUnread[group.id] ?: 0),
                outgoingStatus = outgoingStatusOf(items, myId),
                mutedUntil = group.mutedUntil,
                isPendingInvite = group.isPendingInvite,
                hasDraft = draftText[group.id]?.isNotBlank() == true,
                lastOpened = opened[group.id] ?: 0L,
                online = group.users.any { it.id != myId && it.id in online },
            )
        }

        for (user in input.users.values) {
            // You can be in the users map even though InitialState.Users excludes
            // the profile: Group.Users contains every member including yourself,
            // and applying a group adds them all. The note-to-self thread is
            // built from the profile below, so without this the same thread id is
            // emitted twice - and a duplicate key is a hard crash in LazyColumn,
            // not a rendering glitch.
            if (user.id == myId) continue

            // Respect the engine's OpenDM flag: hiding a chat sets open = false
            // while keeping its history, so a hidden DM must leave the inbox
            // even when messages are still loaded in memory.
            if (!user.state.open) continue
            val items = input.items[user.id].orEmpty()
            val dmFallback = user.introductionTime.takeIf { it > 0L } ?: user.state.lastActivity
            out += ThreadSummary(
                id = user.id,
                name = user.displayName,
                isGroup = false,
                avatarFileId = user.images.lastOrNull(),
                lastActivity = items.lastOrNull()?.timestamp ?: dmFallback,
                lastMessagePreview = previewOf(items),
                lastSystemEvent = lastSystemEventOf(items),
                unreadCount = unreadCount(items) + (input.unloadedUnread[user.id] ?: 0),
                outgoingStatus = outgoingStatusOf(items, myId),
                mutedUntil = user.state.mutedUntil,
                isPendingInvite = false,
                hasDraft = draftText[user.id]?.isNotBlank() == true,
                lastOpened = opened[user.id] ?: 0L,
                online = user.id in online,
            )
        }

        // A DM to yourself is an ordinary thread to the engine - chat/direct_message.go
        // scopes it to sync devices and getDestination() resolves xor(Nil, myID)
        // back to your own user id - but it is the one thread that cannot be
        // built from the users map, because InitialState.Users is queried with
        // `profile = false` and so never contains you. Without this the messages
        // exist in the repository with nowhere to appear.
        if (me != null && me.state.open) {
            val items = input.items[me.id].orEmpty()
            val selfFallback = me.introductionTime.takeIf { it > 0L } ?: me.state.lastActivity
            out += ThreadSummary(
                id = me.id,
                name = me.displayName,
                isGroup = false,
                avatarFileId = me.images.lastOrNull(),
                lastActivity = items.lastOrNull()?.timestamp ?: selfFallback,
                lastMessagePreview = previewOf(items),
                lastSystemEvent = lastSystemEventOf(items),
                // Always zero: every message here is your own, and
                // unreadCount only counts incoming ones. Called anyway so
                // the definition of unread stays in one place.
                unreadCount = unreadCount(items),
                // Every message here is ours, so this tops out at
                // SyncedToMyDevices - which is exactly the useful signal for
                // a note to self: whether the other devices have it yet.
                outgoingStatus = outgoingStatusOf(items, myId),
                mutedUntil = me.state.mutedUntil,
                isPendingInvite = false,
                hasDraft = draftText[me.id]?.isNotBlank() == true,
                lastOpened = opened[me.id] ?: 0L,
                // Presence is meaningless for yourself; the row shows a
                // note-to-self badge instead of an online dot.
                online = false,
                isSelf = true,
            )
        }

        out.sortByDescending { it.sortKey }

        // Thread ids arrive from three independent sources - groups, contacts,
        // and the profile - so a collision is possible in a way a single source
        // would not be. LazyColumn treats a repeated key as fatal, which turns a
        // data bug into a process kill, so drop duplicates rather than crash.
        // Loudly: this is a bug wherever it fires, not something to absorb
        // quietly.
        val deduped = out.distinctBy { it.id }
        if (deduped.size != out.size) {
            val repeated = out.groupingBy { it.id }.eachCount().filterValues { it > 1 }.keys
            Log.w(TAG, "dropped duplicate thread rows for $repeated")
        }
        return deduped
    }

    /**
     * Delivery state of the newest message when it is ours, else null.
     *
     * Picks the same message [previewOf] does - newest Message, skipping system
     * events - so the row's glyph and its preview text always describe one and
     * the same message.
     */
    private fun outgoingStatusOf(items: List<ConversationItem>, myId: String): DeliveryState? {
        val message = items.lastOrNull() as? ConversationItem.Message ?: return null
        if (!message.outgoing) return null
        return deliveryStateOf(message, myId)
    }

    /**
     * The newest item, when it is a system event rather than a message.
     *
     * The row cannot build this sentence itself - it needs the user directory and
     * localized strings - so the event is handed over whole and turned into text
     * by the same code the conversation history uses.
     */
    private fun lastSystemEventOf(items: List<ConversationItem>): ConversationItem.SystemEvent? =
        items.lastOrNull() as? ConversationItem.SystemEvent

    /**
     * Preview text for the newest item, empty when that item is a system event.
     *
     * Keyed off the last *item* rather than the last message on purpose: a group
     * whose newest event is "Ada was invited" should say so, not quote a message
     * from before it. That matches the desktop client, where thread_item.go calls
     * setLastAction for a status change and it replaces the row's message line.
     */
    private fun previewOf(items: List<ConversationItem>): String {
        val message = items.lastOrNull() as? ConversationItem.Message ?: return ""
        if (message.text.isNotBlank()) return message.text
        return message.imageAttachments.firstOrNull()?.name
            ?: message.fileAttachments.firstOrNull()?.name
            ?: ""
    }

    /** System events never count, matching the desktop client's countsAsUnread. */
    private fun unreadCount(items: List<ConversationItem>): Int =
        items.count { it is ConversationItem.Message && !it.seen && !it.outgoing }

    // --- InitialState to items -------------------------------------------------

    private fun conversationItemsFrom(
        state: InitialState,
        myId: String,
        scopedThreadId: String? = null,
        hasMoreByThread: Map<String, Boolean> = emptyMap(),
    ): List<ConversationItem> {
        val items = ArrayList<ConversationItem>()

        state.directMessages.mapTo(items) { it.toConversationItem(myId) }
        state.groupMessages.mapTo(items) { it.toConversationItem(myId) }

        state.updateDMRetentions.mapTo(items) {
            ConversationItem.SystemEvent(
                id = it.id,
                threadId = it.thread,
                timestamp = it.timestamp,
                kind = SystemEventKind.RETENTION_CHANGED,
                actorId = it.actor,
                retention = it.retention,
                seen = it.seen,
            )
        }
        state.updateGroupRetentions.mapTo(items) {
            ConversationItem.SystemEvent(
                id = it.id,
                threadId = it.thread,
                timestamp = it.timestamp,
                kind = SystemEventKind.RETENTION_CHANGED,
                actorId = it.actor,
                retention = it.retention,
                seen = it.seen,
            )
        }
        // The engine timestamps a clear-history frame with when it was *sent*, but
        // the row belongs where the deletion cut, so ClearTime is the sort key.
        state.updateDMClearHistories.mapTo(items) {
            ConversationItem.SystemEvent(
                id = it.id,
                threadId = it.thread,
                timestamp = it.clearTime,
                kind = SystemEventKind.HISTORY_CLEARED,
                actorId = it.actor,
                seen = it.seen,
            )
        }
        state.updateGroupClearHistories.mapTo(items) {
            ConversationItem.SystemEvent(
                id = it.id,
                threadId = it.thread,
                timestamp = it.clearTime,
                kind = SystemEventKind.HISTORY_CLEARED,
                actorId = it.actor,
                seen = it.seen,
            )
        }
        state.updateGroupNames.mapTo(items) {
            ConversationItem.SystemEvent(
                id = it.id,
                threadId = it.thread,
                timestamp = it.timestamp,
                kind = SystemEventKind.GROUP_RENAMED,
                actorId = it.actor,
                name = it.name,
                seen = it.seen,
            )
        }
        state.updateGroupInvitedUsers.mapTo(items) {
            ConversationItem.SystemEvent(
                id = it.id,
                threadId = it.thread,
                timestamp = it.timestamp,
                kind = SystemEventKind.USER_INVITED,
                actorId = it.actor,
                targetUserId = it.user.id,
                name = it.user.displayName,
                seen = it.seen,
            )
        }
        state.updateGroupRemoveUsers.mapTo(items) {
            ConversationItem.SystemEvent(
                id = it.id,
                threadId = it.thread,
                timestamp = it.timestamp,
                kind = SystemEventKind.USER_REMOVED,
                actorId = it.actor,
                targetUserId = it.user,
                seen = it.seen,
            )
        }

        state.updateGroupAdminPromotions.mapTo(items) {
            it.toSystemEvent(SystemEventKind.ADMIN_PROMOTED)
        }
        state.updateGroupAdminDemotions.mapTo(items) {
            it.toSystemEvent(SystemEventKind.ADMIN_DEMOTED)
        }
        state.userManagementRestricted.mapTo(items) {
            it.toSystemEvent(SystemEventKind.USER_MANAGEMENT_RESTRICTED)
        }
        state.userManagementUnrestricted.mapTo(items) {
            it.toSystemEvent(SystemEventKind.USER_MANAGEMENT_UNRESTRICTED)
        }
        state.groupEditsRestricted.mapTo(items) {
            it.toSystemEvent(SystemEventKind.GROUP_EDITS_RESTRICTED)
        }
        state.groupEditsUnrestricted.mapTo(items) {
            it.toSystemEvent(SystemEventKind.GROUP_EDITS_UNRESTRICTED)
        }
        state.postingRestricted.mapTo(items) {
            it.toSystemEvent(SystemEventKind.POSTING_RESTRICTED)
        }
        state.postingUnrestricted.mapTo(items) {
            it.toSystemEvent(SystemEventKind.POSTING_UNRESTRICTED)
        }
        state.userBlockedGroups.mapTo(items) {
            it.toSystemEvent(SystemEventKind.USER_BLOCKED_GROUP)
        }
        state.userChangedGroupImages.mapTo(items) {
            it.toSystemEvent(SystemEventKind.GROUP_IMAGE_CHANGED)
        }
        state.revokedInvites.mapTo(items) {
            it.toSystemEvent(SystemEventKind.INVITE_REVOKED)
        }
        state.acceptedInvites.mapTo(items) {
            it.toSystemEvent(SystemEventKind.INVITE_ACCEPTED)
        }
        state.rejectedInvites.mapTo(items) {
            it.toSystemEvent(SystemEventKind.INVITE_REJECTED)
        }

        // Profile changes are not scoped to a thread on the wire; they belong in
        // every conversation the user appears in, which is how the desktop client
        // fans them out too. For scoped loads (DMHistory / ThreadHistoryPage),
        // place them only in the requested thread; for windowed InitialState,
        // skip updates older than a thread's loaded floor until that page loads.
        if (scopedThreadId != null) {
            state.updateUserNames.mapTo(items) { update ->
                ConversationItem.SystemEvent(
                    id = update.id,
                    threadId = scopedThreadId,
                    timestamp = update.timestamp,
                    kind = SystemEventKind.USER_RENAMED,
                    actorId = update.user,
                    targetUserId = update.user,
                    name = update.name,
                    previousName = update.oldName,
                )
            }
            state.updateUserImages.mapTo(items) { update ->
                ConversationItem.SystemEvent(
                    id = update.id,
                    threadId = scopedThreadId,
                    timestamp = update.timestamp,
                    kind = SystemEventKind.USER_IMAGE_CHANGED,
                    actorId = update.user,
                    targetUserId = update.user,
                )
            }
            return items
        }

        val minLoadedTS = HashMap<String, Long>()
        for (item in items) {
            val prev = minLoadedTS[item.threadId]
            if (prev == null || item.timestamp < prev) {
                minLoadedTS[item.threadId] = item.timestamp
            }
        }
        fun keepInWindow(threadId: String, ts: Long): Boolean {
            if (hasMoreByThread[threadId] != true) return true
            val floor = minLoadedTS[threadId] ?: return true
            return ts >= floor
        }

        val threadScope = ThreadScope(
            openDmThreadIds = state.users.filter { it.state.open }.mapTo(HashSet()) { it.id },
            groups = state.groups,
            myId = myId,
        )
        state.updateUserNames.forEach { update ->
            threadScope.threadsFor(update.user)
                .filter { keepInWindow(it, update.timestamp) }
                .mapTo(items) { threadId ->
                    ConversationItem.SystemEvent(
                        id = update.id,
                        threadId = threadId,
                        timestamp = update.timestamp,
                        kind = SystemEventKind.USER_RENAMED,
                        actorId = update.user,
                        targetUserId = update.user,
                        name = update.name,
                        previousName = update.oldName,
                    )
                }
        }
        state.updateUserImages.forEach { update ->
            threadScope.threadsFor(update.user)
                .filter { keepInWindow(it, update.timestamp) }
                .mapTo(items) { threadId ->
                    ConversationItem.SystemEvent(
                        id = update.id,
                        threadId = threadId,
                        timestamp = update.timestamp,
                        kind = SystemEventKind.USER_IMAGE_CHANGED,
                        actorId = update.user,
                        targetUserId = update.user,
                    )
                }
        }

        return items
    }

    /**
     * Which threads a profile-level change about [userId] should appear in.
     *
     * Split out because live UserNameUpdated / UserImageUpdated
     * events need exactly the same fan-out as the initial load.
     */
    fun threadsForUserUpdate(userId: String): List<String> = ThreadScope(
        openDmThreadIds = _users.value.values.filter { it.state.open }.mapTo(HashSet()) { it.id },
        groups = _groups.value.values.toList(),
        myId = currentUserId,
    ).threadsFor(userId)

    private class ThreadScope(
        private val openDmThreadIds: Set<String>,
        private val groups: List<Group>,
        private val myId: String,
    ) {
        fun threadsFor(userId: String): List<String> {
            // Our own name and avatar are visible everywhere, so the row goes
            // everywhere. Someone else's only shows where we can see them.
            if (userId == myId) return openDmThreadIds.toList() + groups.map { it.id }
            return buildList {
                if (userId in openDmThreadIds) add(userId)
                groups.forEach { group ->
                    if (group.users.any { it.id == userId }) add(group.id)
                }
            }
        }
    }
}

/**
 * Thirteen of the group updates - admin promote/demote, the six
 * restrict/unrestrict variants, block, image change and the three invite
 * outcomes - are the same struct on the wire and differ only by which callback
 * delivered them.
 */
private fun GroupActorUpdate.toSystemEvent(kind: SystemEventKind): ConversationItem.SystemEvent =
    ConversationItem.SystemEvent(
        id = id,
        threadId = thread,
        timestamp = timestamp,
        kind = kind,
        actorId = actor,
        targetUserId = userId.ifEmpty { null },
        seen = seen,
    )

private const val TAG = "BounceRepository"

/** The most a download's progress can say before the engine reports the file complete. */
private const val LAST_CHUNK_ARRIVED = 0.999
