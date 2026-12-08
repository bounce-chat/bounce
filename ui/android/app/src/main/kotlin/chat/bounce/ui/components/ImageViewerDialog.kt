package chat.bounce.ui.components

import android.content.Context
import android.net.Uri
import android.util.Log
import androidx.activity.compose.rememberLauncherForActivityResult
import androidx.activity.result.contract.ActivityResultContracts
import androidx.compose.foundation.Image
import androidx.compose.foundation.background
import androidx.compose.foundation.gestures.detectTapGestures
import androidx.compose.foundation.gestures.rememberTransformableState
import androidx.compose.foundation.gestures.transformable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.pager.HorizontalPager
import androidx.compose.foundation.pager.rememberPagerState
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.filled.Close
import androidx.compose.material.icons.outlined.SaveAlt
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableFloatStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.produceState
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.geometry.Offset
import androidx.compose.ui.geometry.isSpecified
import androidx.compose.ui.graphics.ImageBitmap
import androidx.compose.ui.graphics.asImageBitmap
import androidx.compose.ui.graphics.graphicsLayer
import androidx.compose.ui.input.pointer.pointerInput
import androidx.compose.ui.layout.ContentScale
import androidx.compose.ui.layout.onSizeChanged
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.unit.IntSize
import androidx.compose.ui.unit.dp
import androidx.compose.ui.window.Dialog
import androidx.compose.ui.window.DialogProperties
import chat.bounce.R
import chat.bounce.data.ImageCache
import chat.bounce.engine.EngineClient
import chat.bounce.engine.EngineHolder
import chat.bounce.engine.ImageAttachment
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import java.io.FileNotFoundException
import kotlin.math.max

/**
 * Full-screen image lightbox with pinch-to-zoom, double-tap zoom, paging, and save.
 *
 * Shared by thread attachments (in Conversation) and profile avatars (in UserCard
 * and Contact Profile). Kept as a Dialog rather than a NavHost destination so it
 * dismisses back into the exact scroll position of the screen underneath.
 */
@Composable
fun ImageViewerDialog(
    images: List<ImageAttachment>,
    initialIndex: Int,
    onSave: (ImageAttachment, Uri) -> Unit,
    onDismiss: () -> Unit,
) {
    val context = LocalContext.current
    val pagerState = rememberPagerState(
        initialPage = initialIndex.coerceIn(0, images.lastIndex),
    ) { images.size }
    val index = pagerState.currentPage
    val attachment = images[index]
    val scope = rememberCoroutineScope()

    var pendingSave by remember { mutableStateOf<ImageAttachment?>(null) }

    // CreateDocument rather than writing a path ourselves: the app holds no
    // storage permission, so the picker returning a Uri is the only way to put a
    // file somewhere the user can actually find it. The suggested name is the
    // sender's filename (or a sniffed fallback), which is what carries the extension.
    val saveLauncher = rememberLauncherForActivityResult(
        ActivityResultContracts.CreateDocument(SAVE_IMAGE_MIME),
    ) { destination ->
        val target = pendingSave
        pendingSave = null
        if (destination != null && target != null) {
            onSave(target, destination)
        }
    }

    // Reset per attachment, so paging to the next photo does not inherit the
    // previous one's zoom.
    var scale by remember(attachment.id) { mutableFloatStateOf(1f) }
    var offset by remember(attachment.id) { mutableStateOf(Offset.Zero) }
    var boxSize by remember { mutableStateOf(IntSize.Zero) }
    var decodedSize by remember(attachment.id) { mutableStateOf(IntSize.Zero) }

    // Pan has to be clamped against the *displayed* image rect, not the
    // container: with ContentScale.Fit a portrait photo on a landscape screen is
    // letterboxed, and clamping to the container would let it be dragged into
    // the empty bars.
    fun clamp(raw: Offset, atScale: Float): Offset {
        if (boxSize == IntSize.Zero) return Offset.Zero
        val boxW = boxSize.width.toFloat()
        val boxH = boxSize.height.toFloat()
        val aspect = when {
            attachment.width > 0 && attachment.height > 0 ->
                attachment.width.toFloat() / attachment.height.toFloat()
            decodedSize.width > 0 && decodedSize.height > 0 ->
                decodedSize.width.toFloat() / decodedSize.height.toFloat()
            else -> boxW / boxH
        }
        val fitted = if (aspect > boxW / boxH) boxW to boxW / aspect else boxH * aspect to boxH
        val maxX = max(0f, (fitted.first * atScale - boxW) / 2f)
        val maxY = max(0f, (fitted.second * atScale - boxH) / 2f)
        return Offset(raw.x.coerceIn(-maxX, maxX), raw.y.coerceIn(-maxY, maxY))
    }

    val transformState = rememberTransformableState { centroid, zoomChange, panChange, _ ->
        val next = (scale * zoomChange).coerceIn(1f, MAX_VIEWER_ZOOM)
        // Zoom about the point between the fingers, so it stays under them, the
        // same way a double tap keeps the tapped point in place. A transformation
        // that names no centroid zooms about the centre.
        val centre = Offset(boxSize.width / 2f, boxSize.height / 2f)
        val pinch = if (centroid.isSpecified) centroid - centre else Offset.Zero
        val ratio = next / scale
        val zoomed = pinch * (1f - ratio) + offset * ratio
        scale = next
        // At 1x the clamp collapses to zero, so panning an unzoomed photo does
        // nothing rather than sliding it around the screen.
        offset = clamp(zoomed + panChange, next)
    }

    Dialog(onDismissRequest = onDismiss, properties = DialogProperties(usePlatformDefaultWidth = false)) {
        Box(
            Modifier
                .fillMaxSize()
                .background(MaterialTheme.colorScheme.scrim)
                .onSizeChanged { boxSize = it },
        ) {
            HorizontalPager(
                state = pagerState,
                modifier = Modifier.fillMaxSize(),
                // A zoomed photo pans instead of paging - otherwise the drag
                // that moves the image around would also flick to the next one.
                // Zooming back out (or double-tapping) re-enables the swipe.
                userScrollEnabled = scale == 1f,
            ) { page ->
                val pageAttachment = images[page]

                // Decoded larger than the inline bubble version: zooming into a
                // 1024px decode just magnifies the resampling. Per page rather
                // than per dialog, so the neighbour the pager composes during a
                // drag is already decoded when it lands.
                val bitmap by produceState<ImageBitmap?>(null, pageAttachment.id) {
                    value = EngineHolder.client
                        ?.let { ImageCache.load(it, pageAttachment.id, VIEWER_MAX_DIMENSION) }
                        ?.asImageBitmap()
                }

                LaunchedEffect(bitmap, page, index) {
                    val loaded = bitmap
                    if (page == index && loaded != null) {
                        decodedSize = IntSize(loaded.width, loaded.height)
                    }
                }

                Box(
                    Modifier
                        .fillMaxSize()
                        .transformable(
                            state = transformState,
                            // Refusing the pan at 1x is what lets the drag reach
                            // the pager: this Box is a descendant, so without it
                            // the transform would consume every horizontal drag
                            // and the swipe would never page.
                            canPan = { scale > 1f },
                        )
                        .pointerInput(pageAttachment.id) {
                            detectTapGestures(
                                // Tapping a zoomed photo zooms out rather than
                                // closing: dismissing on the same gesture that
                                // pans is too easy to trigger by accident.
                                onTap = {
                                    if (scale > 1f) {
                                        scale = 1f
                                        offset = Offset.Zero
                                    } else {
                                        onDismiss()
                                    }
                                },
                                onDoubleTap = { tap ->
                                    if (scale > 1f) {
                                        scale = 1f
                                        offset = Offset.Zero
                                    } else {
                                        scale = DOUBLE_TAP_ZOOM
                                        // Keep the tapped point under the finger
                                        // by shifting the centre toward it.
                                        val dx = (boxSize.width / 2f - tap.x) * (DOUBLE_TAP_ZOOM - 1f)
                                        val dy = (boxSize.height / 2f - tap.y) * (DOUBLE_TAP_ZOOM - 1f)
                                        offset = clamp(Offset(dx, dy), DOUBLE_TAP_ZOOM)
                                    }
                                },
                            )
                        },
                ) {
                    bitmap?.let {
                        Image(
                            bitmap = it,
                            contentDescription = stringResource(
                                R.string.conv_photo_count,
                                page + 1,
                                images.size,
                            ),
                            contentScale = ContentScale.Fit,
                            modifier = Modifier
                                .fillMaxSize()
                                .padding(16.dp)
                                .graphicsLayer {
                                    // The zoom belongs to the page the user is
                                    // on. Neighbours the pager has composed for
                                    // the drag stay unscaled.
                                    if (page == index) {
                                        scaleX = scale
                                        scaleY = scale
                                        translationX = offset.x
                                        translationY = offset.y
                                    }
                                },
                        )
                    }
                }
            }
            Row(
                modifier = Modifier
                    .align(Alignment.TopEnd)
                    .padding(8.dp),
            ) {
                IconButton(onClick = {
                    // Remembered across the picker round trip: the callback has
                    // no way to know which image was on screen when it launched.
                    val target = attachment
                    pendingSave = target
                    val explicit = target.name.trim()
                    if (explicit.isNotEmpty()) {
                        saveLauncher.launch(explicit)
                    } else {
                        scope.launch {
                            val ext = detectImageExtension(context.applicationContext, target.id)
                            saveLauncher.launch("bounce-image-${target.id.take(8)}.$ext")
                        }
                    }
                }) {
                    Icon(
                        imageVector = Icons.Outlined.SaveAlt,
                        contentDescription = stringResource(R.string.conv_save_attachment),
                        tint = MaterialTheme.colorScheme.inverseOnSurface,
                    )
                }
                IconButton(onClick = onDismiss) {
                    Icon(
                        imageVector = Icons.Filled.Close,
                        contentDescription = stringResource(R.string.conv_back),
                        tint = MaterialTheme.colorScheme.inverseOnSurface,
                    )
                }
            }
            if (images.size > 1) {
                Row(
                    modifier = Modifier
                        .align(Alignment.BottomCenter)
                        .padding(24.dp),
                    horizontalArrangement = Arrangement.spacedBy(16.dp),
                ) {
                    // The buttons keep wrapping around the ends, which a swipe
                    // deliberately does not - a drag that stops at the last
                    // photo reads as the end of the set, but a tap on ">" is an
                    // explicit request to keep going.
                    TextButton(onClick = {
                        scope.launch {
                            pagerState.animateScrollToPage((index - 1 + images.size) % images.size)
                        }
                    }) {
                        Text("<", color = MaterialTheme.colorScheme.inverseOnSurface)
                    }
                    Text(
                        text = stringResource(R.string.conv_photo_count, index + 1, images.size),
                        color = MaterialTheme.colorScheme.inverseOnSurface,
                        style = MaterialTheme.typography.labelMedium,
                    )
                    TextButton(onClick = {
                        scope.launch {
                            pagerState.animateScrollToPage((index + 1) % images.size)
                        }
                    }) {
                        Text(">", color = MaterialTheme.colorScheme.inverseOnSurface)
                    }
                }
            }
        }
    }
}

/**
 * Streams an engine-held or content-URI file to a user-selected [destination] Uri.
 */
suspend fun exportEngineFile(
    context: Context,
    client: EngineClient,
    fileId: String,
    destination: Uri,
): Boolean {
    val source = client.fileSource(fileId)
    return withContext(Dispatchers.IO) {
        runCatching {
            if (source.isNullOrEmpty()) {
                Log.w(TAG, "no on-disk path for file $fileId")
                return@runCatching false
            }
            val resolver = context.applicationContext.contentResolver
            resolver.openOutputStream(destination)?.use { out ->
                val input = resolver.openInputStream(Uri.parse(source))
                    ?: throw FileNotFoundException("the provider returned no stream")
                input.use { it.copyTo(out) }
                true
            } == true
        }.getOrElse {
            Log.w(TAG, "could not export file $fileId", it)
            false
        }
    }
}

private suspend fun detectImageExtension(context: Context, fileId: String): String {
    val client = EngineHolder.client ?: return "jpg"
    val source = runCatching { client.fileSource(fileId) }.getOrNull() ?: return "jpg"
    return withContext(Dispatchers.IO) {
        runCatching {
            val header = ByteArray(12)
            val count = context.contentResolver.openInputStream(Uri.parse(source))?.use {
                it.read(header)
            } ?: 0
            when {
                count >= 4 &&
                    header[0] == 0x89.toByte() &&
                    header[1] == 0x50.toByte() &&
                    header[2] == 0x4E.toByte() &&
                    header[3] == 0x47.toByte() -> "png"
                count >= 3 &&
                    header[0] == 0xFF.toByte() &&
                    header[1] == 0xD8.toByte() &&
                    header[2] == 0xFF.toByte() -> "jpg"
                count >= 4 &&
                    header[0] == 'G'.code.toByte() &&
                    header[1] == 'I'.code.toByte() &&
                    header[2] == 'F'.code.toByte() &&
                    header[3] == '8'.code.toByte() -> "gif"
                count >= 12 &&
                    header[0] == 'R'.code.toByte() &&
                    header[1] == 'I'.code.toByte() &&
                    header[2] == 'F'.code.toByte() &&
                    header[3] == 'F'.code.toByte() &&
                    header[8] == 'W'.code.toByte() &&
                    header[9] == 'E'.code.toByte() &&
                    header[10] == 'B'.code.toByte() &&
                    header[11] == 'P'.code.toByte() -> "webp"
                else -> "jpg"
            }
        }.getOrDefault("jpg")
    }
}

private const val TAG = "ImageViewerDialog"

/**
 * A wildcard subtype so one launcher covers jpeg/png/webp/gif. The real type is
 * carried by the extension on the suggested filename, which every document
 * provider honours; pinning a concrete type here would mean re-registering the
 * launcher every time the user pages to an image of a different format.
 */
private const val SAVE_IMAGE_MIME = "image/*"

/**
 * Full-screen decode ceiling. Bounce embeds attachments up to 20 MiB, and a
 * 2560px long edge is ~20 MB of ARGB - enough detail to be worth zooming into,
 * and still something the LruCache (1/8 of heap) can hold and evict.
 */
private const val VIEWER_MAX_DIMENSION = 2560
private const val MAX_VIEWER_ZOOM = 6f
private const val DOUBLE_TAP_ZOOM = 2.5f
