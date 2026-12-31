package chat.bounce.engine

import android.os.SystemClock
import android.util.Log
import chat.bounce.goengine.Engine
import chat.bounce.goengine.FileReader
import java.security.SecureRandom
import java.util.concurrent.ConcurrentHashMap
import kotlinx.coroutines.CompletableDeferred
import kotlinx.coroutines.CoroutineDispatcher
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.withContext
import kotlinx.serialization.json.Json

/**
 * Thrown when an asynchronous engine action completes with `OK = false`.
 *
 * [message] carries [errorCode] when one is present (matching the
 * `Goengine.Error*` constants, just like pre-engine `Start`/`Recover` errors),
 * and falls back to the human-readable [errorText] otherwise.
 */
class EngineActionException(
    val errorCode: String,
    val errorText: String,
) : Exception(errorCode.ifEmpty { errorText })

/**
 * Suspending facade over the gomobile [Engine].
 *
 * Tracked mutations enqueue non-blockingly onto the engine's internal FIFO (or
 * spawn their own dial goroutine for pairing) with a caller-generated action ID
 * and suspend without holding an IO thread until the matching `ActionResult`
 * (or string response event) arrives on the event stream.
 *
 * Synchronous file/media reads and lifecycle calls stay on [Dispatchers.IO].
 * [openFile] is the one non-suspending exception, and says why.
 */
class EngineClient(
    private val engine: Engine,
    private val io: CoroutineDispatcher = Dispatchers.IO,
) {
    private val pendingActions = ConcurrentHashMap<String, CompletableDeferred<ActionResultPayload>>()
    private val pendingStrings = ConcurrentHashMap<String, CompletableDeferred<String>>()

    /**
     * Every JNI hop into Go funnels through here so slow hops surface in logs.
     *
     * SQLite runs in WAL mode with SetMaxOpenConns(4) (concurrent reads,
     * immediate-locked writes), and engine mutations enqueue non-blockingly
     * onto the engine's internal FIFO.
     */
    private suspend fun <T> call(name: String, block: (Engine) -> T): T = withContext(io) {
        val startedAt = SystemClock.elapsedRealtime()
        try {
            block(engine)
        } finally {
            val elapsed = SystemClock.elapsedRealtime() - startedAt
            if (elapsed >= SLOW_CALL_MS) Log.w(TAG, "engine call $name took ${elapsed}ms")
        }
    }

    /**
     * Enqueues a tracked async engine action with [actionId] (generating one
     * when omitted) and suspends until the engine emits the matching
     * `ActionResult`. Throws [EngineActionException] if the action fails.
     */
    private suspend fun awaitAction(
        name: String,
        actionId: String = "",
        enqueue: (Engine, String) -> Unit,
    ) {
        val id = actionId.ifEmpty { newActionId() }
        val deferred = CompletableDeferred<ActionResultPayload>()
        pendingActions[id] = deferred
        try {
            call(name) { enqueue(it, id) }
        } catch (t: Throwable) {
            pendingActions.remove(id, deferred)
            throw t
        }
        val result = try {
            deferred.await()
        } catch (t: Throwable) {
            pendingActions.remove(id, deferred)
            throw t
        }
        if (!result.ok) {
            throw EngineActionException(result.errorCode, result.error)
        }
    }

    /**
     * Enqueues an async action whose success payload arrives as a string event
     * (`AddUserString`, `SyncString`, or `RecoveryCodeCreated`) carrying the
     * same `ActionID`. If an `ActionResult` arrives with `OK = false`, the
     * awaiting coroutine receives [EngineActionException].
     */
    private suspend fun awaitString(
        name: String,
        enqueue: (Engine, String) -> Unit,
    ): String {
        val id = newActionId()
        val deferred = CompletableDeferred<String>()
        pendingStrings[id] = deferred
        try {
            call(name) { enqueue(it, id) }
        } catch (t: Throwable) {
            pendingStrings.remove(id, deferred)
            throw t
        }
        return try {
            deferred.await()
        } catch (t: Throwable) {
            pendingStrings.remove(id, deferred)
            throw t
        }
    }

    /** Called by EngineEventPump when an `ActionResult` event arrives. */
    internal fun onActionResult(result: ActionResultPayload) {
        pendingActions.remove(result.actionId)?.complete(result)
        if (!result.ok) {
            pendingStrings.remove(result.actionId)?.completeExceptionally(
                EngineActionException(result.errorCode, result.error),
            )
        }
    }

    /** Called by EngineEventPump when `AddUserString`, `SyncString`, or `RecoveryCodeCreated` arrives. */
    internal fun onStringResult(actionId: String, value: String) {
        pendingStrings.remove(actionId)?.complete(value)
    }

    /** Fails every in-flight awaited action when the event stream closes on shutdown. */
    internal fun cancelPending(cause: Throwable) {
        pendingActions.keys.toList().forEach { id ->
            pendingActions.remove(id)?.completeExceptionally(cause)
        }
        pendingStrings.keys.toList().forEach { id ->
            pendingStrings.remove(id)?.completeExceptionally(cause)
        }
    }

    val isReady: Boolean get() = engine.ready()

    // --- profile -----------------------------------------------------------

    suspend fun setProfile(name: String, image: ByteArray, deviceName: String) =
        awaitAction("setProfile") { e, id -> e.setProfile(name, image, deviceName, id) }

    suspend fun updateProfileName(name: String) =
        awaitAction("updateProfileName") { e, id -> e.updateProfileName(name, id) }

    suspend fun updateProfileImage(image: ByteArray) =
        awaitAction("updateProfileImage") { e, id -> e.updateProfileImage(image, id) }

    suspend fun currentUserId(): String = call("currentUserId") { it.currentUserID() }

    // --- pairing and contacts ----------------------------------------------

    suspend fun newAddUserString(): String =
        awaitString("requestAddUserString") { e, id -> e.requestAddUserString(id) }

    suspend fun requestToAddUser(offer: String) =
        awaitAction("requestToAddUser") { e, id -> e.requestToAddUser(offer, id) }

    suspend fun newSyncString(): String =
        awaitString("requestSyncString") { e, id -> e.requestSyncString(id) }

    suspend fun requestToSync(data: String) =
        awaitAction("requestToSync") { e, id -> e.requestToSync(data, id) }

    /**
     * Gives up on a pairing request that has not been answered. False means the
     * answer was accepted first, and pairing is going ahead.
     */
    suspend fun cancelSyncRequest(): Boolean = call("cancelSyncRequest") { it.cancelSyncRequest() }

    suspend fun requestToManageEncryptedDevice(data: String) =
        awaitAction("requestToManageEncryptedDevice") { e, id -> e.requestToManageEncryptedDevice(data, id) }

    // --- devices -----------------------------------------------------------

    suspend fun renameDevice(deviceId: String, name: String) =
        awaitAction("renameDevice") { e, id -> e.renameDevice(deviceId, name, id) }

    suspend fun revokeDevice(deviceId: String) =
        awaitAction("revokeDevice") { e, id -> e.revokeDevice(deviceId, id) }

    suspend fun currentDeviceActive() = call("currentDeviceActive") { it.currentDeviceActive() }

    // --- users -------------------------------------------------------------

    suspend fun aliasUser(userId: String, alias: String) =
        awaitAction("aliasUser") { e, id -> e.aliasUser(userId, alias, id) }

    suspend fun setUserNotes(userId: String, notes: String) =
        awaitAction("setUserNotes") { e, id -> e.setUserNotes(userId, notes, id) }

    suspend fun blockUser(userId: String) =
        awaitAction("blockUser") { e, id -> e.blockUser(userId, id) }

    suspend fun unblockUser(userId: String) =
        awaitAction("unblockUser") { e, id -> e.unblockUser(userId, id) }

    suspend fun userConnectionDesired(userId: String) = call("userConnectionDesired") { it.userConnectionDesired(userId) }

    suspend fun groupConnectionDesired(groupId: String) = call("groupConnectionDesired") { it.groupConnectionDesired(groupId) }

    // --- DM threads --------------------------------------------------------

    suspend fun setOpenDM(userId: String, open: Boolean) =
        awaitAction("setOpenDM") { e, id -> e.setOpenDM(userId, open, id) }

    suspend fun setDMRetention(userId: String, retention: Long) =
        awaitAction("setDMRetention") { e, id -> e.setDMRetention(userId, retention, id) }

    suspend fun setDMMutedUntil(userId: String, mutedUntil: Long) =
        awaitAction("setDMMutedUntil") { e, id -> e.setDMMutedUntil(userId, mutedUntil, id) }

    suspend fun setDMReadReceiptSettings(userId: String, override: Boolean, enabled: Boolean) =
        awaitAction("setDMReadReceiptSettings") { e, id -> e.setDMReadReceiptSettings(userId, override, enabled, id) }

    suspend fun setDMTypingIndicatorSettings(userId: String, override: Boolean, enabled: Boolean) =
        awaitAction("setDMTypingIndicatorSettings") { e, id -> e.setDMTypingIndicatorSettings(userId, override, enabled, id) }

    suspend fun setDMLastOpened(userId: String, timestamp: Long) =
        call("setDMLastOpened") { it.setDMLastOpened(userId, timestamp) }

    suspend fun clearDMChatHistory(userId: String) =
        awaitAction("clearDMChatHistory") { e, id -> e.clearDMChatHistory(userId, id) }

    suspend fun markAllDirectMessagesAsRead(userId: String) =
        call("markAllDirectMessagesAsRead") { it.markAllDirectMessagesAsRead(userId) }

    suspend fun loadThreadHistory(
        threadId: String,
        isGroup: Boolean,
        beforeTimestamp: Long,
        beforeSavedAt: Long,
        beforeId: String,
        limit: Int,
    ) = call("loadThreadHistory") {
        it.loadThreadHistory(threadId, isGroup, beforeTimestamp, beforeSavedAt, beforeId, limit.toLong())
    }

    suspend fun typingInDirectMessage(userId: String) = call("typingInDirectMessage") { it.typingInDirectMessage(userId) }

    // --- groups ------------------------------------------------------------

    suspend fun createGroup(newGroup: NewGroup, image: ByteArray = ByteArray(0)) =
        awaitAction("createGroup") { e, id -> e.createGroup(json.encodeToString(newGroup), image, id) }

    suspend fun renameGroup(groupId: String, name: String) =
        awaitAction("renameGroup") { e, id -> e.renameGroup(groupId, name, id) }

    suspend fun setGroupImage(groupId: String, image: ByteArray) =
        awaitAction("setGroupImage") { e, id -> e.setGroupImage(groupId, image, id) }

    suspend fun deleteGroup(groupId: String) =
        awaitAction("deleteGroup") { e, id -> e.deleteGroup(groupId, id) }

    suspend fun blockGroup(groupId: String) =
        awaitAction("blockGroup") { e, id -> e.blockGroup(groupId, id) }

    suspend fun acceptInvite(groupId: String) =
        awaitAction("acceptInvite") { e, id -> e.acceptInvite(groupId, id) }

    suspend fun rejectInvite(groupId: String) =
        awaitAction("rejectInvite") { e, id -> e.rejectInvite(groupId, id) }

    suspend fun inviteUserToGroup(groupId: String, userId: String) =
        awaitAction("inviteUserToGroup") { e, id -> e.inviteUserToGroup(groupId, userId, id) }

    suspend fun revokeInvite(groupId: String, userId: String) =
        awaitAction("revokeInvite") { e, id -> e.revokeInvite(groupId, userId, id) }

    suspend fun removeUserFromGroup(groupId: String, userId: String) =
        awaitAction("removeUserFromGroup") { e, id -> e.removeUserFromGroup(groupId, userId, id) }

    suspend fun promoteGroupAdmin(groupId: String, userId: String) =
        awaitAction("promoteGroupAdmin") { e, id -> e.promoteGroupAdmin(groupId, userId, id) }

    suspend fun demoteGroupAdmin(groupId: String, userId: String) =
        awaitAction("demoteGroupAdmin") { e, id -> e.demoteGroupAdmin(groupId, userId, id) }

    suspend fun restrictUserManagement(groupId: String) =
        awaitAction("restrictUserManagement") { e, id -> e.restrictUserManagement(groupId, id) }

    suspend fun unrestrictUserManagement(groupId: String) =
        awaitAction("unrestrictUserManagement") { e, id -> e.unrestrictUserManagement(groupId, id) }

    suspend fun restrictGroupEdits(groupId: String) =
        awaitAction("restrictGroupEdits") { e, id -> e.restrictGroupEdits(groupId, id) }

    suspend fun unrestrictGroupEdits(groupId: String) =
        awaitAction("unrestrictGroupEdits") { e, id -> e.unrestrictGroupEdits(groupId, id) }

    suspend fun restrictPosting(groupId: String) =
        awaitAction("restrictPosting") { e, id -> e.restrictPosting(groupId, id) }

    suspend fun unrestrictPosting(groupId: String) =
        awaitAction("unrestrictPosting") { e, id -> e.unrestrictPosting(groupId, id) }

    suspend fun setGroupRetention(groupId: String, retention: Long) =
        awaitAction("setGroupRetention") { e, id -> e.setGroupRetention(groupId, retention, id) }

    suspend fun setGroupMutedUntil(groupId: String, mutedUntil: Long) =
        awaitAction("setGroupMutedUntil") { e, id -> e.setGroupMutedUntil(groupId, mutedUntil, id) }

    suspend fun setGroupReadReceiptSettings(groupId: String, override: Boolean, enabled: Boolean) =
        awaitAction("setGroupReadReceiptSettings") { e, id -> e.setGroupReadReceiptSettings(groupId, override, enabled, id) }

    suspend fun setGroupTypingIndicatorSettings(groupId: String, override: Boolean, enabled: Boolean) =
        awaitAction("setGroupTypingIndicatorSettings") { e, id -> e.setGroupTypingIndicatorSettings(groupId, override, enabled, id) }

    suspend fun setGroupLastOpened(groupId: String, timestamp: Long) =
        call("setGroupLastOpened") { it.setGroupLastOpened(groupId, timestamp) }

    suspend fun clearGroupChatHistory(groupId: String) =
        awaitAction("clearGroupChatHistory") { e, id -> e.clearGroupChatHistory(groupId, id) }

    suspend fun markAllGroupMessagesAsRead(groupId: String) =
        call("markAllGroupMessagesAsRead") { it.markAllGroupMessagesAsRead(groupId) }

    suspend fun typingInGroup(groupId: String) = call("typingInGroup") { it.typingInGroup(groupId) }

    // --- messages ----------------------------------------------------------

    /**
     * [actionId] is a 128-hex-character ID of the caller's choosing, echoed back as
     * ActionID on both DisplaySent* and ActionResult so the caller can match
     * the outcome to the send; when empty a fresh ID is generated.
     */
    suspend fun sendDirectMessage(
        threadId: String,
        text: String,
        attachments: List<OutgoingAttachment> = emptyList(),
        actionId: String = "",
    ) = awaitAction("sendDirectMessage", actionId) { e, id ->
        e.sendDirectMessage(threadId, text, encodeAttachments(attachments), id)
    }

    suspend fun sendGroupMessage(
        threadId: String,
        text: String,
        attachments: List<OutgoingAttachment> = emptyList(),
        actionId: String = "",
    ) = awaitAction("sendGroupMessage", actionId) { e, id ->
        e.sendGroupMessage(threadId, text, encodeAttachments(attachments), id)
    }

    private fun encodeAttachments(attachments: List<OutgoingAttachment>): String =
        if (attachments.isEmpty()) "" else json.encodeToString(attachments)

    // --- state -------------------------------------------------------------

    suspend fun networkOnline(): Boolean = call("networkOnline") { it.networkOnline() }

    /**
     * The engine's build identity, for display. Answered from the Go package
     * rather than a running engine, so it works before startup finishes.
     */
    suspend fun versionString(): String = call("versionString") { it.versionString() }

    // --- at-rest protection ------------------------------------------------
    //
    // Both calls below throw EngineActionException (whose message is one of
    // Goengine.Error*) when the engine refuses for a reason the user can act on,
    // such as a wrong password. On success the engine also emits
    // SetSecurityStatus, which updates ChatRepository.securityStatus.

    /** Sets, changes or removes the password: [current] is empty when none is set, an empty [new] removes it. */
    suspend fun setPassword(current: String, new: String) =
        awaitAction("setPassword") { e, id -> e.setPassword(current, new, id) }

    /** Returns the new code, which replaces the one before it and cannot be asked for again. */
    suspend fun createRecoveryCode(password: String): String =
        awaitString("createRecoveryCode") { e, id -> e.createRecoveryCode(password, id) }

    // --- read state, drafts, presence hints --------------------------------

    suspend fun markAsRead(id: String, frameType: String) = call("markAsRead") { it.markAsRead(id, frameType) }

    /** Pass an empty string to mean "no thread is open". */
    suspend fun setActiveThread(threadId: String) = call("setActiveThread") { it.setActiveThread(threadId) }

    suspend fun setScrolledDown(threadId: String, value: Boolean) =
        call("setScrolledDown") { it.setScrolledDown(threadId, value) }

    suspend fun updateDraft(threadId: String, text: String) = call("updateDraft") { it.updateDraft(threadId, text) }

    suspend fun setForeground(foreground: Boolean) = call("setForeground") { it.setForeground(foreground) }

    suspend fun setNotificationIcon(threadId: String, icon: ByteArray) =
        call("setNotificationIcon") { it.setNotificationIcon(threadId, icon) }

    // --- settings ----------------------------------------------------------

    suspend fun setAutoJoinGroups(value: Int) = call("setAutoJoinGroups") { it.setAutoJoinGroups(value) }

    suspend fun setNewDMRetention(value: Long) = call("setNewDMRetention") { it.setNewDMRetention(value) }

    suspend fun setNewGroupRetention(value: Long) = call("setNewGroupRetention") { it.setNewGroupRetention(value) }

    suspend fun setNewGroupRestrictUserManagement(value: Boolean) =
        call("setNewGroupRestrictUserManagement") { it.setNewGroupRestrictUserManagement(value) }

    suspend fun setNewGroupRestrictGroupEdits(value: Boolean) =
        call("setNewGroupRestrictGroupEdits") { it.setNewGroupRestrictGroupEdits(value) }

    suspend fun setNewGroupRestrictPosting(value: Boolean) =
        call("setNewGroupRestrictPosting") { it.setNewGroupRestrictPosting(value) }

    suspend fun setReadReceiptsByDefault(value: Boolean) = call("setReadReceiptsByDefault") { it.setReadReceiptsByDefault(value) }

    suspend fun setTypingIndicatorsByDefault(value: Boolean) =
        call("setTypingIndicatorsByDefault") { it.setTypingIndicatorsByDefault(value) }

    // --- files -------------------------------------------------------------

    /**
     * A content URI a completed file can be read from, or null if it is not
     * finished.
     *
     * A file too large to embed is the user's own, kept where it was attached
     * from or downloaded to, and is read from the content URI it already has.
     * Anything else is kept by the engine, encrypted, and is read through
     * [BlobProvider], which has the engine decrypt what is asked for. Either
     * way the answer is something a ContentResolver, a VideoView or a
     * MediaMetadataRetriever can be handed as it is.
     */
    suspend fun fileSource(fileId: String): String? {
        val location = call("filePath") { runCatching { it.getFilePath(fileId) }.getOrNull() } ?: return null
        return location.ifEmpty { BlobProvider.uriFor(fileId).toString() }
    }

    /**
     * The whole of a completed file, decrypted. For what has to be in memory
     * anyway, an image about to be decoded: all of it crosses JNI as one array.
     */
    suspend fun fileData(fileId: String): ByteArray = call("fileData") { it.getFileData(fileId) }

    /**
     * Opens a completed file to be read from any offset. The caller closes it.
     *
     * Not suspending, unlike everything else here. Its one caller is
     * [BlobProvider], which is called by the system on a thread of the system's
     * choosing and has to answer on that thread. BLOCKING: never call it from
     * the main thread.
     */
    fun openFile(fileId: String): FileReader = engine.openFile(fileId)

    suspend fun fileDownloaded(fileId: String): Boolean = call("fileDownloaded") { it.fileDownloaded(fileId) }

    suspend fun fileEmbedded(fileId: String): Boolean = call("fileEmbedded") { it.fileEmbedded(fileId) }

    suspend fun fileWanted(fileId: String): Boolean = call("fileWanted") { it.fileWanted(fileId) }

    suspend fun downloadFileToDisk(fileId: String, destination: String) =
        call("downloadFileToDisk") { it.downloadFileToDisk(fileId, destination) }

    suspend fun cancelDownload(fileId: String) = call("cancelDownload") { it.cancelDownload(fileId) }

    // --- background sync ---------------------------------------------------

    /**
     * Blocks on [io] until at least one sync device completes a bidirectional
     * frame reference flow, [timeoutMs] elapses, [cancelWaitForSync] is called,
     * or the engine shuts down. Does not go through [call] because waiting for
     * seconds is expected rather than a stall warning.
     */
    suspend fun waitForSync(timeoutMs: Long): Boolean = withContext(io) {
        engine.waitForSync(timeoutMs)
    }

    /**
     * Unblocks an active [waitForSync] call without stopping the engine.
     * Safe to call from any thread; does not touch SQLite or block on Start/Stop.
     */
    fun cancelWaitForSync() {
        engine.cancelWaitForSync()
    }

    companion object {

        private const val TAG = "BounceEngineCall"

        /**
         * Anything at or over this is worth seeing. Well above a healthy call,
         * which is sub-millisecond, and well under a stall a user would notice.
         */
        private const val SLOW_CALL_MS = 100L

        private val secureRandom = SecureRandom()

        /** Fresh 128-hex-character engine ID for correlating async engine actions. */
        fun newActionId(): String =
            ByteArray(64).also { secureRandom.nextBytes(it) }.joinToString("") { "%02x".format(it) }

        /**
         * ignoreUnknownKeys so a Go-side DTO that gains a field degrades to a
         * no-op rather than throwing; isLenient stays off so genuine shape
         * mismatches still surface.
         *
         * coerceInputValues is load-bearing, not defensive: Go marshals a nil
         * slice as JSON `null`, and the engine routinely emits messages with
         * unset ReadReceipts/DeliveredTo (chat/direct_message.go builds
         * DisplaySentDirectMessage without them). Without coercion kotlinx
         * rejects an explicit null for a non-nullable List even when it has a
         * default, and every sent message would fail to parse.
         */
        val json = Json {
            ignoreUnknownKeys = true
            encodeDefaults = true
            coerceInputValues = true
        }
    }
}
