package chat.bounce.engine

import android.util.Log
import chat.bounce.goengine.EventSink
import kotlinx.coroutines.channels.Channel

/**
 * The Go-facing side of the boundary: implements [EventSink] and does nothing
 * but hand each event to a channel.
 *
 * THREADING - [onEvent] runs sequentially on the single Go-owned OS thread
 * draining chat.Engine.Events(). Never the main looper. Keep the body a single
 * non-blocking trySend so the Go pump stays drained.
 *
 * The channel is UNLIMITED rather than a SharedFlow with DROP_OLDEST: dropping
 * a message under load is far worse for a chat app than a transient memory
 * blip, and UNLIMITED preserves emission order, which the notification
 * correlation in [EngineSignal] depends on.
 */
class EngineBridge : EventSink {

    private val channel = Channel<EngineSignal>(Channel.UNLIMITED)

    /** Drained by exactly one collector, in [chat.bounce.data.EngineEventPump]. */
    val signals: Channel<EngineSignal> get() = channel

    override fun onEvent(eventType: String, payload: String) {
        val result = channel.trySend(EngineSignal(eventType, payload))
        if (result.isFailure) {
            // Cannot happen with an UNLIMITED channel unless it has been closed,
            // which only happens at shutdown.
            Log.w(TAG, "dropped engine signal $eventType")
        }
    }

    fun close() {
        channel.close()
    }

    private companion object {
        const val TAG = "BounceBridge"
    }
}
