package chat.bounce.engine

/**
 * Everything the Go engine pushes at us, in one ordered stream.
 *
 * UI updates, presence, typing, progress, and notification requests all share a
 * single ordered stream from chat.Engine.Events(). The engine emits
 * DisplayDirectMessage before PostNotification for the same message, so the
 * single ordered consumer in [chat.bounce.data.EngineEventPump] is guaranteed
 * to have recorded the structured message - author, timestamp, attachments - by
 * the time it handles the matching notification.
 */
data class EngineSignal(val eventType: String, val payload: String) {

    /**
     * Decoded payload of a PostNotification event.
     *
     * [id] is the *message* UUID (or, for group add/invite, the group UUID),
     * [openThread] is the conversation UUID. [icon] is a 128x128 PNG of the
     * conversation avatar, possibly empty.
     */
    data class NotificationPost(
        val id: String,
        val title: String,
        val content: String,
        val openThread: String,
        val icon: ByteArray?,
    ) {
        // ByteArray breaks data-class equality; these are never compared, but
        // overriding keeps the compiler warning honest.
        override fun equals(other: Any?): Boolean = this === other
        override fun hashCode(): Int = id.hashCode()
    }
}
