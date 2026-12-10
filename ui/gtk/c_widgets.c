//go:build (linux && !android) || freebsd || openbsd

#include "c_ui.h"
#include "_cgo_export.h"
#include <math.h>
#include <string.h>

void bounce_a11y_set_label(GtkWidget *w, const char *label) {
    if (!w || !label) return;
    gtk_accessible_update_property(GTK_ACCESSIBLE(w),
                                   GTK_ACCESSIBLE_PROPERTY_LABEL, label,
                                   -1);
}

void bounce_a11y_set_description(GtkWidget *w, const char *desc) {
    if (!w || !desc) return;
    gtk_accessible_update_property(GTK_ACCESSIBLE(w),
                                   GTK_ACCESSIBLE_PROPERTY_DESCRIPTION, desc,
                                   -1);
}

void bounce_a11y_link_label_desc(GtkWidget *target, GtkWidget *label_w, GtkWidget *desc_w) {
    if (!target) return;
    if (label_w) {
        gtk_accessible_update_relation(GTK_ACCESSIBLE(target),
                                       GTK_ACCESSIBLE_RELATION_LABELLED_BY, label_w, NULL,
                                       -1);
    }
    if (desc_w) {
        gtk_accessible_update_relation(GTK_ACCESSIBLE(target),
                                       GTK_ACCESSIBLE_RELATION_DESCRIBED_BY, desc_w, NULL,
                                       -1);
    }
}

void bounce_a11y_announce(GtkWidget *w, const char *text, gboolean high_priority) {
    if (!w || !text || !text[0]) return;
    GtkAccessibleAnnouncementPriority prio = high_priority
        ? GTK_ACCESSIBLE_ANNOUNCEMENT_PRIORITY_HIGH
        : GTK_ACCESSIBLE_ANNOUNCEMENT_PRIORITY_MEDIUM;
    gtk_accessible_announce(GTK_ACCESSIBLE(w), text, prio);
}

GdkTexture *bounce_texture_from_bytes(const uint8_t *data, int len) {
    if (!data || len <= 0) return NULL;
    // Enforce SA2-02 image dimension bounds before handing bytes to native loaders.
    if (goBounceCheckImageBounds((void *)data, len) < 0) {
        return NULL;
    }
    g_autoptr(GBytes) bytes = g_bytes_new(data, (gsize)len);
    g_autoptr(GError) err = NULL;
    GdkTexture *tex = gdk_texture_new_from_bytes(bytes, &err);
    if (tex) return tex;

    // Fallback to Go's bounded decoder (handles WebP/GIF/JPEG/PNG even without OS pixbuf/glycin loaders).
    int w = 0, h = 0;
    void *rgba = goBounceDecodeImageRGBA((void *)data, len, &w, &h);
    if (!rgba || w <= 0 || h <= 0) {
        free(rgba);
        return NULL;
    }
    gsize size = (gsize)w * (gsize)h * 4;
    g_autoptr(GBytes) pix = g_bytes_new_with_free_func(rgba, size, free, rgba);
    return gdk_memory_texture_new(w, h, GDK_MEMORY_R8G8B8A8_PREMULTIPLIED, pix, (gsize)w * 4);
}

GdkTexture *bounce_texture_from_rgba(const uint8_t *rgba, int width, int height) {
    if (!rgba || width <= 0 || height <= 0) return NULL;
    gsize size = (gsize)width * (gsize)height * 4;
    g_autoptr(GBytes) bytes = g_bytes_new(rgba, size);
    return gdk_memory_texture_new(width, height, GDK_MEMORY_R8G8B8A8, bytes, (gsize)width * 4);
}

static gboolean bounce_is_dark_surface(void) {
    if (g_bounce.window) {
        GdkRGBA fg;
        gtk_widget_get_color(g_bounce.window, &fg);
        double lum = 0.2126 * fg.red + 0.7152 * fg.green + 0.0722 * fg.blue;
        return lum > 0.5;
    }
    return g_bounce.dark_theme;
}

GtkWidget *bounce_logo_widget(int width, int height) {
    int len = 0;
    void *raw = goBounceAssetLogo(bounce_is_dark_surface() ? 1 : 0, &len);
    GtkWidget *pic = gtk_picture_new();
    gtk_widget_set_size_request(pic, width, height);
    gtk_picture_set_content_fit(GTK_PICTURE(pic), GTK_CONTENT_FIT_CONTAIN);
    if (raw && len > 0) {
        g_autoptr(GdkTexture) tex = bounce_texture_from_bytes((const uint8_t *)raw, len);
        if (tex) {
            gtk_picture_set_paintable(GTK_PICTURE(pic), GDK_PAINTABLE(tex));
        }
        free(raw);
    }
    g_autofree char *app_name = bounce_tr("app_name");
    bounce_a11y_set_label(pic, app_name);
    return pic;
}

GtkWidget *bounce_app_icon_widget(int size) {
    int len = 0;
    void *raw = goBounceAssetAppIcon(&len);
    GtkWidget *img = gtk_image_new();
    gtk_image_set_pixel_size(GTK_IMAGE(img), size);
    if (raw && len > 0) {
        g_autoptr(GdkTexture) tex = bounce_texture_from_bytes((const uint8_t *)raw, len);
        if (tex) {
            gtk_image_set_from_paintable(GTK_IMAGE(img), GDK_PAINTABLE(tex));
        }
        free(raw);
    }
    g_autofree char *app_name = bounce_tr("app_name");
    bounce_a11y_set_label(img, app_name);
    return img;
}

static GdkTexture *g_status_icon_cache[2][6] = {{0}};

static int status_icon_slot(const char *name) {
    if (!name) return -1;
    if (strcmp(name, "pending") == 0) return 0;
    if (strcmp(name, "synced") == 0) return 1;
    if (strcmp(name, "delivered") == 0) return 2;
    if (strcmp(name, "read") == 0) return 3;
    if (strcmp(name, "error") == 0) return 4;
    if (strcmp(name, "disappears") == 0) return 5;
    return -1;
}

GtkWidget *bounce_status_icon_new(const char *name, int size, const char *a11y_label) {
    int slot = status_icon_slot(name);
    int dark = bounce_is_dark_surface() ? 1 : 0;
    GdkTexture *tex = NULL;
    if (slot >= 0) {
        tex = g_status_icon_cache[dark][slot];
        if (!tex) {
            int len = 0;
            void *raw = goBounceAssetStatusIcon((char *)name, dark, &len);
            if (raw && len > 0) {
                tex = bounce_texture_from_bytes((const uint8_t *)raw, len);
                if (tex) {
                    g_status_icon_cache[dark][slot] = tex;
                }
                free(raw);
            }
        }
    }
    GtkWidget *img = tex ? gtk_image_new_from_paintable(GDK_PAINTABLE(tex)) : gtk_image_new();
    gtk_image_set_pixel_size(GTK_IMAGE(img), size);
    gtk_widget_set_valign(img, GTK_ALIGN_CENTER);
    gtk_widget_add_css_class(img, "bounce-meta");
    if (a11y_label && a11y_label[0]) {
        bounce_a11y_set_label(img, a11y_label);
        gtk_widget_set_tooltip_text(img, a11y_label);
    }
    return img;
}

static GdkTexture *g_jump_icon_tex = NULL;

GtkWidget *bounce_jump_icon_new(int size) {
    if (!g_jump_icon_tex) {
        int len = 0;
        void *raw = goBounceAssetJumpToBottom(&len);
        if (raw && len > 0) {
            g_jump_icon_tex = bounce_texture_from_bytes((const uint8_t *)raw, len);
            free(raw);
        }
    }
    GtkWidget *img = g_jump_icon_tex
        ? gtk_image_new_from_paintable(GDK_PAINTABLE(g_jump_icon_tex))
        : gtk_image_new_from_icon_name("go-bottom-symbolic");
    gtk_image_set_pixel_size(GTK_IMAGE(img), size);
    return img;
}

GtkWidget *bounce_delivery_icon_new(BounceDeliveryState state, int size, const char *label) {
    const char *name = NULL;
    switch (state) {
    case BOUNCE_DELIVERY_ON_DEVICE:     name = "pending";   break;
    case BOUNCE_DELIVERY_SYNCED:        name = "synced";    break;
    case BOUNCE_DELIVERY_DELIVERED:     name = "delivered"; break;
    case BOUNCE_DELIVERY_READ:          name = "read";      break;
    case BOUNCE_DELIVERY_UNDELIVERABLE: name = "error";     break;
    default:                            return NULL;
    }
    return bounce_status_icon_new(name, size, label);
}

static const cairo_user_data_key_t g_avatar_buf_key;

typedef struct {
    int size;
    char *initial;
    uint8_t r, g, b;
    cairo_surface_t *surface;
    gboolean online_dot;
    gboolean note_to_self;
} BounceAvatarData;

static void avatar_data_free(gpointer p) {
    BounceAvatarData *d = (BounceAvatarData *)p;
    if (!d) return;
    g_free(d->initial);
    if (d->surface) {
        cairo_surface_destroy(d->surface);
        d->surface = NULL;
    }
    g_free(d);
}

static void avatar_draw_func(GtkDrawingArea *area, cairo_t *cr, int width, int height, gpointer user_data) {
    (void)area;
    BounceAvatarData *d = (BounceAvatarData *)user_data;
    double cx = width / 2.0;
    double cy = height / 2.0;
    double radius = (width < height ? width : height) / 2.0 - 1.0;

    cairo_save(cr);
    cairo_arc(cr, cx, cy, radius, 0, 2.0 * G_PI);
    cairo_clip(cr);

    if (d->note_to_self) {
        // Dedicated Note-to-Self circular badge
        cairo_set_source_rgb(cr, 0.21, 0.52, 0.89);
        cairo_paint(cr);
        cairo_set_source_rgb(cr, 1.0, 1.0, 1.0);
        cairo_select_font_face(cr, "Sans", CAIRO_FONT_SLANT_NORMAL, CAIRO_FONT_WEIGHT_BOLD);
        cairo_set_font_size(cr, radius * 0.95);
        const char *glyph = "\xE2\x9C\x8E"; // pencil mark
        cairo_text_extents_t ext;
        cairo_text_extents(cr, glyph, &ext);
        cairo_move_to(cr, cx - ext.width / 2.0 - ext.x_bearing, cy - ext.height / 2.0 - ext.y_bearing);
        cairo_show_text(cr, glyph);
    } else if (d->surface) {
        int tw = cairo_image_surface_get_width(d->surface);
        int th = cairo_image_surface_get_height(d->surface);
        if (tw > 0 && th > 0) {
            double scale = (width / (double)tw > height / (double)th)
                ? (width / (double)tw)
                : (height / (double)th);
            double dx = (width - tw * scale) / 2.0;
            double dy = (height - th * scale) / 2.0;
            cairo_translate(cr, dx, dy);
            cairo_scale(cr, scale, scale);
            cairo_set_source_surface(cr, d->surface, 0, 0);
            cairo_pattern_set_filter(cairo_get_source(cr), CAIRO_FILTER_GOOD);
            cairo_paint(cr);
        }
    } else {
        cairo_set_source_rgb(cr, d->r / 255.0, d->g / 255.0, d->b / 255.0);
        cairo_paint(cr);
        if (d->initial && d->initial[0]) {
            cairo_set_source_rgb(cr, 1.0, 1.0, 1.0);
            cairo_select_font_face(cr, "Sans", CAIRO_FONT_SLANT_NORMAL, CAIRO_FONT_WEIGHT_BOLD);
            cairo_set_font_size(cr, radius * 0.95);
            cairo_text_extents_t ext;
            cairo_text_extents(cr, d->initial, &ext);
            cairo_move_to(cr, cx - ext.width / 2.0 - ext.x_bearing, cy - ext.height / 2.0 - ext.y_bearing);
            cairo_show_text(cr, d->initial);
        }
    }
    cairo_restore(cr);

    if (d->online_dot && !d->note_to_self) {
        double dr = radius * 0.28;
        if (dr < 4.5) dr = 4.5;
        if (dr > 12.0) dr = 12.0;
        double dot_x = cx + radius * 0.7071;
        double dot_y = cy + radius * 0.7071;
        if (dot_x + dr + 1.5 > width) dot_x = width - dr - 1.5;
        if (dot_y + dr + 1.5 > height) dot_y = height - dr - 1.5;
        // White ring
        cairo_arc(cr, dot_x, dot_y, dr + 1.5, 0, 2.0 * G_PI);
        cairo_set_source_rgb(cr, 1.0, 1.0, 1.0);
        cairo_fill(cr);
        // Green presence dot
        cairo_arc(cr, dot_x, dot_y, dr, 0, 2.0 * G_PI);
        cairo_set_source_rgb(cr, 0.18, 0.76, 0.49);
        cairo_fill(cr);
    }
}

static cairo_surface_t *avatar_surface_from_bytes(const uint8_t *img_bytes, int img_len) {
    if (!img_bytes || img_len <= 0) return NULL;
    g_autoptr(GdkTexture) tex = bounce_texture_from_bytes(img_bytes, img_len);
    if (!tex) return NULL;
    int tw = gdk_texture_get_width(tex);
    int th = gdk_texture_get_height(tex);
    int stride = cairo_format_stride_for_width(CAIRO_FORMAT_ARGB32, tw);
    if (tw <= 0 || th <= 0 || stride <= 0 || (gsize)th > G_MAXSIZE / (gsize)stride) {
        return NULL;
    }
    guchar *buf = g_malloc((gsize)stride * (gsize)th);
    gdk_texture_download(tex, buf, (gsize)stride);
    cairo_surface_t *surf = cairo_image_surface_create_for_data(
        buf, CAIRO_FORMAT_ARGB32, tw, th, stride);
    if (cairo_surface_status(surf) == CAIRO_STATUS_SUCCESS &&
        cairo_surface_set_user_data(surf, &g_avatar_buf_key, buf, g_free) == CAIRO_STATUS_SUCCESS) {
        return surf;
    }
    cairo_surface_destroy(surf);
    g_free(buf);
    return NULL;
}

GtkWidget *bounce_avatar_new(int size, const char *initial, uint8_t r, uint8_t g, uint8_t b,
                             const uint8_t *img_bytes, int img_len,
                             gboolean online_dot, gboolean note_to_self, const char *a11y_label) {
    GtkWidget *da = gtk_drawing_area_new();
    gtk_drawing_area_set_content_width(GTK_DRAWING_AREA(da), size);
    gtk_drawing_area_set_content_height(GTK_DRAWING_AREA(da), size);
    gtk_widget_set_valign(da, GTK_ALIGN_CENTER);
    gtk_widget_set_halign(da, GTK_ALIGN_CENTER);

    BounceAvatarData *d = g_new0(BounceAvatarData, 1);
    d->size = size;
    d->initial = g_strdup(initial ? initial : "?");
    d->r = r;
    d->g = g;
    d->b = b;
    d->online_dot = online_dot;
    d->note_to_self = note_to_self;
    if (!note_to_self) {
        d->surface = avatar_surface_from_bytes(img_bytes, img_len);
    }
    gtk_drawing_area_set_draw_func(GTK_DRAWING_AREA(da), avatar_draw_func, d, avatar_data_free);
    g_object_set_data(G_OBJECT(da), "bounce-avatar-data", d);
    if (a11y_label && a11y_label[0]) {
        bounce_a11y_set_label(da, a11y_label);
    }
    return da;
}

void bounce_avatar_set_initial(GtkWidget *avatar, const char *initial) {
    if (!avatar) return;
    BounceAvatarData *d = g_object_get_data(G_OBJECT(avatar), "bounce-avatar-data");
    if (!d) return;
    g_free(d->initial);
    d->initial = g_strdup(initial ? initial : "");
    gtk_widget_queue_draw(avatar);
}

void bounce_avatar_set_image(GtkWidget *avatar, const uint8_t *img_bytes, int img_len) {
    if (!avatar) return;
    BounceAvatarData *d = g_object_get_data(G_OBJECT(avatar), "bounce-avatar-data");
    if (!d) return;
    if (d->surface) {
        cairo_surface_destroy(d->surface);
        d->surface = NULL;
    }
    if (!d->note_to_self) {
        d->surface = avatar_surface_from_bytes(img_bytes, img_len);
    }
    gtk_widget_queue_draw(avatar);
}

GtkWidget *bounce_editable_avatar_button_new(GtkWidget *avatar, const char *tooltip,
                                             GCallback clicked_cb, gpointer user_data) {
    GtkWidget *ov = gtk_overlay_new();
    gtk_overlay_set_child(GTK_OVERLAY(ov), avatar);

    GtkWidget *badge = gtk_box_new(GTK_ORIENTATION_HORIZONTAL, 0);
    gtk_widget_add_css_class(badge, "bounce-avatar-edit-badge");
    gtk_widget_set_halign(badge, GTK_ALIGN_END);
    gtk_widget_set_valign(badge, GTK_ALIGN_END);
    gtk_widget_set_margin_end(badge, 8);
    gtk_widget_set_margin_bottom(badge, 8);
    gtk_widget_set_can_target(badge, FALSE);

    GtkWidget *ic = gtk_image_new_from_icon_name("document-edit-symbolic");
    gtk_image_set_pixel_size(GTK_IMAGE(ic), 18);
    gtk_widget_set_hexpand(ic, TRUE);
    gtk_widget_set_vexpand(ic, TRUE);
    gtk_widget_set_halign(ic, GTK_ALIGN_CENTER);
    gtk_widget_set_valign(ic, GTK_ALIGN_CENTER);
    gtk_box_append(GTK_BOX(badge), ic);
    gtk_overlay_add_overlay(GTK_OVERLAY(ov), badge);

    GtkWidget *btn = gtk_button_new();
    gtk_widget_add_css_class(btn, "flat");
    gtk_widget_add_css_class(btn, "bounce-avatar-btn");
    gtk_widget_set_halign(btn, GTK_ALIGN_CENTER);
    gtk_widget_set_cursor_from_name(btn, "pointer");
    gtk_button_set_child(GTK_BUTTON(btn), ov);
    if (tooltip && tooltip[0]) {
        gtk_widget_set_tooltip_text(btn, tooltip);
        bounce_a11y_set_label(btn, tooltip);
    }
    if (clicked_cb) {
        g_signal_connect(btn, "clicked", clicked_cb, user_data);
    }
    return btn;
}

void bounce_append_save_cancel_buttons(GtkWidget *row,
                                       const char *save_label, GCallback on_save, gpointer save_data,
                                       const char *cancel_label, GCallback on_cancel, gpointer cancel_data) {
    GtkWidget *sbtn = gtk_button_new_from_icon_name("object-select-symbolic");
    if (save_label && save_label[0]) {
        gtk_widget_set_tooltip_text(sbtn, save_label);
        bounce_a11y_set_label(sbtn, save_label);
    }
    if (on_save) g_signal_connect(sbtn, "clicked", on_save, save_data);
    gtk_box_append(GTK_BOX(row), sbtn);

    if (on_cancel) {
        GtkWidget *cbtn = gtk_button_new_from_icon_name("window-close-symbolic");
        if (cancel_label && cancel_label[0]) {
            gtk_widget_set_tooltip_text(cbtn, cancel_label);
            bounce_a11y_set_label(cbtn, cancel_label);
        }
        g_signal_connect(cbtn, "clicked", on_cancel, cancel_data);
        gtk_box_append(GTK_BOX(row), cbtn);
    }
}

// Test helper: replays avatar_draw_func through a Cairo recording surface (matching GTK4's
// GskCairoNode deferred replay) and reads back the center pixel's RGB/A values.
int bounce_avatar_smoke_sample_center(GtkWidget *avatar, uint8_t *out_r, uint8_t *out_g, uint8_t *out_b, uint8_t *out_a) {
    BounceAvatarData *d = g_object_get_data(G_OBJECT(avatar), "bounce-avatar-data");
    if (!d || !d->surface) return 1;
    int sz = d->size > 0 ? d->size : 32;
    cairo_rectangle_t ext = { 0, 0, (double)sz, (double)sz };
    cairo_surface_t *rec = cairo_recording_surface_create(CAIRO_CONTENT_COLOR_ALPHA, &ext);
    cairo_t *rcr = cairo_create(rec);
    avatar_draw_func(GTK_DRAWING_AREA(avatar), rcr, sz, sz, d);
    cairo_destroy(rcr);

    // Replay the recording surface onto an image surface (just like GSK does after draw_func returns)
    cairo_surface_t *img = cairo_image_surface_create(CAIRO_FORMAT_ARGB32, sz, sz);
    cairo_t *icr = cairo_create(img);
    cairo_set_source_surface(icr, rec, 0, 0);
    cairo_paint(icr);
    cairo_destroy(icr);
    cairo_surface_flush(img);

    const unsigned char *data = cairo_image_surface_get_data(img);
    int stride = cairo_image_surface_get_stride(img);
    uint32_t px = 0;
    memcpy(&px, data + (sz / 2) * stride + (sz / 2) * 4, sizeof(px));
    if (out_a) *out_a = (uint8_t)((px >> 24) & 0xFF);
    if (out_r) *out_r = (uint8_t)((px >> 16) & 0xFF);
    if (out_g) *out_g = (uint8_t)((px >> 8) & 0xFF);
    if (out_b) *out_b = (uint8_t)(px & 0xFF);

    cairo_surface_destroy(img);
    cairo_surface_destroy(rec);
    return 0;
}

typedef struct _BounceClamp {
    GtkWidget parent_instance;
    GtkWidget *child;
    int max_width;
} BounceClamp;

typedef struct _BounceClampClass {
    GtkWidgetClass parent_class;
} BounceClampClass;

G_DEFINE_TYPE(BounceClamp, bounce_clamp, GTK_TYPE_WIDGET)

static GtkSizeRequestMode bounce_clamp_get_request_mode(GtkWidget *widget) {
    (void)widget;
    return GTK_SIZE_REQUEST_HEIGHT_FOR_WIDTH;
}

static void bounce_clamp_measure(GtkWidget *widget, GtkOrientation orientation, int for_size,
                                 int *minimum, int *natural,
                                 int *minimum_baseline, int *natural_baseline) {
    BounceClamp *self = (BounceClamp *)widget;
    if (!self->child || !gtk_widget_should_layout(self->child)) {
        *minimum = 0;
        *natural = 0;
        return;
    }
    int mw = self->max_width > 0 ? self->max_width : 600;
    int cmin = 0, cnat = 0;
    gtk_widget_measure(self->child, GTK_ORIENTATION_HORIZONTAL, -1, &cmin, &cnat, NULL, NULL);
    if (orientation == GTK_ORIENTATION_HORIZONTAL) {
        *minimum = cmin;
        *natural = (cmin > mw) ? cmin : mw;
    } else {
        int alloc_w = (for_size > 0 && for_size < mw) ? for_size : mw;
        if (for_size < 0) alloc_w = (cmin > mw) ? cmin : mw;
        if (alloc_w < cmin) alloc_w = cmin;
        gtk_widget_measure(self->child, GTK_ORIENTATION_VERTICAL, alloc_w,
                           minimum, natural, minimum_baseline, natural_baseline);
    }
}

static void bounce_clamp_size_allocate(GtkWidget *widget, int width, int height, int baseline) {
    BounceClamp *self = (BounceClamp *)widget;
    if (!self->child || !gtk_widget_should_layout(self->child)) return;
    int mw = self->max_width > 0 ? self->max_width : 600;
    int cmin = 0, cnat = 0;
    gtk_widget_measure(self->child, GTK_ORIENTATION_HORIZONTAL, -1, &cmin, &cnat, NULL, NULL);
    int cw = (width > mw) ? mw : width;
    if (cw < cmin) cw = cmin;
    if (cw > width) cw = width;
    int x = (width - cw) / 2;
    if (x < 0) x = 0;
    GskTransform *tr = (x > 0) ? gsk_transform_translate(NULL, &GRAPHENE_POINT_INIT((float)x, 0.0f)) : NULL;
    gtk_widget_allocate(self->child, cw, height, baseline, tr);
}

static void bounce_clamp_dispose(GObject *obj) {
    BounceClamp *self = (BounceClamp *)obj;
    g_clear_pointer(&self->child, gtk_widget_unparent);
    G_OBJECT_CLASS(bounce_clamp_parent_class)->dispose(obj);
}

static void bounce_clamp_class_init(BounceClampClass *klass) {
    GObjectClass *oc = G_OBJECT_CLASS(klass);
    GtkWidgetClass *wc = GTK_WIDGET_CLASS(klass);
    oc->dispose = bounce_clamp_dispose;
    wc->get_request_mode = bounce_clamp_get_request_mode;
    wc->measure = bounce_clamp_measure;
    wc->size_allocate = bounce_clamp_size_allocate;
}

static void bounce_clamp_init(BounceClamp *self) {
    self->max_width = 600;
}

GtkWidget *bounce_clamped_scroll(GtkWidget *child, int max_width) {
    GtkWidget *scroll = gtk_scrolled_window_new();
    gtk_scrolled_window_set_policy(GTK_SCROLLED_WINDOW(scroll), GTK_POLICY_NEVER, GTK_POLICY_AUTOMATIC);
    gtk_widget_set_vexpand(scroll, TRUE);
    gtk_widget_set_hexpand(scroll, TRUE);

    BounceClamp *clamp = g_object_new(bounce_clamp_get_type(), NULL);
    clamp->max_width = (max_width > 0 ? max_width : 600) + 40;
    gtk_widget_set_hexpand(GTK_WIDGET(clamp), TRUE);

    gtk_widget_set_hexpand(child, TRUE);
    gtk_widget_set_margin_start(child, 20);
    gtk_widget_set_margin_end(child, 20);
    gtk_widget_set_margin_top(child, 16);
    gtk_widget_set_margin_bottom(child, 24);
    clamp->child = child;
    gtk_widget_set_parent(child, GTK_WIDGET(clamp));

    gtk_scrolled_window_set_child(GTK_SCROLLED_WINDOW(scroll), GTK_WIDGET(clamp));
    return scroll;
}

GtkWidget *bounce_section_new(const char *heading) {
    GtkWidget *box = gtk_box_new(GTK_ORIENTATION_VERTICAL, 8);
    gtk_widget_add_css_class(box, "bounce-section");
    if (heading && heading[0]) {
        GtkWidget *lbl = gtk_label_new(heading);
        gtk_label_set_xalign(GTK_LABEL(lbl), 0.0f);
        gtk_widget_add_css_class(lbl, "heading");
        gtk_widget_add_css_class(lbl, "bounce-section-heading");
        gtk_box_append(GTK_BOX(box), lbl);
    }
    return box;
}

GtkWidget *bounce_listbox_new(void) {
    GtkWidget *lb = gtk_list_box_new();
    gtk_list_box_set_selection_mode(GTK_LIST_BOX(lb), GTK_SELECTION_NONE);
    gtk_widget_add_css_class(lb, "boxed-list");
    return lb;
}

#define BOUNCE_USER_LIST_SCROLL_THRESHOLD 7

typedef struct {
    GtkWidget *lb;
    char *folded_query;
} UserListFilterCtx;

static void user_list_filter_ctx_free(gpointer p) {
    UserListFilterCtx *c = (UserListFilterCtx *)p;
    if (!c) return;
    if (c->lb) {
        gtk_list_box_set_filter_func(GTK_LIST_BOX(c->lb), NULL, NULL, NULL);
        g_object_remove_weak_pointer(G_OBJECT(c->lb), (gpointer *)&c->lb);
        c->lb = NULL;
    }
    g_free(c->folded_query);
    g_free(c);
}

static gboolean user_list_filter_func(GtkListBoxRow *row, gpointer data) {
    UserListFilterCtx *c = (UserListFilterCtx *)data;
    if (!c || !c->folded_query || !c->folded_query[0]) return TRUE;
    const char *folded = g_object_get_data(G_OBJECT(row), "filter-folded");
    if (!folded) {
        const char *raw = g_object_get_data(G_OBJECT(row), "filter-text");
        if (!raw) {
            GtkWidget *tl = g_object_get_data(G_OBJECT(row), "title-label");
            if (tl && GTK_IS_LABEL(tl)) {
                raw = gtk_label_get_text(GTK_LABEL(tl));
            }
        }
        char *computed = g_utf8_casefold(raw ? raw : "", -1);
        g_object_set_data_full(G_OBJECT(row), "filter-folded", computed, g_free);
        folded = computed;
    }
    return (folded && strstr(folded, c->folded_query) != NULL);
}

static void on_user_list_search_changed(GtkEditable *editable, gpointer data) {
    UserListFilterCtx *c = (UserListFilterCtx *)data;
    if (!c || !c->lb) return;
    const char *txt = gtk_editable_get_text(editable);
    g_free(c->folded_query);
    if (txt && txt[0]) {
        g_autofree char *trimmed = g_strstrip(g_strdup(txt));
        c->folded_query = trimmed[0] ? g_utf8_casefold(trimmed, -1) : NULL;
    } else {
        c->folded_query = NULL;
    }
    gtk_list_box_invalidate_filter(GTK_LIST_BOX(c->lb));
}

GtkWidget *bounce_user_list_wrap(GtkWidget *lb, int count, int max_height,
                                 const char *search_placeholder,
                                 GtkWidget *subview_root, const char *search_key,
                                 GtkWidget **out_search) {
    if (out_search) *out_search = NULL;
    if (count <= BOUNCE_USER_LIST_SCROLL_THRESHOLD) {
        if (max_height <= 0) {
            GtkWidget *sw = gtk_scrolled_window_new();
            gtk_scrolled_window_set_policy(GTK_SCROLLED_WINDOW(sw), GTK_POLICY_NEVER, GTK_POLICY_AUTOMATIC);
            gtk_widget_set_vexpand(sw, TRUE);
            gtk_widget_set_valign(lb, GTK_ALIGN_START);
            gtk_scrolled_window_set_child(GTK_SCROLLED_WINDOW(sw), lb);
            return sw;
        }
        return lb;
    }

    GtkWidget *wrap = gtk_box_new(GTK_ORIENTATION_VERTICAL, 8);
    if (max_height <= 0) {
        gtk_widget_set_vexpand(wrap, TRUE);
    }

    GtkWidget *search = gtk_search_entry_new();
    g_autofree char *fallback_hint = NULL;
    const char *hint = search_placeholder;
    if (!hint || !hint[0]) {
        fallback_hint = bounce_tr("threads_search");
        hint = fallback_hint;
    }
    g_object_set(search, "placeholder-text", hint, NULL);
    bounce_a11y_set_label(search, hint);
    g_object_set_data(G_OBJECT(search), "orig-text", (gpointer)"");
    if (subview_root && search_key) {
        bounce_subview_register_editable(subview_root, search_key, search, 0);
    }
    if (out_search) *out_search = search;

    UserListFilterCtx *ctx = g_new0(UserListFilterCtx, 1);
    ctx->lb = lb;
    g_object_add_weak_pointer(G_OBJECT(lb), (gpointer *)&ctx->lb);
    g_object_set_data_full(G_OBJECT(wrap), "user-filter-ctx", ctx, user_list_filter_ctx_free);
    gtk_list_box_set_filter_func(GTK_LIST_BOX(lb), user_list_filter_func, ctx, NULL);
    g_signal_connect(search, "changed", G_CALLBACK(on_user_list_search_changed), ctx);

    g_autofree char *no_res = bounce_tr("contacts_no_results");
    GtkWidget *ph = gtk_label_new(no_res);
    gtk_widget_add_css_class(ph, "dim-label");
    gtk_widget_set_margin_top(ph, 20);
    gtk_widget_set_margin_bottom(ph, 20);
    gtk_widget_set_margin_start(ph, 12);
    gtk_widget_set_margin_end(ph, 12);
    gtk_label_set_wrap(GTK_LABEL(ph), TRUE);
    gtk_label_set_justify(GTK_LABEL(ph), GTK_JUSTIFY_CENTER);
    gtk_list_box_set_placeholder(GTK_LIST_BOX(lb), ph);

    GtkWidget *sw = gtk_scrolled_window_new();
    gtk_scrolled_window_set_policy(GTK_SCROLLED_WINDOW(sw), GTK_POLICY_NEVER, GTK_POLICY_AUTOMATIC);
    gtk_widget_add_css_class(sw, "bounce-user-scroll-box");
    gtk_widget_set_overflow(sw, GTK_OVERFLOW_HIDDEN);
    if (max_height > 0) {
        gtk_scrolled_window_set_min_content_height(GTK_SCROLLED_WINDOW(sw), max_height);
        gtk_scrolled_window_set_max_content_height(GTK_SCROLLED_WINDOW(sw), max_height);
    } else {
        gtk_widget_set_vexpand(sw, TRUE);
    }
    gtk_scrolled_window_set_child(GTK_SCROLLED_WINDOW(sw), lb);

    gtk_box_append(GTK_BOX(wrap), search);
    gtk_box_append(GTK_BOX(wrap), sw);
    return wrap;
}

GtkWidget *bounce_action_row_new(const char *title, const char *subtitle, GtkWidget *trailing,
                                 gboolean activatable) {
    GtkWidget *row = gtk_list_box_row_new();
    gtk_list_box_row_set_activatable(GTK_LIST_BOX_ROW(row), activatable);
    gtk_list_box_row_set_selectable(GTK_LIST_BOX_ROW(row), FALSE);
    gtk_widget_add_css_class(row, "bounce-row");

    GtkWidget *hbox = gtk_box_new(GTK_ORIENTATION_HORIZONTAL, 12);
    gtk_widget_set_margin_start(hbox, 12);
    gtk_widget_set_margin_end(hbox, 12);
    gtk_widget_set_margin_top(hbox, 10);
    gtk_widget_set_margin_bottom(hbox, 10);

    GtkWidget *vbox = gtk_box_new(GTK_ORIENTATION_VERTICAL, 2);
    gtk_widget_set_hexpand(vbox, TRUE);
    gtk_widget_set_valign(vbox, GTK_ALIGN_CENTER);

    GtkWidget *title_lbl = gtk_label_new(title ? title : "");
    gtk_label_set_xalign(GTK_LABEL(title_lbl), 0.0f);
    gtk_label_set_wrap(GTK_LABEL(title_lbl), TRUE);
    gtk_label_set_wrap_mode(GTK_LABEL(title_lbl), PANGO_WRAP_WORD_CHAR);
    gtk_widget_add_css_class(title_lbl, "bounce-row-title");
    gtk_box_append(GTK_BOX(vbox), title_lbl);

    GtkWidget *sub_lbl = NULL;
    if (subtitle && subtitle[0]) {
        sub_lbl = gtk_label_new(subtitle);
        gtk_label_set_xalign(GTK_LABEL(sub_lbl), 0.0f);
        gtk_label_set_wrap(GTK_LABEL(sub_lbl), TRUE);
        gtk_label_set_wrap_mode(GTK_LABEL(sub_lbl), PANGO_WRAP_WORD_CHAR);
        gtk_widget_add_css_class(sub_lbl, "dim-label");
        gtk_widget_add_css_class(sub_lbl, "caption");
        gtk_box_append(GTK_BOX(vbox), sub_lbl);
    }

    gtk_box_append(GTK_BOX(hbox), vbox);
    if (trailing) {
        gtk_widget_set_valign(trailing, GTK_ALIGN_CENTER);
        gtk_box_append(GTK_BOX(hbox), trailing);
        bounce_a11y_link_label_desc(trailing, title_lbl, sub_lbl);
    }
    bounce_a11y_link_label_desc(row, title_lbl, sub_lbl);
    g_object_set_data(G_OBJECT(row), "title-label", title_lbl);
    if (sub_lbl) g_object_set_data(G_OBJECT(row), "subtitle-label", sub_lbl);

    gtk_list_box_row_set_child(GTK_LIST_BOX_ROW(row), hbox);
    return row;
}

void bounce_row_ellipsize_title(GtkWidget *row) {
    if (!row) return;
    GtkWidget *tl = g_object_get_data(G_OBJECT(row), "title-label");
    if (!tl || !GTK_IS_LABEL(tl)) return;
    gtk_label_set_wrap(GTK_LABEL(tl), FALSE);
    gtk_label_set_ellipsize(GTK_LABEL(tl), PANGO_ELLIPSIZE_END);
    gtk_widget_set_hexpand(tl, TRUE);
    const char *txt = gtk_label_get_text(GTK_LABEL(tl));
    if (txt && txt[0]) {
        gtk_widget_set_tooltip_text(tl, txt);
    }
}

GtkWidget *bounce_switch_row_new(const char *title, const char *subtitle, gboolean active,
                                 GtkWidget **out_switch) {
    GtkWidget *sw = gtk_switch_new();
    gtk_switch_set_active(GTK_SWITCH(sw), active);
    if (out_switch) *out_switch = sw;
    return bounce_action_row_new(title, subtitle, sw, FALSE);
}

GtkWidget *bounce_combo_row_new(const char *title, const char *subtitle,
                                const char **items, int count, int selected,
                                GtkWidget **out_dropdown) {
    GtkStringList *model = gtk_string_list_new(NULL);
    for (int i = 0; i < count; i++) {
        gtk_string_list_append(model, items[i] ? items[i] : "");
    }
    GtkWidget *dd = gtk_drop_down_new(G_LIST_MODEL(model), NULL);
    if (selected >= 0 && selected < count) {
        gtk_drop_down_set_selected(GTK_DROP_DOWN(dd), (guint)selected);
    }
    if (out_dropdown) *out_dropdown = dd;
    return bounce_action_row_new(title, subtitle, dd, FALSE);
}

GtkWidget *bounce_banner_new(BounceBannerSeverity sev, const char *text,
                             const char *action_label, GCallback action_cb, gpointer action_data,
                             gboolean dismissible, GCallback dismiss_cb, gpointer dismiss_data) {
    GtkWidget *box = gtk_box_new(GTK_ORIENTATION_HORIZONTAL, 10);
    gtk_widget_add_css_class(box, "bounce-banner");
    if (sev == BOUNCE_BANNER_ERROR) {
        gtk_widget_add_css_class(box, "bounce-banner-error");
    } else if (sev == BOUNCE_BANNER_WARNING) {
        gtk_widget_add_css_class(box, "bounce-banner-warning");
    } else {
        gtk_widget_add_css_class(box, "bounce-banner-info");
    }
    gtk_widget_set_margin_start(box, 0);
    gtk_widget_set_margin_end(box, 0);

    GtkWidget *lbl = gtk_label_new(text ? text : "");
    gtk_label_set_xalign(GTK_LABEL(lbl), 0.0f);
    gtk_label_set_wrap(GTK_LABEL(lbl), TRUE);
    gtk_widget_set_hexpand(lbl, TRUE);
    gtk_box_append(GTK_BOX(box), lbl);
    g_object_set_data(G_OBJECT(box), "banner-label", lbl);

    if (action_label && action_label[0] && action_cb) {
        GtkWidget *btn = gtk_button_new_with_label(action_label);
        g_signal_connect(btn, "clicked", action_cb, action_data);
        gtk_box_append(GTK_BOX(box), btn);
    }
    if (dismissible && dismiss_cb) {
        GtkWidget *close_btn = gtk_button_new_from_icon_name("window-close-symbolic");
        gtk_widget_add_css_class(close_btn, "flat");
        g_autofree char *dl = bounce_tr("action_dismiss");
        bounce_a11y_set_label(close_btn, dl);
        gtk_widget_set_tooltip_text(close_btn, dl);
        g_signal_connect(close_btn, "clicked", dismiss_cb, dismiss_data);
        gtk_box_append(GTK_BOX(box), close_btn);
    }
    return box;
}

GtkWidget *bounce_subview_header(const char *title, const char *back_label,
                                 GCallback back_cb, gpointer back_data,
                                 GtkWidget *trailing) {
    GtkWidget *bar = gtk_box_new(GTK_ORIENTATION_HORIZONTAL, 8);
    gtk_widget_add_css_class(bar, "bounce-subview-header");

    GtkWidget *back_btn = gtk_button_new_from_icon_name("go-previous-symbolic");
    gtk_widget_add_css_class(back_btn, "flat");
    if (back_label && back_label[0]) {
        bounce_a11y_set_label(back_btn, back_label);
        gtk_widget_set_tooltip_text(back_btn, back_label);
    }
    if (back_cb) {
        g_signal_connect(back_btn, "clicked", back_cb, back_data);
    }
    gtk_box_append(GTK_BOX(bar), back_btn);

    GtkWidget *lbl = gtk_label_new(title ? title : "");
    gtk_label_set_xalign(GTK_LABEL(lbl), 0.0f);
    gtk_widget_set_hexpand(lbl, TRUE);
    gtk_widget_add_css_class(lbl, "title-4");
    gtk_box_append(GTK_BOX(bar), lbl);

    if (trailing) {
        gtk_box_append(GTK_BOX(bar), trailing);
    }
    return bar;
}

static void on_modal_close_clicked(GtkButton *btn, gpointer data) {
    (void)btn;
    bounce_modal_close(GTK_WIDGET(data));
}

static void on_modal_backdrop_pressed(GtkGestureClick *gesture, int n_press,
                                      double x, double y, gpointer data) {
    (void)gesture; (void)n_press;
    GtkWidget *backdrop = GTK_WIDGET(data);
    if (GPOINTER_TO_INT(g_object_get_data(G_OBJECT(backdrop), "modal-non-dismissible"))) {
        return;
    }
    GtkWidget *card = g_object_get_data(G_OBJECT(backdrop), "modal-card");
    if (card) {
        graphene_rect_t bounds;
        if (gtk_widget_compute_bounds(card, backdrop, &bounds)) {
            graphene_point_t pt = GRAPHENE_POINT_INIT((float)x, (float)y);
            if (graphene_rect_contains_point(&bounds, &pt)) {
                return;
            }
        }
    }
    bounce_modal_close(backdrop);
}

GtkWidget *bounce_modal_new(const char *title, int width, int height, gboolean non_dismissible) {
    GtkWidget *backdrop = gtk_box_new(GTK_ORIENTATION_VERTICAL, 0);
    gtk_widget_add_css_class(backdrop, "bounce-modal-backdrop");
    gtk_widget_set_hexpand(backdrop, TRUE);
    gtk_widget_set_vexpand(backdrop, TRUE);
    gtk_widget_set_halign(backdrop, GTK_ALIGN_FILL);
    gtk_widget_set_valign(backdrop, GTK_ALIGN_FILL);
    gtk_widget_set_focusable(backdrop, TRUE);
    g_object_set_data(G_OBJECT(backdrop), "modal-non-dismissible", GINT_TO_POINTER(non_dismissible ? 1 : 0));

    GtkWidget *card = gtk_box_new(GTK_ORIENTATION_VERTICAL, 0);
    gtk_widget_add_css_class(card, "bounce-modal-card");
    gtk_widget_set_overflow(card, GTK_OVERFLOW_HIDDEN);

    gboolean fill_window = (width >= 700);
    int req_w = width > 0 ? width : 380;
    if (fill_window) {
        gtk_widget_set_halign(card, GTK_ALIGN_FILL);
        gtk_widget_set_valign(card, GTK_ALIGN_FILL);
        gtk_widget_set_hexpand(card, TRUE);
        gtk_widget_set_vexpand(card, TRUE);
        gtk_widget_set_margin_start(card, 24);
        gtk_widget_set_margin_end(card, 24);
        gtk_widget_set_margin_top(card, 24);
        gtk_widget_set_margin_bottom(card, 24);
    } else {
        gtk_widget_set_hexpand(card, TRUE);
        gtk_widget_set_margin_start(card, 20);
        gtk_widget_set_margin_end(card, 20);
        gtk_widget_set_margin_top(card, 20);
        gtk_widget_set_margin_bottom(card, 20);
        int req_h = height >= 400 ? height : -1;
        gtk_widget_set_size_request(card, -1, req_h);
    }

    if (!fill_window && title && title[0]) {
        GtkWidget *hdr = gtk_box_new(GTK_ORIENTATION_HORIZONTAL, 8);
        gtk_widget_add_css_class(hdr, "bounce-modal-header");

        GtkWidget *tl = gtk_label_new(title);
        gtk_label_set_xalign(GTK_LABEL(tl), 0.0f);
        gtk_label_set_ellipsize(GTK_LABEL(tl), PANGO_ELLIPSIZE_END);
        gtk_widget_set_hexpand(tl, TRUE);
        gtk_widget_add_css_class(tl, "heading");
        gtk_box_append(GTK_BOX(hdr), tl);

        if (!non_dismissible) {
            GtkWidget *xbtn = gtk_button_new_from_icon_name("window-close-symbolic");
            gtk_widget_add_css_class(xbtn, "flat");
            g_autofree char *cl = bounce_tr("action_close");
            bounce_a11y_set_label(xbtn, cl);
            gtk_widget_set_tooltip_text(xbtn, cl);
            g_signal_connect(xbtn, "clicked", G_CALLBACK(on_modal_close_clicked), backdrop);
            gtk_box_append(GTK_BOX(hdr), xbtn);
        }
        gtk_box_append(GTK_BOX(card), hdr);
        g_object_set_data(G_OBJECT(backdrop), "modal-title-label", tl);
        bounce_a11y_set_label(backdrop, title);
    }

    GtkWidget *body_slot = gtk_box_new(GTK_ORIENTATION_VERTICAL, 0);
    gtk_widget_set_hexpand(body_slot, TRUE);
    gtk_widget_set_vexpand(body_slot, TRUE);
    gtk_box_append(GTK_BOX(card), body_slot);
    if (fill_window) {
        gtk_box_append(GTK_BOX(backdrop), card);
    } else {
        BounceClamp *clamp = g_object_new(bounce_clamp_get_type(), NULL);
        clamp->max_width = req_w + 40;
        gtk_widget_set_hexpand(GTK_WIDGET(clamp), TRUE);
        gtk_widget_set_vexpand(GTK_WIDGET(clamp), TRUE);
        gtk_widget_set_valign(GTK_WIDGET(clamp), GTK_ALIGN_CENTER);
        clamp->child = card;
        gtk_widget_set_parent(card, GTK_WIDGET(clamp));
        gtk_box_append(GTK_BOX(backdrop), GTK_WIDGET(clamp));
    }

    g_object_set_data(G_OBJECT(backdrop), "modal-card", card);
    g_object_set_data(G_OBJECT(backdrop), "modal-body-slot", body_slot);

    GtkGesture *click = gtk_gesture_click_new();
    g_signal_connect(click, "pressed", G_CALLBACK(on_modal_backdrop_pressed), backdrop);
    gtk_widget_add_controller(backdrop, GTK_EVENT_CONTROLLER(click));

    return backdrop;
}

void bounce_modal_set_title(GtkWidget *modal, const char *title) {
    if (!modal) return;
    GtkWidget *tl = g_object_get_data(G_OBJECT(modal), "modal-title-label");
    if (tl && GTK_IS_LABEL(tl)) {
        gtk_label_set_text(GTK_LABEL(tl), title ? title : "");
    }
    bounce_a11y_set_label(modal, title ? title : "");
}

void bounce_modal_set_child(GtkWidget *modal, GtkWidget *child) {
    if (!modal || !child) return;
    GtkWidget *slot = g_object_get_data(G_OBJECT(modal), "modal-body-slot");
    if (!slot) return;
    bounce_clear_box(slot);
    gtk_box_append(GTK_BOX(slot), child);
}

void bounce_modal_present(GtkWidget *modal) {
    if (!modal || !g_bounce.modal_layer) return;
    if (!g_bounce.modal_stack) {
        g_bounce.modal_stack = g_ptr_array_new();
    }
    if (g_bounce.modal_stack->len > 0) {
        GtkWidget *prev = g_ptr_array_index(g_bounce.modal_stack, g_bounce.modal_stack->len - 1);
        gtk_widget_set_sensitive(prev, FALSE);
    } else if (g_bounce.root_stack) {
        gtk_widget_set_sensitive(g_bounce.root_stack, FALSE);
    }
    g_ptr_array_add(g_bounce.modal_stack, modal);
    gtk_overlay_add_overlay(GTK_OVERLAY(g_bounce.modal_layer), modal);
    gtk_widget_set_visible(g_bounce.modal_layer, TRUE);
    if (!gtk_widget_child_focus(modal, GTK_DIR_TAB_FORWARD)) {
        gtk_widget_grab_focus(modal);
    }
}

void bounce_modal_close(GtkWidget *modal) {
    if (!modal || !g_bounce.modal_layer || !g_bounce.modal_stack) return;
    guint idx = 0;
    if (!g_ptr_array_find(g_bounce.modal_stack, modal, &idx)) {
        return;
    }
    g_ptr_array_remove_index(g_bounce.modal_stack, idx);
    gtk_overlay_remove_overlay(GTK_OVERLAY(g_bounce.modal_layer), modal);

    if (g_bounce.modal_stack->len > 0) {
        GtkWidget *top = g_ptr_array_index(g_bounce.modal_stack, g_bounce.modal_stack->len - 1);
        gtk_widget_set_sensitive(top, TRUE);
        if (!gtk_widget_child_focus(top, GTK_DIR_TAB_FORWARD)) {
            gtk_widget_grab_focus(top);
        }
    } else {
        gtk_widget_set_visible(g_bounce.modal_layer, FALSE);
        if (g_bounce.root_stack) {
            gtk_widget_set_sensitive(g_bounce.root_stack, TRUE);
        }
    }
}

gboolean bounce_modal_handle_escape(void) {
    if (!g_bounce.modal_stack || g_bounce.modal_stack->len == 0) {
        return FALSE;
    }
    GtkWidget *top = g_ptr_array_index(g_bounce.modal_stack, g_bounce.modal_stack->len - 1);
    typedef gboolean (*BounceModalEscapeFn)(GtkWidget *modal);
    BounceModalEscapeFn custom_esc = (BounceModalEscapeFn)g_object_get_data(G_OBJECT(top), "modal-escape-cb");
    if (custom_esc && custom_esc(top)) {
        return TRUE;
    }
    if (!GPOINTER_TO_INT(g_object_get_data(G_OBJECT(top), "modal-non-dismissible"))) {
        bounce_modal_close(top);
    }
    return TRUE;
}

typedef struct {
    GtkWidget *modal;
    void (*on_confirm)(gpointer);
    gpointer user_data;
} BounceConfirmCtx;

static void on_confirm_cancel_clicked(GtkButton *btn, gpointer data) {
    (void)btn;
    bounce_modal_close(GTK_WIDGET(data));
}

static void on_confirm_ok_clicked(GtkButton *btn, gpointer data) {
    (void)btn;
    BounceConfirmCtx *ctx = (BounceConfirmCtx *)data;
    void (*cb)(gpointer) = ctx->on_confirm;
    gpointer ud = ctx->user_data;
    bounce_modal_close(ctx->modal);
    if (cb) cb(ud);
}

void bounce_show_confirm_dialog(const char *title, const char *body,
                                const char *confirm_label, const char *cancel_label,
                                gboolean destructive,
                                void (*on_confirm)(gpointer), gpointer user_data) {
    GtkWidget *modal = bounce_modal_new(title ? title : "", 400, 0, FALSE);
    BounceConfirmCtx *ctx = g_new0(BounceConfirmCtx, 1);
    ctx->modal = modal;
    ctx->on_confirm = on_confirm;
    ctx->user_data = user_data;
    g_object_set_data_full(G_OBJECT(modal), "confirm-ctx", ctx, g_free);

    GtkWidget *vbox = gtk_box_new(GTK_ORIENTATION_VERTICAL, 14);
    gtk_widget_set_margin_start(vbox, 18); gtk_widget_set_margin_end(vbox, 18);
    gtk_widget_set_margin_top(vbox, 16); gtk_widget_set_margin_bottom(vbox, 16);

    if (body && body[0]) {
        GtkWidget *bl = gtk_label_new(body);
        gtk_label_set_wrap(GTK_LABEL(bl), TRUE);
        gtk_label_set_xalign(GTK_LABEL(bl), 0.0f);
        gtk_box_append(GTK_BOX(vbox), bl);
    }

    GtkWidget *btns = gtk_box_new(GTK_ORIENTATION_HORIZONTAL, 8);
    gtk_widget_set_halign(btns, GTK_ALIGN_END);

    GtkWidget *cbtn = gtk_button_new_with_label(cancel_label ? cancel_label : "Cancel");
    g_signal_connect(cbtn, "clicked", G_CALLBACK(on_confirm_cancel_clicked), modal);
    gtk_box_append(GTK_BOX(btns), cbtn);

    GtkWidget *okbtn = gtk_button_new_with_label(confirm_label ? confirm_label : "Confirm");
    gtk_widget_add_css_class(okbtn, destructive ? "destructive-action" : "suggested-action");
    g_signal_connect(okbtn, "clicked", G_CALLBACK(on_confirm_ok_clicked), ctx);
    gtk_box_append(GTK_BOX(btns), okbtn);

    gtk_box_append(GTK_BOX(vbox), btns);
    bounce_modal_set_child(modal, vbox);
    bounce_modal_present(modal);
}

void bounce_show_info_dialog(const char *title, const char *body, const char *ok_label) {
    GtkWidget *modal = bounce_modal_new(title ? title : "", 400, 0, FALSE);
    GtkWidget *vbox = gtk_box_new(GTK_ORIENTATION_VERTICAL, 14);
    gtk_widget_set_margin_start(vbox, 18); gtk_widget_set_margin_end(vbox, 18);
    gtk_widget_set_margin_top(vbox, 16); gtk_widget_set_margin_bottom(vbox, 16);

    if (body && body[0]) {
        GtkWidget *bl = gtk_label_new(body);
        gtk_label_set_wrap(GTK_LABEL(bl), TRUE);
        gtk_label_set_xalign(GTK_LABEL(bl), 0.0f);
        gtk_box_append(GTK_BOX(vbox), bl);
    }

    GtkWidget *btns = gtk_box_new(GTK_ORIENTATION_HORIZONTAL, 8);
    gtk_widget_set_halign(btns, GTK_ALIGN_END);
    GtkWidget *okbtn = gtk_button_new_with_label(ok_label ? ok_label : "OK");
    gtk_widget_add_css_class(okbtn, "suggested-action");
    g_signal_connect(okbtn, "clicked", G_CALLBACK(on_modal_close_clicked), modal);
    gtk_box_append(GTK_BOX(btns), okbtn);

    gtk_box_append(GTK_BOX(vbox), btns);
    bounce_modal_set_child(modal, vbox);
    bounce_modal_present(modal);
}

typedef struct {
    GtkWidget *modal;
    char *tag;
    char *arg1;
    char *arg2;
} GoConfirmCtx;

static void go_confirm_ctx_free(gpointer p) {
    GoConfirmCtx *c = (GoConfirmCtx *)p;
    if (!c) return;
    g_free(c->tag);
    g_free(c->arg1);
    g_free(c->arg2);
    g_free(c);
}

static void on_go_confirm_clicked(GtkButton *btn, gpointer data) {
    (void)btn;
    GoConfirmCtx *c = (GoConfirmCtx *)data;
    if (!c) return;
    char *tag = g_strdup(c->tag);
    char *arg1 = g_strdup(c->arg1);
    char *arg2 = g_strdup(c->arg2);
    bounce_modal_close(c->modal);
    goBounceConfirmedAction(tag, arg1, arg2);
    g_free(tag);
    g_free(arg1);
    g_free(arg2);
}

void bounce_show_go_confirm(const char *title, const char *body,
                            const char *confirm_label, const char *cancel_label,
                            gboolean destructive, const char *tag, const char *arg1, const char *arg2) {
    GtkWidget *modal = bounce_modal_new(title ? title : "", 400, 0, FALSE);
    GoConfirmCtx *c = g_new0(GoConfirmCtx, 1);
    c->modal = modal;
    c->tag = g_strdup(tag ? tag : "");
    c->arg1 = g_strdup(arg1 ? arg1 : "");
    c->arg2 = g_strdup(arg2 ? arg2 : "");
    g_object_set_data_full(G_OBJECT(modal), "go-confirm-ctx", c, go_confirm_ctx_free);

    GtkWidget *vbox = gtk_box_new(GTK_ORIENTATION_VERTICAL, 14);
    gtk_widget_set_margin_start(vbox, 18); gtk_widget_set_margin_end(vbox, 18);
    gtk_widget_set_margin_top(vbox, 16); gtk_widget_set_margin_bottom(vbox, 16);

    if (body && body[0]) {
        GtkWidget *bl = gtk_label_new(body);
        gtk_label_set_wrap(GTK_LABEL(bl), TRUE);
        gtk_label_set_xalign(GTK_LABEL(bl), 0.0f);
        gtk_box_append(GTK_BOX(vbox), bl);
    }

    GtkWidget *btns = gtk_box_new(GTK_ORIENTATION_HORIZONTAL, 8);
    gtk_widget_set_halign(btns, GTK_ALIGN_END);

    GtkWidget *cbtn = gtk_button_new_with_label(cancel_label ? cancel_label : "Cancel");
    g_signal_connect(cbtn, "clicked", G_CALLBACK(on_modal_close_clicked), modal);
    gtk_box_append(GTK_BOX(btns), cbtn);

    GtkWidget *okbtn = gtk_button_new_with_label(confirm_label ? confirm_label : "Confirm");
    gtk_widget_add_css_class(okbtn, destructive ? "destructive-action" : "suggested-action");
    g_signal_connect(okbtn, "clicked", G_CALLBACK(on_go_confirm_clicked), c);
    gtk_box_append(GTK_BOX(btns), okbtn);

    gtk_box_append(GTK_BOX(vbox), btns);
    bounce_modal_set_child(modal, vbox);
    bounce_modal_present(modal);
}

typedef struct {
    BounceThreadKind kind;
    char *thread_id;
    GtkWidget *win;
} MutePickerCtx;

static void mute_picker_free(gpointer p) {
    MutePickerCtx *c = (MutePickerCtx *)p;
    if (!c) return;
    g_free(c->thread_id);
    g_free(c);
}

static void on_mute_option_clicked(GtkButton *b, gpointer data) {
    int idx = GPOINTER_TO_INT(g_object_get_data(G_OBJECT(b), "mute-idx"));
    MutePickerCtx *c = (MutePickerCtx *)data;
    BounceThreadKind k = c->kind;
    char *tid = g_strdup(c->thread_id);
    bounce_modal_close(c->win);
    goBounceApplyMutePreset((int)k, tid, idx);
    g_free(tid);
}

void bounce_show_mute_picker(BounceThreadKind kind, const char *thread_id) {
    g_autofree char *title = bounce_tr("mute_title");
    GtkWidget *win = bounce_modal_new(title, 340, 280, FALSE);
    MutePickerCtx *ctx = g_new0(MutePickerCtx, 1);
    ctx->kind = kind;
    ctx->thread_id = g_strdup(thread_id);
    ctx->win = win;
    g_object_set_data_full(G_OBJECT(win), "mute-ctx", ctx, mute_picker_free);

    GtkWidget *vbox = gtk_box_new(GTK_ORIENTATION_VERTICAL, 8);
    gtk_widget_set_margin_start(vbox, 16); gtk_widget_set_margin_end(vbox, 16);
    gtk_widget_set_margin_top(vbox, 16); gtk_widget_set_margin_bottom(vbox, 16);

    const char *keys[5] = {
        "mute_5_minutes", "mute_1_hour", "mute_1_day", "mute_1_week", "mute_forever"
    };
    for (int i = 0; i < 5; i++) {
        g_autofree char *lbl = bounce_tr(keys[i]);
        GtkWidget *b = gtk_button_new_with_label(lbl);
        g_object_set_data(G_OBJECT(b), "mute-idx", GINT_TO_POINTER(i));
        g_signal_connect(b, "clicked", G_CALLBACK(on_mute_option_clicked), ctx);
        gtk_box_append(GTK_BOX(vbox), b);
    }

    bounce_modal_set_child(win, vbox);
    bounce_modal_present(win);
}

typedef struct {
    char *user_id;
    GtkWidget *win;
} RetPickerCtx;

static void ret_picker_free(gpointer p) {
    RetPickerCtx *c = (RetPickerCtx *)p;
    if (!c) return;
    g_free(c->user_id);
    g_free(c);
}

static void on_ret_option_clicked(GtkButton *b, gpointer data) {
    int idx = GPOINTER_TO_INT(g_object_get_data(G_OBJECT(b), "ret-idx"));
    RetPickerCtx *c = (RetPickerCtx *)data;
    char *uid = g_strdup(c->user_id);
    bounce_modal_close(c->win);
    goBounceSetDMRetention(uid, idx);
    g_free(uid);
}

void bounce_show_retention_picker(const char *user_id, int current_idx) {
    g_autofree char *title = bounce_tr("conv_disappearing_messages");
    GtkWidget *win = bounce_modal_new(title, 340, 280, FALSE);
    RetPickerCtx *ctx = g_new0(RetPickerCtx, 1);
    ctx->user_id = g_strdup(user_id);
    ctx->win = win;
    g_object_set_data_full(G_OBJECT(win), "ret-ctx", ctx, ret_picker_free);

    GtkWidget *vbox = gtk_box_new(GTK_ORIENTATION_VERTICAL, 8);
    gtk_widget_set_margin_start(vbox, 16); gtk_widget_set_margin_end(vbox, 16);
    gtk_widget_set_margin_top(vbox, 16); gtk_widget_set_margin_bottom(vbox, 16);

    const char *keys[5] = {
        "retention_off", "retention_1_hour", "retention_1_day", "retention_1_week", "retention_4_weeks"
    };
    for (int i = 0; i < 5; i++) {
        g_autofree char *lbl = bounce_tr(keys[i]);
        GtkWidget *b = gtk_button_new_with_label(lbl);
        if (i == current_idx) gtk_widget_add_css_class(b, "suggested-action");
        g_object_set_data(G_OBJECT(b), "ret-idx", GINT_TO_POINTER(i));
        g_signal_connect(b, "clicked", G_CALLBACK(on_ret_option_clicked), ctx);
        gtk_box_append(GTK_BOX(vbox), b);
    }

    bounce_modal_set_child(win, vbox);
    bounce_modal_present(win);
}

typedef struct {
    char *group_id;
    GtkWidget *chk;
    GtkWidget *win;
} HistWarnCtx;

static void hist_warn_free(gpointer p) {
    HistWarnCtx *c = (HistWarnCtx *)p;
    if (!c) return;
    g_free(c->group_id);
    g_free(c);
}

static void on_hist_warn_cancel(GtkButton *b, gpointer data) {
    (void)b;
    bounce_modal_close(GTK_WIDGET(data));
}

static void on_hist_warn_continue(GtkButton *b, gpointer data) {
    (void)b;
    HistWarnCtx *c = (HistWarnCtx *)data;
    gboolean dont_show = gtk_check_button_get_active(GTK_CHECK_BUTTON(c->chk));
    char *gid = g_strdup(c->group_id);
    bounce_modal_close(c->win);
    goBounceGroupHistoryWarningAccepted(gid, dont_show ? 1 : 0);
    g_free(gid);
}

void bounce_show_history_warning_dialog(const char *group_id) {
    g_autofree char *title = bounce_tr("group_info_history_warning_title");
    g_autofree char *body = bounce_tr("group_info_history_warning_body");
    g_autofree char *dsa = bounce_tr("action_dont_show_again");
    g_autofree char *cont = bounce_tr("action_continue");
    g_autofree char *can = bounce_tr("action_cancel");

    GtkWidget *win = bounce_modal_new(title, 420, 240, FALSE);
    GtkWidget *vbox = gtk_box_new(GTK_ORIENTATION_VERTICAL, 12);
    gtk_widget_set_margin_start(vbox, 18); gtk_widget_set_margin_end(vbox, 18);
    gtk_widget_set_margin_top(vbox, 18); gtk_widget_set_margin_bottom(vbox, 18);

    GtkWidget *bl = gtk_label_new(body);
    gtk_label_set_wrap(GTK_LABEL(bl), TRUE);
    gtk_label_set_xalign(GTK_LABEL(bl), 0.0f);
    gtk_box_append(GTK_BOX(vbox), bl);

    GtkWidget *chk = gtk_check_button_new_with_label(dsa);
    gtk_box_append(GTK_BOX(vbox), chk);

    HistWarnCtx *ctx = g_new0(HistWarnCtx, 1);
    ctx->group_id = g_strdup(group_id);
    ctx->chk = chk;
    ctx->win = win;
    g_object_set_data_full(G_OBJECT(win), "hw-ctx", ctx, hist_warn_free);

    GtkWidget *btns = gtk_box_new(GTK_ORIENTATION_HORIZONTAL, 8);
    gtk_widget_set_halign(btns, GTK_ALIGN_END);
    GtkWidget *cbtn = gtk_button_new_with_label(can);
    g_signal_connect(cbtn, "clicked", G_CALLBACK(on_hist_warn_cancel), win);
    GtkWidget *gbtn = gtk_button_new_with_label(cont);
    gtk_widget_add_css_class(gbtn, "suggested-action");
    g_signal_connect(gbtn, "clicked", G_CALLBACK(on_hist_warn_continue), ctx);
    gtk_box_append(GTK_BOX(btns), cbtn);
    gtk_box_append(GTK_BOX(btns), gbtn);
    gtk_box_append(GTK_BOX(vbox), btns);

    bounce_modal_set_child(win, vbox);
    bounce_modal_present(win);
}

void bounce_clear_box(GtkWidget *box) {
    if (!box) return;
    GtkWidget *child = gtk_widget_get_first_child(box);
    while (child) {
        GtkWidget *next = gtk_widget_get_next_sibling(child);
        if (GTK_IS_LIST_BOX(box)) {
            gtk_list_box_remove(GTK_LIST_BOX(box), child);
        } else if (GTK_IS_BOX(box)) {
            gtk_box_remove(GTK_BOX(box), child);
        } else {
            gtk_widget_unparent(child);
        }
        child = next;
    }
}
