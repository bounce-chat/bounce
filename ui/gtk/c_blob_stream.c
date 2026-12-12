//go:build (linux && !android) || freebsd || openbsd

#include "c_ui.h"
#include "_cgo_export.h"
#include <gst/app/gstappsink.h>
#include <gst/video/video.h>
#include <string.h>

// BounceBlobStream implements GInputStream + GSeekable over Go's chat.FileReader
// so GtkMediaFile / GtkVideo streams encrypted blobs directly from memory without
// ever writing plaintext temp files to disk (BNC-64).

#define BOUNCE_TYPE_BLOB_STREAM (bounce_blob_stream_get_type())
G_DECLARE_FINAL_TYPE(BounceBlobStream, bounce_blob_stream, BOUNCE, BLOB_STREAM, GInputStream)

struct _BounceBlobStream {
    GInputStream parent_instance;
    uint64_t handle;
    int64_t size;
    int64_t pos;
    gboolean closed;
};

static void bounce_blob_stream_seekable_iface_init(GSeekableIface *iface);

G_DEFINE_TYPE_WITH_CODE(
    BounceBlobStream,
    bounce_blob_stream,
    G_TYPE_INPUT_STREAM,
    G_IMPLEMENT_INTERFACE(G_TYPE_SEEKABLE, bounce_blob_stream_seekable_iface_init)
)

static gssize bounce_blob_stream_read(GInputStream *stream, void *buffer, gsize count,
                                      GCancellable *cancellable, GError **error) {
    BounceBlobStream *self = BOUNCE_BLOB_STREAM(stream);
    if (g_cancellable_set_error_if_cancelled(cancellable, error)) {
        return -1;
    }
    if (self->closed || self->handle == 0) {
        return 0;
    }
    if (count == 0) {
        return 0;
    }
    int64_t n = goBounceBlobRead(self->handle, buffer, (int)count);
    if (n < 0) {
        g_set_error(error, G_IO_ERROR, G_IO_ERROR_FAILED, "failed to read encrypted blob");
        return -1;
    }
    self->pos += n;
    return (gssize)n;
}

static gboolean bounce_blob_stream_close(GInputStream *stream, GCancellable *cancellable, GError **error) {
    (void)cancellable;
    (void)error;
    BounceBlobStream *self = BOUNCE_BLOB_STREAM(stream);
    if (!self->closed && self->handle != 0) {
        goBounceBlobClose(self->handle);
        self->handle = 0;
        self->closed = TRUE;
    }
    return TRUE;
}

static void bounce_blob_stream_finalize(GObject *obj) {
    BounceBlobStream *self = BOUNCE_BLOB_STREAM(obj);
    if (!self->closed && self->handle != 0) {
        goBounceBlobClose(self->handle);
        self->handle = 0;
        self->closed = TRUE;
    }
    G_OBJECT_CLASS(bounce_blob_stream_parent_class)->finalize(obj);
}

static goffset bounce_blob_stream_tell(GSeekable *seekable) {
    BounceBlobStream *self = BOUNCE_BLOB_STREAM(seekable);
    return (goffset)self->pos;
}

static gboolean bounce_blob_stream_can_seek(GSeekable *seekable) {
    (void)seekable;
    return TRUE;
}

static gboolean bounce_blob_stream_seek(GSeekable *seekable, goffset offset, GSeekType type,
                                        GCancellable *cancellable, GError **error) {
    BounceBlobStream *self = BOUNCE_BLOB_STREAM(seekable);
    if (g_cancellable_set_error_if_cancelled(cancellable, error)) {
        return FALSE;
    }
    if (self->closed || self->handle == 0) {
        g_set_error(error, G_IO_ERROR, G_IO_ERROR_CLOSED, "blob stream is closed");
        return FALSE;
    }
    int whence = 0; // io.SeekStart
    if (type == G_SEEK_CUR) whence = 1;
    else if (type == G_SEEK_END) whence = 2;

    int64_t new_pos = goBounceBlobSeek(self->handle, (int64_t)offset, whence);
    if (new_pos < 0) {
        g_set_error(error, G_IO_ERROR, G_IO_ERROR_INVALID_ARGUMENT, "blob seek failed");
        return FALSE;
    }
    self->pos = new_pos;
    return TRUE;
}

static gboolean bounce_blob_stream_can_truncate(GSeekable *seekable) {
    (void)seekable;
    return FALSE;
}

static gboolean bounce_blob_stream_truncate(GSeekable *seekable, goffset offset,
                                            GCancellable *cancellable, GError **error) {
    (void)seekable;
    (void)offset;
    (void)cancellable;
    g_set_error(error, G_IO_ERROR, G_IO_ERROR_NOT_SUPPORTED, "read-only blob stream");
    return FALSE;
}

static void bounce_blob_stream_seekable_iface_init(GSeekableIface *iface) {
    iface->tell = bounce_blob_stream_tell;
    iface->can_seek = bounce_blob_stream_can_seek;
    iface->seek = bounce_blob_stream_seek;
    iface->can_truncate = bounce_blob_stream_can_truncate;
    iface->truncate_fn = bounce_blob_stream_truncate;
}

static void bounce_blob_stream_class_init(BounceBlobStreamClass *klass) {
    GObjectClass *obj_class = G_OBJECT_CLASS(klass);
    obj_class->finalize = bounce_blob_stream_finalize;

    GInputStreamClass *stream_class = G_INPUT_STREAM_CLASS(klass);
    stream_class->read_fn = bounce_blob_stream_read;
    stream_class->close_fn = bounce_blob_stream_close;
}

static void bounce_blob_stream_init(BounceBlobStream *self) {
    self->handle = 0;
    self->size = 0;
    self->pos = 0;
    self->closed = FALSE;
}

GInputStream *bounce_blob_stream_new(uint64_t reader_handle, int64_t file_size) {
    BounceBlobStream *self = g_object_new(BOUNCE_TYPE_BLOB_STREAM, NULL);
    self->handle = reader_handle;
    self->size = file_size;
    return G_INPUT_STREAM(self);
}

void bounce_g_free(void *p) {
    g_free(p);
}

typedef struct {
    GstElement *target;
    gboolean linked;
} VideoThumbPadCtx;

static void on_thumb_pad_added(GstElement *dec, GstPad *pad, gpointer data) {
    (void)dec;
    VideoThumbPadCtx *ctx = (VideoThumbPadCtx *)data;
    if (!ctx || ctx->linked || !ctx->target) return;

    GstCaps *caps = gst_pad_get_current_caps(pad);
    if (!caps) caps = gst_pad_query_caps(pad, NULL);
    if (!caps) return;

    gboolean is_video = FALSE;
    if (gst_caps_get_size(caps) > 0) {
        const GstStructure *s = gst_caps_get_structure(caps, 0);
        const char *name = gst_structure_get_name(s);
        if (name && g_str_has_prefix(name, "video/")) {
            is_video = TRUE;
        }
    }
    gst_caps_unref(caps);
    if (!is_video) return;

    GstPad *sinkpad = gst_element_get_static_pad(ctx->target, "sink");
    if (!sinkpad) return;
    if (!gst_pad_is_linked(sinkpad)) {
        if (gst_pad_link(pad, sinkpad) == GST_PAD_LINK_OK) {
            ctx->linked = TRUE;
        }
    }
    gst_object_unref(sinkpad);
}

gboolean bounce_extract_video_thumb(uint64_t reader_handle, int64_t file_size,
                                    uint8_t **out_rgba, int *out_w, int *out_h) {
    if (!out_rgba || !out_w || !out_h) return FALSE;
    *out_rgba = NULL;
    *out_w = 0;
    *out_h = 0;

    static gsize gst_init_once = 0;
    if (g_once_init_enter(&gst_init_once)) {
        if (!gst_is_initialized()) {
            gst_init_check(NULL, NULL, NULL);
        }
        g_once_init_leave(&gst_init_once, 1);
    }

    GstElement *pipe = gst_pipeline_new("bounce-thumb");
    GstElement *src  = gst_element_factory_make("giostreamsrc", "src");
    GstElement *dec  = gst_element_factory_make("decodebin", "dec");
    GstElement *flip = gst_element_factory_make("videoflip", "flip");
    GstElement *conv = gst_element_factory_make("videoconvert", "conv");
    GstElement *sink = gst_element_factory_make("appsink", "sink");
    if (!pipe || !src || !dec || !conv || !sink) {
        if (src) gst_object_unref(src);
        if (dec) gst_object_unref(dec);
        if (flip) gst_object_unref(flip);
        if (conv) gst_object_unref(conv);
        if (sink) gst_object_unref(sink);
        if (pipe) gst_object_unref(pipe);
        return FALSE;
    }

    GInputStream *stream = bounce_blob_stream_new(reader_handle, file_size);
    g_object_set(src, "stream", stream, NULL);
    g_object_unref(stream);

    GstCaps *caps = gst_caps_from_string("video/x-raw,format=RGBA");
    g_object_set(sink,
                 "caps", caps,
                 "sync", FALSE,
                 "max-buffers", 1,
                 "drop", TRUE,
                 NULL);
    gst_caps_unref(caps);

    gst_bin_add_many(GST_BIN(pipe), src, dec, conv, sink, NULL);
    GstElement *pad_target = conv;
    if (flip) {
        gst_util_set_object_arg(G_OBJECT(flip), "video-direction", "auto");
        gst_bin_add(GST_BIN(pipe), flip);
        if (gst_element_link_many(flip, conv, sink, NULL)) {
            pad_target = flip;
        } else {
            gst_bin_remove(GST_BIN(pipe), flip);
            if (!gst_element_link(conv, sink)) {
                gst_object_unref(pipe);
                return FALSE;
            }
        }
    } else if (!gst_element_link(conv, sink)) {
        gst_object_unref(pipe);
        return FALSE;
    }

    if (!gst_element_link(src, dec)) {
        gst_object_unref(pipe);
        return FALSE;
    }

    VideoThumbPadCtx pctx = { .target = pad_target, .linked = FALSE };
    g_signal_connect(dec, "pad-added", G_CALLBACK(on_thumb_pad_added), &pctx);

    gboolean ok = FALSE;
    GstStateChangeReturn sret = gst_element_set_state(pipe, GST_STATE_PAUSED);
    if (sret != GST_STATE_CHANGE_FAILURE) {
        GstState state = GST_STATE_VOID_PENDING;
        sret = gst_element_get_state(pipe, &state, NULL, 3 * GST_SECOND);
        if (sret == GST_STATE_CHANGE_SUCCESS || sret == GST_STATE_CHANGE_NO_PREROLL) {
            gint64 dur = GST_CLOCK_TIME_NONE;
            if (gst_element_query_duration(pipe, GST_FORMAT_TIME, &dur) &&
                dur != GST_CLOCK_TIME_NONE && dur > 2 * GST_SECOND) {
                gint64 target = dur / 10;
                if (target > 1 * GST_SECOND) target = 1 * GST_SECOND;
                if (gst_element_seek_simple(pipe, GST_FORMAT_TIME,
                        GST_SEEK_FLAG_FLUSH | GST_SEEK_FLAG_KEY_UNIT, target)) {
                    gst_element_get_state(pipe, &state, NULL, 1 * GST_SECOND);
                }
            }

            GstSample *sample = gst_app_sink_try_pull_preroll(GST_APP_SINK(sink), 1 * GST_SECOND);
            if (sample) {
                GstCaps *scaps = gst_sample_get_caps(sample);
                GstBuffer *buf = gst_sample_get_buffer(sample);
                GstVideoInfo vinfo;
                if (scaps && buf && gst_video_info_from_caps(&vinfo, scaps)) {
                    int w = GST_VIDEO_INFO_WIDTH(&vinfo);
                    int h = GST_VIDEO_INFO_HEIGHT(&vinfo);
                    int stride = GST_VIDEO_INFO_PLANE_STRIDE(&vinfo, 0);
                    if (w > 0 && h > 0 && w <= 8192 && h <= 8192 &&
                        (int64_t)w * (int64_t)h <= 33554432 && stride >= w * 4) {
                        GstMapInfo map;
                        if (gst_buffer_map(buf, &map, GST_MAP_READ)) {
                            if (map.size >= (gsize)stride * (gsize)h) {
                                uint8_t *rgba = g_malloc((gsize)w * (gsize)h * 4);
                                for (int y = 0; y < h; y++) {
                                    memcpy(rgba + (gsize)y * (gsize)w * 4,
                                           map.data + (gsize)y * (gsize)stride,
                                           (gsize)w * 4);
                                }
                                *out_rgba = rgba;
                                *out_w = w;
                                *out_h = h;
                                ok = TRUE;
                            }
                            gst_buffer_unmap(buf, &map);
                        }
                    }
                }
                gst_sample_unref(sample);
            }
        }
    }

    gst_element_set_state(pipe, GST_STATE_NULL);
    gst_object_unref(pipe);
    return ok;
}
