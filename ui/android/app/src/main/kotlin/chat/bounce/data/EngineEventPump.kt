package chat.bounce.data

import android.util.Base64
import android.util.Log
import kotlinx.serialization.SerialName
import kotlinx.serialization.json.booleanOrNull
import kotlinx.serialization.json.decodeFromJsonElement
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import kotlinx.serialization.json.JsonElement
import chat.bounce.engine.ActionResultPayload
import chat.bounce.engine.BulkUpdate
import chat.bounce.engine.DMState
import chat.bounce.engine.Device
import chat.bounce.engine.DirectMessage
import chat.bounce.engine.Draft
import chat.bounce.engine.EngineBridge
import chat.bounce.engine.EngineClient
import chat.bounce.engine.EngineSignal
import chat.bounce.engine.Group
import chat.bounce.engine.GroupActorUpdate
import chat.bounce.engine.GroupMessage
import chat.bounce.engine.HistoryCursor
import chat.bounce.engine.InitialState
import chat.bounce.engine.Listener
import chat.bounce.engine.ReadReceipt
import chat.bounce.engine.SecurityStatus
import chat.bounce.engine.Settings
import chat.bounce.engine.UpdateDMClearHistory
import chat.bounce.engine.UpdateDMRetention
import chat.bounce.engine.UpdateGroupClearHistory
import chat.bounce.engine.UpdateGroupInviteUser
import chat.bounce.engine.UpdateGroupName
import chat.bounce.engine.UpdateGroupRemoveUser
import chat.bounce.engine.UpdateGroupRetention
import chat.bounce.engine.UpdateUserUpdateImage
import chat.bounce.engine.UpdateUserUpdateName
import chat.bounce.engine.User
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.launch
import kotlinx.serialization.Serializable
import kotlinx.serialization.decodeFromString
import kotlinx.serialization.json.Json

/**
 * The one and only consumer of [EngineBridge.signals].
 *
 * There must never be a second collector. The channel is a channel, not a
 * broadcast: a second consumer would steal half the events at random. More
 * importantly the ordering guarantee that makes notifications work - the engine
 * emits DisplayDirectMessage before it asks for the matching notification -
 * only holds if one loop applies both in sequence, which is exactly what this
 * class does.
 *
 * Runs on Dispatchers.Default: the work is JSON parsing and immutable-collection
 * rebuilding, both CPU-bound, and none of it may run on the main thread.
 *
 * The engine guarantees InitialState is always the first event on the stream,
 * so the repository is populated before any live event arrives.
 */
class EngineEventPump(
    private val client: EngineClient,
    private val bridge: EngineBridge,
    private val repo: ChatRepository,
    private val notifier: MessageNotifier,
) {
    private val initialStateApplied = CompletableDeferred<Unit>()
    private var pumpScope: CoroutineScope? = null

    /** Suspends until the opening InitialState event has been applied to [repo]. */
    suspend fun awaitInitialState() = initialStateApplied.await()

    fun start(scope: CoroutineScope): Job {
        pumpScope = scope
        return scope.launch(Dispatchers.Default) {
            try {
                var pendingSignal: EngineSignal? = null
                val deliveredBatch = ArrayList<Pair<String, String>>()
                while (true) {
                    val signal = pendingSignal ?: bridge.signals.receiveCatching().getOrNull() ?: break
                    pendingSignal = null
                    if (signal.eventType == "MessageDelivered") {
                        deliveredBatch.clear()
                        try {
                            val decoded = decode<MessageDeliveredPayload>(signal.payload)
                            deliveredBatch.add(decoded.messageId to decoded.userId)
                        } catch (cancellation: CancellationException) {
                            throw cancellation
                        } catch (t: Throwable) {
                            Log.e(TAG, "failed to apply engine signal ${describe(signal)}", t)
                        }
                        // Coalesce consecutive queued MessageDelivered signals into one batch
                        // while preserving exact FIFO order relative to all other event types.
                        while (deliveredBatch.size < MAX_DELIVERED_BATCH) {
                            val next = bridge.signals.tryReceive().getOrNull() ?: break
                            if (next.eventType != "MessageDelivered") {
                                pendingSignal = next
                                break
                            }
                            try {
                                val decoded = decode<MessageDeliveredPayload>(next.payload)
                                deliveredBatch.add(decoded.messageId to decoded.userId)
                            } catch (cancellation: CancellationException) {
                                throw cancellation
                            } catch (t: Throwable) {
                                Log.e(TAG, "failed to apply engine signal ${describe(next)}", t)
                            }
                        }
                        if (deliveredBatch.isNotEmpty()) {
                            try {
                                repo.markDeliveredBatch(deliveredBatch)
                            } catch (cancellation: CancellationException) {
                                throw cancellation
                            } catch (t: Throwable) {
                                Log.e(TAG, "failed to apply MessageDelivered batch (${deliveredBatch.size})", t)
                            }
                        }
                        continue
                    }
                    try {
                        handleEvent(signal.eventType, signal.payload)
                    } catch (cancellation: CancellationException) {
                        throw cancellation
                    } catch (t: Throwable) {
                        if (signal.eventType == "InitialState" && !initialStateApplied.isCompleted) {
                            initialStateApplied.completeExceptionally(t)
                        }
                        // One malformed or unexpected event must not stop the stream; the
                        // alternative is a silently dead app that still holds a
                        // foreground notification saying it is connected.
                        Log.e(TAG, "failed to apply engine signal ${describe(signal)}", t)
                    }
                }
                if (!initialStateApplied.isCompleted) {
                    initialStateApplied.completeExceptionally(
                        IllegalStateException("engine signal stream closed before InitialState arrived"),
                    )
                }
                Log.i(TAG, "engine signal stream closed")
            } catch (t: Throwable) {
                if (!initialStateApplied.isCompleted) {
                    initialStateApplied.completeExceptionally(t)
                }
                throw t
            } finally {
                client.cancelPending(CancellationException("engine signal stream closed"))
            }
        }
    }

    private suspend fun handleEvent(eventType: String, payload: String) {
        when (eventType) {
            // --- app and network lifecycle -----------------------------------
            "InitialState" -> {
                repo.applyInitialState(decode<InitialState>(payload))
                initialStateApplied.complete(Unit)
            }
            "AnotherDeviceActive" -> repo.setAnotherDeviceActive(true)
            "NoOtherDeviceActive" -> repo.setAnotherDeviceActive(false)
            "Quit" -> repo.emit(RepositoryEffect.EngineQuit)
            "NetworkOnline" -> repo.setNetworkOnline(true)
            "NetworkOffline" -> repo.setNetworkOnline(false)

            // --- initial sync -------------------------------------------------
            "InitialSyncStarting" -> repo.setInitialSync(InitialSyncState.Starting)
            "InitialSyncProgress" -> {
                val p = decode<InitialSyncProgressPayload>(payload)
                val fraction = if (p.total > 0) {
                    (p.completed.toDouble() / p.total.toDouble()).coerceIn(0.0, 1.0)
                } else {
                    0.0
                }
                repo.setInitialSync(InitialSyncState.Progress(fraction, p.completed, p.total))
            }
            "InitialSyncPreparing" -> repo.setInitialSync(InitialSyncState.Preparing)
            "InitialSyncComplete" -> {
                // Users, groups, settings, drafts and messages have already
                // arrived incrementally on the stream during catch-up; apply
                // any pending device name from pairing and exit onboarding.
                applyPendingDeviceName()
                repo.setInitialSync(InitialSyncState.Complete)
            }

            // --- profile and pairing ------------------------------------------
            "ProfileSet" -> {
                val event = decode<ProfileSetPayload>(payload)
                repo.setProfile(event.user)
                repo.upsertDevice(event.device)
                repo.emit(RepositoryEffect.ProfileCreated(event.user.id))
            }

            "NewSyncDeviceAdded" -> repo.emit(RepositoryEffect.SyncDeviceAdded)

            "SyncDeviceRequestAccepted" -> {
                val event = decode<SyncAcceptedPayload>(payload)
                event.devices.forEach(repo::upsertDevice)
                if (event.references) {
                    // Mark initial sync running before setting profile so the
                    // navigation host keeps OnboardingScreen on LinkProgress
                    // until InitialSyncComplete finishes loading and renaming.
                    repo.setInitialSync(InitialSyncState.Starting)
                    repo.setProfile(event.user)
                } else {
                    applyPendingDeviceName()
                    repo.setInitialSync(InitialSyncState.Complete)
                    repo.setProfile(event.user)
                }
                repo.emit(RepositoryEffect.SyncDeviceAccepted(event.user.id, event.references))
            }

            "SyncDeviceRequestRejected" ->
                repo.emit(RepositoryEffect.SyncDeviceRejected(decode<PeerPayload>(payload).peer))

            "SyncDeviceProfileRefused" ->
                repo.emit(RepositoryEffect.SyncDeviceProfileRefused(decode<ReasonPayload>(payload).reason))

            "AddUserRequestRejected" ->
                repo.emit(RepositoryEffect.AddUserRejected(decode<PeerPayload>(payload).peer))

            // --- devices --------------------------------------------------------
            "DeviceAdded" -> repo.upsertDevice(decode<Device>(payload))

            "DeviceRevoked" -> {
                val id = decode<IdPayload>(payload).id
                // Losing our own device row means this install has been cut off
                // from the network for good. Checked before removeDevice, which
                // takes the row the check reads.
                if (repo.devices.value.firstOrNull { it.id == id }?.local == true) {
                    repo.markDeviceRevoked()
                }
                repo.removeDevice(id)
            }

            "DeviceRenamed" -> decode<DeviceNamePayload>(payload).let {
                repo.renameDevice(it.id, it.name)
            }

            "DeviceLastSeen" -> decode<DeviceLastSeenPayload>(payload).let {
                repo.setDeviceLastSeen(it.id, it.lastSeen)
            }

            "DeviceListenerAdded" -> decode<DeviceListenerAddedPayload>(payload).let {
                repo.addDeviceListener(it.deviceId, it.listener)
            }

            "EncryptedDeviceAdded" -> repo.emit(RepositoryEffect.EncryptedDeviceAdded)
            "EncryptedDeviceRejected" -> repo.emit(RepositoryEffect.EncryptedDeviceRejected)

            "EncryptedDeviceManageable" -> {
                val id = decode<IdPayload>(payload).id
                repo.setDeviceUnmanageable(id, false)
                repo.emit(RepositoryEffect.EncryptedDeviceManageable(id, true))
            }

            "EncryptedDeviceUnmanageable" -> {
                val id = decode<IdPayload>(payload).id
                repo.setDeviceUnmanageable(id, true)
                repo.emit(RepositoryEffect.EncryptedDeviceManageable(id, false))
            }

            // --- users ----------------------------------------------------------
            "UserAdded" -> decode<User>(payload).let {
                repo.upsertUser(it)
                repo.emit(RepositoryEffect.UserAdded(it.id, it.displayName))
            }

            "SetUserState" -> repo.upsertUser(decode<User>(payload))

            "SetDMState" -> decode<DMStatePayload>(payload).let {
                repo.setDMState(it.id, it.state)
            }

            "UserNameUpdated" -> handleUserNameUpdated(decode(payload))
            "UserImageUpdated" -> handleUserImageUpdated(decode(payload))

            // --- messages -------------------------------------------------------
            "DisplayDirectMessage" -> decode<DirectMessage>(payload).let {
                repo.addItem(it.toConversationItem(repo.currentUserId))
                reopenDMIfClosed(it.thread)
            }
            "DisplaySentDirectMessage" -> decode<DirectMessage>(payload).let {
                repo.completePendingSend(it.toConversationItem(repo.currentUserId), it.actionId)
                reopenDMIfClosed(it.thread)
            }

            "DisplayGroupMessage" ->
                repo.addItem(decode<GroupMessage>(payload).toConversationItem(repo.currentUserId))
            "DisplaySentGroupMessage" -> decode<GroupMessage>(payload).let {
                repo.completePendingSend(it.toConversationItem(repo.currentUserId), it.actionId)
            }

            "DeleteItem" -> repo.deleteItem(decode<IdPayload>(payload).id)
            "MessageSeen" -> repo.markSeen(decode<IdPayload>(payload).id)
            "MarkMessageUndeliverable" -> repo.markUndeliverable(decode<IdPayload>(payload).id)

            "MessageDelivered" -> decode<MessageDeliveredPayload>(payload).let {
                repo.markDelivered(it.messageId, it.userId)
            }

            "ReceivedReadReceipt" -> repo.addReadReceipt(decode<ReadReceipt>(payload))

            // Decoded defensively. kotlinx parses the payload as one document,
            // so a single unparseable message would otherwise take the whole
            // batch - potentially hundreds of messages - down with it, and the
            // engine announces each message to the UI only once per catch-up.
            // Salvaging the rest costs one extra parse attempt on a path that
            // only runs when something is already wrong.
            "CatchUpMessages" -> decodeCatchUp(payload).let { catchUp ->
                repo.applyBulkUpdate(catchUp.update)
                if (!catchUp.initialSync) {
                    catchUp.update.directMessages.forEach { (userId, messages) ->
                        if (!messages.isNullOrEmpty()) reopenDMIfClosed(userId)
                    }
                }
            }

            "SetDraft" -> decode<Draft>(payload).let { repo.setDraft(it.thread, it.text) }

            // --- DM thread updates ----------------------------------------------
            "DMRetentionChanged" -> decode<UpdateDMRetention>(payload).let {
                repo.addItem(
                    ConversationItem.SystemEvent(
                        id = it.id,
                        threadId = it.thread,
                        timestamp = it.timestamp,
                        kind = SystemEventKind.RETENTION_CHANGED,
                        actorId = it.actor,
                        retention = it.retention,
                        seen = it.seen,
                    )
                )
                reopenDMIfClosed(it.thread)
            }

            "DMChatHistoryCleared" -> decode<UpdateDMClearHistory>(payload).let {
                repo.clearThreadBefore(it.thread, it.clearTime)
                repo.addItem(
                    ConversationItem.SystemEvent(
                        id = it.id,
                        threadId = it.thread,
                        timestamp = it.clearTime,
                        kind = SystemEventKind.HISTORY_CLEARED,
                        actorId = it.actor,
                        seen = it.seen,
                    )
                )
                reopenDMIfClosed(it.thread)
            }

            // --- group membership and lifecycle ----------------------------------
            "OpenNewGroupChat", "SetGroupState" -> repo.upsertGroup(decode<Group>(payload))

            "RemovedFromGroup" -> decode<chat.bounce.engine.RemovedFromGroup>(payload).let {
                val existing = repo.groups.value[it.group]
                val wasInvite = existing?.isPendingInvite == true
                val actorName = repo.users.value[it.actor]?.displayName.orEmpty()
                repo.removeGroup(it.group)
                repo.emit(
                    RepositoryEffect.RemovedFromGroup(
                        groupId = it.group,
                        actorId = it.actor,
                        groupName = existing?.name.orEmpty(),
                        actorName = actorName,
                        wasInvite = wasInvite,
                    )
                )
            }

            "GroupDeleted" -> decode<chat.bounce.engine.GroupDeleted>(payload).let {
                val existing = repo.groups.value[it.group]
                val actorName = repo.users.value[it.actor]?.displayName.orEmpty()
                repo.removeGroup(it.group)
                repo.emit(
                    RepositoryEffect.GroupDeleted(
                        groupId = it.group,
                        actorId = it.actor,
                        groupName = existing?.name.orEmpty(),
                        actorName = actorName,
                    )
                )
            }

            "RollbackGroup" -> decode<IdPayload>(payload).let {
                repo.removeGroup(it.id)
                repo.emit(RepositoryEffect.GroupRolledBack(it.id))
            }

            // --- group updates that render as system rows -------------------------
            "RenameGroup" -> decode<UpdateGroupName>(payload).let {
                repo.addItem(
                    ConversationItem.SystemEvent(
                        id = it.id,
                        threadId = it.thread,
                        timestamp = it.timestamp,
                        kind = SystemEventKind.GROUP_RENAMED,
                        actorId = it.actor,
                        name = it.name,
                        seen = it.seen,
                    )
                )
            }

            "GroupRetentionChanged" -> decode<UpdateGroupRetention>(payload).let {
                repo.addItem(
                    ConversationItem.SystemEvent(
                        id = it.id,
                        threadId = it.thread,
                        timestamp = it.timestamp,
                        kind = SystemEventKind.RETENTION_CHANGED,
                        actorId = it.actor,
                        retention = it.retention,
                        seen = it.seen,
                    )
                )
            }

            "GroupChatHistoryCleared" -> decode<UpdateGroupClearHistory>(payload).let {
                repo.clearThreadBefore(it.thread, it.clearTime)
                repo.addItem(
                    ConversationItem.SystemEvent(
                        id = it.id,
                        threadId = it.thread,
                        timestamp = it.clearTime,
                        kind = SystemEventKind.HISTORY_CLEARED,
                        actorId = it.actor,
                        seen = it.seen,
                    )
                )
            }

            "InviteUser" -> decode<UpdateGroupInviteUser>(payload).let {
                // The invitee may be a stranger; record them so the row can name
                // them after a restart, when the event has only their ID.
                repo.addUserIfAbsent(it.user)
                repo.addItem(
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
                )
            }

            "RemoveUser" -> decode<UpdateGroupRemoveUser>(payload).let {
                repo.addItem(
                    ConversationItem.SystemEvent(
                        id = it.id,
                        threadId = it.thread,
                        timestamp = it.timestamp,
                        kind = SystemEventKind.USER_REMOVED,
                        actorId = it.actor,
                        targetUserId = it.user,
                        seen = it.seen,
                    )
                )
            }

            "AdminPromoted" -> addGroupActorEvent(payload, SystemEventKind.ADMIN_PROMOTED)
            "AdminDemoted" -> addGroupActorEvent(payload, SystemEventKind.ADMIN_DEMOTED)
            "UserManagementRestricted" ->
                addGroupActorEvent(payload, SystemEventKind.USER_MANAGEMENT_RESTRICTED)
            "UserManagementUnrestricted" ->
                addGroupActorEvent(payload, SystemEventKind.USER_MANAGEMENT_UNRESTRICTED)
            "GroupEditsRestricted" ->
                addGroupActorEvent(payload, SystemEventKind.GROUP_EDITS_RESTRICTED)
            "GroupEditsUnrestricted" ->
                addGroupActorEvent(payload, SystemEventKind.GROUP_EDITS_UNRESTRICTED)
            "PostingRestricted" -> addGroupActorEvent(payload, SystemEventKind.POSTING_RESTRICTED)
            "PostingUnrestricted" ->
                addGroupActorEvent(payload, SystemEventKind.POSTING_UNRESTRICTED)
            "UserBlockedGroup" -> addGroupActorEvent(payload, SystemEventKind.USER_BLOCKED_GROUP)
            "UserChangedGroupImage" ->
                addGroupActorEvent(payload, SystemEventKind.GROUP_IMAGE_CHANGED)
            "GroupInviteRevoked" -> addGroupActorEvent(payload, SystemEventKind.INVITE_REVOKED)
            "GroupInviteAccepted" -> addGroupActorEvent(payload, SystemEventKind.INVITE_ACCEPTED)
            "GroupInviteRejected" -> addGroupActorEvent(payload, SystemEventKind.INVITE_REJECTED)

            // --- presence, typing, settings, files and notifications ----------------
            "DeviceOnline" -> repo.setDeviceOnline(decode<IdPayload>(payload).id, true)
            "DeviceOffline" -> repo.setDeviceOnline(decode<IdPayload>(payload).id, false)
            "UserOnline" -> repo.setUserOnline(decode<IdPayload>(payload).id, true)
            "UserOffline" -> repo.setUserOnline(decode<IdPayload>(payload).id, false)

            "ShowTypingIndicator" -> decode<TypingPayload>(payload).let {
                repo.setTyping(it.userId, it.threadId, true)
            }
            "HideTypingIndicator" -> decode<TypingPayload>(payload).let {
                repo.setTyping(it.userId, it.threadId, false)
            }

            "SetSettings" -> repo.setSettings(decode<Settings>(payload))
            "FileCompleted" -> repo.fileCompleted(decode<IdPayload>(payload).id)
            "FileDownloadProgress" -> decode<FileProgressPayload>(payload).let {
                repo.setFileProgress(it.id, it.progress)
            }

            // Reached only after every earlier signal has been applied, so the
            // message this refers to is already in the repository.
            "PostNotification" -> decode<PostNotificationPayload>(payload).let {
                val icon = it.icon?.takeIf(String::isNotEmpty)?.let { b64 ->
                    runCatching { Base64.decode(b64, Base64.DEFAULT) }.getOrNull()
                }
                notifier.onNotificationPost(
                    EngineSignal.NotificationPost(
                        id = it.id,
                        kind = it.kind,
                        openThread = it.openThread,
                        icon = icon,
                        authorId = it.authorId,
                        authorName = it.authorName,
                        groupName = it.groupName,
                        text = it.text,
                        imageCount = it.imageCount,
                        fileCount = it.fileCount,
                    ),
                )
            }
            "ClearNotification" -> notifier.onNotificationClear(decode<IdPayload>(payload).id)

            // --- async action results and responses ------------------------------
            "ActionResult" -> client.onActionResult(decode<ActionResultPayload>(payload))
            "SetSecurityStatus" -> repo.setSecurityStatus(decode<SetSecurityStatusPayload>(payload).status)
            "RecoveryCodeCreated" -> decode<RecoveryCodeCreatedPayload>(payload).let {
                client.onStringResult(it.actionId, it.code)
            }
            "AddUserString", "SyncString" -> decode<OfferStringPayload>(payload).let {
                client.onStringResult(it.actionId, it.value)
            }
            "DMHistory" -> decode<DMHistoryPayload>(payload).let {
                repo.applyDMHistory(it.userId, it.history)
            }
            "ThreadHistoryPage" -> decode<ThreadHistoryPagePayload>(payload).let {
                repo.applyThreadHistoryPage(it.thread, it.isGroup, it.hasMore, it.nextCursor, it.history)
            }

            else -> Log.w(TAG, "ignoring unknown engine event type '$eventType'")
        }
    }

    private fun addGroupActorEvent(payload: String, kind: SystemEventKind) {
        val update = decode<GroupActorUpdate>(payload)
        repo.addItem(
            ConversationItem.SystemEvent(
                id = update.id,
                threadId = update.thread,
                timestamp = update.timestamp,
                kind = kind,
                actorId = update.actor,
                targetUserId = update.userId.ifEmpty { null },
                seen = update.seen,
            )
        )
    }

    /**
     * Profile-level changes carry no thread, because they are true everywhere.
     * The row is duplicated into each conversation the user is visible in, which
     * is what the desktop client does; the shared frame ID means DeleteItem
     * still removes every copy.
     */
    private fun handleUserNameUpdated(update: UpdateUserUpdateName) {
        repo.userById(update.user)?.let { repo.upsertUser(it.copy(name = update.name)) }
        repo.addItems(
            repo.threadsForUserUpdate(update.user).map { threadId ->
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
        )
    }

    /**
     * The callback carries no image ID, only "user X changed their picture", so
     * nothing here updates the avatar: the engine emits SetUserState from the
     * same updateUser frame and that snapshot carries the new Images list.
     */
    private fun handleUserImageUpdated(update: UpdateUserUpdateImage) {
        repo.addItems(
            repo.threadsForUserUpdate(update.user).map { threadId ->
                ConversationItem.SystemEvent(
                    id = update.id,
                    threadId = threadId,
                    timestamp = update.timestamp,
                    kind = SystemEventKind.USER_IMAGE_CHANGED,
                    actorId = update.user,
                    targetUserId = update.user,
                )
            }
        )
    }

    private fun reopenDMIfClosed(userId: String) {
        if (userId.isEmpty()) return
        val open = if (userId == repo.currentUserId) {
            repo.profile.value?.state?.open == true
        } else {
            repo.userById(userId)?.state?.open == true
        }
        if (open) return
        pumpScope?.launch {
            runCatching { client.setOpenDM(userId, true) }
                .onFailure { Log.w(TAG, "failed to reopen DM $userId", it) }
        }
    }

    private inline fun <reified T> decode(payload: String): T = json.decodeFromString<T>(payload)

    /**
     * Parses a catch-up payload, falling back to per-message parsing.
     *
     * The strict path is the normal one. If it throws, the batch is re-walked
     * message by message so one bad element costs one message instead of the
     * whole catch-up, and the offender is named in the log rather than
     * disappearing into a single "failed to apply" line.
     */
    private fun decodeCatchUp(payload: String): CatchUpPayload =
        runCatching { decode<CatchUpPayload>(payload) }.getOrElse { strict ->
            Log.e(TAG, "catch-up payload did not parse as a whole; salvaging per message", strict)
            val doc = runCatching { json.parseToJsonElement(payload).jsonObject }.getOrNull()
                ?: return CatchUpPayload()
            val initialSync = runCatching { doc["InitialSync"]?.jsonPrimitive?.booleanOrNull == true }.getOrDefault(false)
            val root = doc["Update"]?.jsonObject ?: return CatchUpPayload(initialSync = initialSync)

            fun <T> salvage(field: String, decodeOne: (JsonElement) -> T): Map<String, List<T>> =
                root[field]?.jsonObject.orEmpty().mapValues { (thread, arr) ->
                    arr.jsonArray.mapNotNull { element ->
                        runCatching { decodeOne(element) }.getOrElse {
                            Log.e(TAG, "dropping one message in thread $thread", it)
                            null
                        }
                    }
                }

            CatchUpPayload(
                update = BulkUpdate(
                    directMessages = salvage("DirectMessages") { json.decodeFromJsonElement<DirectMessage>(it) },
                    groupMessages = salvage("GroupMessages") { json.decodeFromJsonElement<GroupMessage>(it) },
                ),
                initialSync = initialSync,
            )
        }


    /**
     * Broadcasts the device name chosen during the "link to an existing profile"
     * onboarding flow once this device's row exists and initial sync has finished.
     */
    private fun applyPendingDeviceName() {
        val wanted = repo.consumePendingLinkDeviceName()?.trim().orEmpty()
        if (wanted.isBlank()) return
        val local = repo.devices.value.firstOrNull { it.local }
        if (local == null) {
            Log.w(TAG, "cannot apply linked device name: local device row missing")
            return
        }
        if (wanted == local.name) return
        // Launch off the event pump loop so awaiting renameDevice's ActionResult
        // cannot block the pump that delivers it.
        pumpScope?.launch {
            runCatching { client.renameDevice(local.id, wanted) }
                .onFailure { Log.w(TAG, "failed to rename newly linked device", it) }
        }
    }

    /** Log without dumping message text into logcat. */
    private fun describe(signal: EngineSignal): String = signal.eventType

    private companion object {
        const val TAG = "BouncePump"
        const val MAX_DELIVERED_BATCH = 4096

        /**
         * EngineClient.json, plus coerceInputValues.
         *
         * Go marshals a nil slice as `null`, not `[]`, and several engine DTOs
         * leave slices unset - DisplaySentDirectMessage never populates
         * ReadReceipts or DeliveredTo, so both arrive as an explicit null.
         * Without coercion kotlinx rejects that against a non-nullable
         * List-with-a-default instead of falling back to the default, and every
         * outgoing message would be dropped here as a parse failure.
         */
        val json = Json(EngineClient.json) { coerceInputValues = true }
    }
}

// --- envelope payloads ---------------------------------------------------------
//
// Every event struct in chat/events.go marshals with Go's default PascalCase
// field names, matching the DTOs in Models.kt.

@Serializable
private data class IdPayload(@SerialName("ID") val id: String = "")

@Serializable
private data class PeerPayload(@SerialName("Peer") val peer: String = "")

@Serializable
private data class ReasonPayload(@SerialName("Reason") val reason: String = "")

@Serializable
private data class ProfileSetPayload(
    @SerialName("User") val user: User = User(),
    @SerialName("Device") val device: Device = Device(),
)

@Serializable
private data class SyncAcceptedPayload(
    @SerialName("User") val user: User = User(),
    @SerialName("Devices") val devices: List<Device> = emptyList(),
    @SerialName("References") val references: Boolean = false,
)

@Serializable
private data class DeviceNamePayload(
    @SerialName("ID") val id: String = "",
    @SerialName("Name") val name: String = "",
)

@Serializable
private data class DeviceLastSeenPayload(
    @SerialName("ID") val id: String = "",
    @SerialName("LastSeen") val lastSeen: Long = 0,
)

@Serializable
private data class DeviceListenerAddedPayload(
    @SerialName("DeviceID") val deviceId: String = "",
    @SerialName("Listener") val listener: Listener = Listener(),
)

@Serializable
private data class DMStatePayload(
    @SerialName("ID") val id: String = "",
    @SerialName("State") val state: DMState = DMState(),
)

@Serializable
private data class MessageDeliveredPayload(
    @SerialName("MessageID") val messageId: String = "",
    @SerialName("UserID") val userId: String = "",
)

@Serializable
private data class CatchUpPayload(
    @SerialName("Update") val update: BulkUpdate = BulkUpdate(),
    @SerialName("InitialSync") val initialSync: Boolean = false,
)

@Serializable
private data class TypingPayload(
    @SerialName("UserID") val userId: String = "",
    @SerialName("ThreadID") val threadId: String = "",
)

@Serializable
private data class FileProgressPayload(
    @SerialName("ID") val id: String = "",
    @SerialName("Progress") val progress: Double = 0.0,
)

@Serializable
private data class InitialSyncProgressPayload(
    @SerialName("Completed") val completed: Int = 0,
    @SerialName("Total") val total: Int = 0,
)

@Serializable
private data class PostNotificationPayload(
    @SerialName("ID") val id: String = "",
    @SerialName("Kind") val kind: String = "",
    @SerialName("OpenThread") val openThread: String = "",
    @SerialName("Icon") val icon: String? = null,
    @SerialName("AuthorID") val authorId: String = "",
    @SerialName("AuthorName") val authorName: String = "",
    @SerialName("GroupName") val groupName: String = "",
    @SerialName("Text") val text: String = "",
    @SerialName("ImageCount") val imageCount: Int = 0,
    @SerialName("FileCount") val fileCount: Int = 0,
)

@Serializable
private data class SetSecurityStatusPayload(
    @SerialName("Status") val status: SecurityStatus = SecurityStatus(),
)

@Serializable
private data class RecoveryCodeCreatedPayload(
    @SerialName("ActionID") val actionId: String = "",
    @SerialName("Code") val code: String = "",
)

@Serializable
private data class OfferStringPayload(
    @SerialName("ActionID") val actionId: String = "",
    @SerialName("Value") val value: String = "",
)

@Serializable
private data class DMHistoryPayload(
    @SerialName("UserID") val userId: String = "",
    @SerialName("History") val history: InitialState = InitialState(),
)

@Serializable
private data class ThreadHistoryPagePayload(
    @SerialName("Thread") val thread: String = "",
    @SerialName("IsGroup") val isGroup: Boolean = false,
    @SerialName("HasMore") val hasMore: Boolean = false,
    @SerialName("NextCursor") val nextCursor: HistoryCursor = HistoryCursor(),
    @SerialName("History") val history: InitialState = InitialState(),
)
