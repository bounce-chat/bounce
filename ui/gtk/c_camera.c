//go:build (linux && !android) || freebsd || openbsd

#include "c_ui.h"
#include "_cgo_export.h"
#include <gst/app/gstappsink.h>
#include <gst/video/video.h>
#include <string.h>

typedef struct {
    uint8_t *rgb;
    int width;
    int height;
    int stride;
} CameraFrameMsg;

static gboolean camera_apply_frame_idle(gpointer data) {
    CameraFrameMsg *msg = (CameraFrameMsg *)data;
    if (g_bounce.cam_picture && GTK_IS_PICTURE(g_bounce.cam_picture) && msg->rgb) {
        gsize len = (gsize)msg->stride * (gsize)msg->height;
        g_autoptr(GBytes) bytes = g_bytes_new_take(msg->rgb, len);
        msg->rgb = NULL;
        g_autoptr(GdkTexture) tex = gdk_memory_texture_new(
            msg->width, msg->height, GDK_MEMORY_R8G8B8, bytes, (gsize)msg->stride);
        gtk_picture_set_paintable(GTK_PICTURE(g_bounce.cam_picture), GDK_PAINTABLE(tex));
    }
    g_free(msg->rgb);
    g_free(msg);
    return G_SOURCE_REMOVE;
}

static GstFlowReturn camera_on_new_sample(GstAppSink *appsink, gpointer user_data) {
    (void)user_data;
    GstSample *sample = gst_app_sink_pull_sample(appsink);
    if (!sample) return GST_FLOW_OK;

    GstCaps *caps = gst_sample_get_caps(sample);
    GstBuffer *buf = gst_sample_get_buffer(sample);
    GstVideoInfo vinfo;
    if (caps && buf && gst_video_info_from_caps(&vinfo, caps)) {
        GstMapInfo map;
        if (gst_buffer_map(buf, &map, GST_MAP_READ)) {
            int w = GST_VIDEO_INFO_WIDTH(&vinfo);
            int h = GST_VIDEO_INFO_HEIGHT(&vinfo);
            int stride = GST_VIDEO_INFO_PLANE_STRIDE(&vinfo, 0);
            if (w > 0 && h > 0 && stride >= w * 3 && map.size >= (gsize)stride * (gsize)h) {
                // Send preview frame to GTK main thread
                CameraFrameMsg *msg = g_new0(CameraFrameMsg, 1);
                msg->width = w;
                msg->height = h;
                msg->stride = stride;
                msg->rgb = g_malloc((gsize)stride * (gsize)h);
                memcpy(msg->rgb, map.data, (gsize)stride * (gsize)h);
                g_idle_add(camera_apply_frame_idle, msg);

                // Throttle QR decode to ~4 fps on Go side
                guint64 now_ms = (guint64)(g_get_monotonic_time() / 1000);
                if (!g_bounce.cam_qr_claimed && now_ms - g_bounce.cam_last_qr_ms >= 250) {
                    g_bounce.cam_last_qr_ms = now_ms;
                    // Pack tightly as w*3 for Go decoder
                    uint8_t *packed = g_malloc((gsize)w * (gsize)h * 3);
                    for (int y = 0; y < h; y++) {
                        memcpy(packed + (gsize)y * w * 3, map.data + (gsize)y * stride, (gsize)w * 3);
                    }
                    int target = (int)g_bounce.cam_target;
                    goBounceCameraQRFrame(target, packed, w, h);
                    g_free(packed);
                }
            }
            gst_buffer_unmap(buf, &map);
        }
    }
    gst_sample_unref(sample);
    return GST_FLOW_OK;
}

static gboolean camera_try_pipeline(const char *src_elem) {
    if (!gst_element_factory_find(src_elem)) {
        return FALSE;
    }
    g_autofree char *desc = g_strdup_printf(
        "%s ! videoconvert ! videoscale ! video/x-raw,format=RGB,width=480,height=360 ! "
        "appsink name=sink emit-signals=true max-buffers=1 drop=true sync=false",
        src_elem);
    g_autoptr(GError) err = NULL;
    GstElement *pipe = gst_parse_launch(desc, &err);
    if (!pipe || err) {
        if (pipe) gst_object_unref(pipe);
        return FALSE;
    }
    GstElement *sink = gst_bin_get_by_name(GST_BIN(pipe), "sink");
    if (!sink) {
        gst_object_unref(pipe);
        return FALSE;
    }
    GstAppSinkCallbacks cbs = {0};
    cbs.new_sample = camera_on_new_sample;
    gst_app_sink_set_callbacks(GST_APP_SINK(sink), &cbs, NULL, NULL);
    gst_object_unref(sink);

    GstStateChangeReturn ret = gst_element_set_state(pipe, GST_STATE_PLAYING);
    if (ret == GST_STATE_CHANGE_FAILURE) {
        gst_element_set_state(pipe, GST_STATE_NULL);
        gst_object_unref(pipe);
        return FALSE;
    }
    // Check briefly if it fails immediately (e.g. no /dev/video0)
    GstState state = GST_STATE_VOID_PENDING;
    ret = gst_element_get_state(pipe, &state, NULL, 300 * GST_MSECOND);
    if (ret == GST_STATE_CHANGE_FAILURE) {
        gst_element_set_state(pipe, GST_STATE_NULL);
        gst_object_unref(pipe);
        return FALSE;
    }

    g_bounce.cam_pipeline = pipe;
    return TRUE;
}

void bounce_camera_stop(void) {
    if (g_bounce.cam_pipeline) {
        GstElement *pipe = (GstElement *)g_bounce.cam_pipeline;
        g_bounce.cam_pipeline = NULL;
        gst_element_set_state(pipe, GST_STATE_NULL);
        gst_object_unref(pipe);
    }
    g_bounce.cam_target = BOUNCE_CAM_NONE;
    g_bounce.cam_picture = NULL;
    g_bounce.cam_status_label = NULL;
    g_bounce.cam_qr_claimed = FALSE;
}

static void camera_widget_destroy(GtkWidget *w, gpointer data) {
    (void)w;
    (void)data;
    bounce_camera_stop();
}

GtkWidget *bounce_camera_widget_new(BounceCameraTarget target, const char *point_hint,
                                    const char *unavail_text) {
    bounce_camera_stop();

    GtkWidget *frame = gtk_box_new(GTK_ORIENTATION_VERTICAL, 6);
    gtk_widget_add_css_class(frame, "bounce-camera-box");
    gtk_widget_set_halign(frame, GTK_ALIGN_CENTER);

    GtkWidget *pic = gtk_picture_new();
    gtk_widget_set_size_request(pic, 320, 220);
    gtk_picture_set_content_fit(GTK_PICTURE(pic), GTK_CONTENT_FIT_COVER);
    gtk_widget_add_css_class(pic, "bounce-camera-preview");

    GtkWidget *hint = gtk_label_new(point_hint ? point_hint : "");
    gtk_widget_add_css_class(hint, "dim-label");
    gtk_widget_add_css_class(hint, "caption");
    gtk_label_set_wrap(GTK_LABEL(hint), TRUE);
    gtk_label_set_justify(GTK_LABEL(hint), GTK_JUSTIFY_CENTER);

    g_bounce.cam_target = target;
    g_bounce.cam_picture = pic;
    g_bounce.cam_status_label = hint;
    g_bounce.cam_qr_claimed = FALSE;
    g_bounce.cam_last_qr_ms = 0;

    gboolean started = camera_try_pipeline("v4l2src");
    if (!started) {
        started = camera_try_pipeline("pipewiresrc");
    }

    if (started) {
        gtk_box_append(GTK_BOX(frame), pic);
        gtk_box_append(GTK_BOX(frame), hint);
        bounce_a11y_set_label(pic, point_hint ? point_hint : "Camera");
        g_signal_connect(frame, "destroy", G_CALLBACK(camera_widget_destroy), NULL);
    } else {
        g_bounce.cam_picture = NULL;
        g_object_ref_sink(pic);
        g_object_unref(pic);
        gtk_label_set_text(GTK_LABEL(hint), unavail_text ? unavail_text : "");
        gtk_box_append(GTK_BOX(frame), hint);
    }

    return frame;
}
