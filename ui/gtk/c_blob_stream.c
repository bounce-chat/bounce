//go:build (linux && !android) || freebsd || openbsd

#include "c_ui.h"
#include "_cgo_export.h"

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
