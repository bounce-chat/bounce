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

typedef struct {
    cairo_surface_t *surface;
    uint8_t *pixels;
    int width;
    int height;
} CameraSurface;

static void camera_surface_free(gpointer p) {
    CameraSurface *cs = (CameraSurface *)p;
    if (!cs) return;
    if (cs->surface) cairo_surface_destroy(cs->surface);
    g_free(cs->pixels);
    g_free(cs);
}

static void camera_draw_func(GtkDrawingArea *area, cairo_t *cr, int aw, int ah, gpointer data) {
    (void)data;
    cairo_set_source_rgb(cr, 0.0, 0.0, 0.0);
    cairo_paint(cr);
    CameraSurface *cs = g_object_get_data(G_OBJECT(area), "cam-surface");
    if (!cs || !cs->surface || cs->width <= 0 || cs->height <= 0) return;

    double sx = (double)aw / (double)cs->width;
    double sy = (double)ah / (double)cs->height;
    double scale = sx < sy ? sx : sy;
    double dx = ((double)aw - (double)cs->width * scale) * 0.5;
    double dy = ((double)ah - (double)cs->height * scale) * 0.5;

    cairo_save(cr);
    cairo_translate(cr, dx, dy);
    cairo_scale(cr, scale, scale);
    cairo_set_source_surface(cr, cs->surface, 0.0, 0.0);
    cairo_pattern_set_filter(cairo_get_source(cr), CAIRO_FILTER_BILINEAR);
    cairo_paint(cr);
    cairo_restore(cr);
}

static gboolean camera_apply_frame_idle(gpointer data) {
    CameraFrameMsg *msg = (CameraFrameMsg *)data;
    if (g_bounce.cam_picture && GTK_IS_DRAWING_AREA(g_bounce.cam_picture) && msg->rgb) {
        int w = msg->width;
        int h = msg->height;
        int dst_stride = cairo_format_stride_for_width(CAIRO_FORMAT_RGB24, w);
        uint8_t *pixels = g_malloc((gsize)dst_stride * (gsize)h);
        for (int y = 0; y < h; y++) {
            const uint8_t *src = msg->rgb + (gsize)y * (gsize)msg->stride;
            uint32_t *dst = (uint32_t *)(pixels + (gsize)y * (gsize)dst_stride);
            for (int x = 0; x < w; x++) {
                dst[x] = ((uint32_t)src[0] << 16) | ((uint32_t)src[1] << 8) | (uint32_t)src[2];
                src += 3;
            }
        }
        CameraSurface *cs = g_new0(CameraSurface, 1);
        cs->pixels = pixels;
        cs->width = w;
        cs->height = h;
        cs->surface = cairo_image_surface_create_for_data(pixels, CAIRO_FORMAT_RGB24, w, h, dst_stride);
        g_object_set_data_full(G_OBJECT(g_bounce.cam_picture), "cam-surface", cs, camera_surface_free);
        gtk_widget_queue_draw(g_bounce.cam_picture);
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
        "%s ! videoconvert ! videoscale add-borders=true ! "
        "video/x-raw,format=RGB,pixel-aspect-ratio=1/1,width=[320,1280],height=[240,720] ! "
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

    GtkWidget *pic = gtk_drawing_area_new();
    gtk_drawing_area_set_content_width(GTK_DRAWING_AREA(pic), 360);
    gtk_drawing_area_set_content_height(GTK_DRAWING_AREA(pic), 240);
    gtk_drawing_area_set_draw_func(GTK_DRAWING_AREA(pic), camera_draw_func, NULL, NULL);
    gtk_widget_set_overflow(pic, GTK_OVERFLOW_HIDDEN);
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
