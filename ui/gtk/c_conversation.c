//go:build (linux && !android) || freebsd || openbsd

#include "c_ui.h"
#include "_cgo_export.h"
#include <string.h>

// Lightweight GObject representing a row position in the virtualized timeline model.
#define BOUNCE_TYPE_TIMELINE_ITEM (bounce_timeline_item_get_type())
G_DECLARE_FINAL_TYPE(BounceTimelineItem, bounce_timeline_item, BOUNCE, TIMELINE_ITEM, GObject)

struct _BounceTimelineItem {
    GObject parent_instance;
    guint index;
};

G_DEFINE_TYPE(BounceTimelineItem, bounce_timeline_item, G_TYPE_OBJECT)

static void bounce_timeline_item_class_init(BounceTimelineItemClass *klass) { (void)klass; }
static void bounce_timeline_item_init(BounceTimelineItem *self) { self->index = 0; }

static BounceTimelineItem *bounce_timeline_item_new(guint index) {
    BounceTimelineItem *it = g_object_new(BOUNCE_TYPE_TIMELINE_ITEM, NULL);
    it->index = index;
    return it;
}

// Virtualized GListModel backed directly by Go's Store.Timelines[activeThread].
// get_item() is only invoked by GtkListView for items near the visible viewport.
#define BOUNCE_TYPE_TIMELINE_MODEL (bounce_timeline_model_get_type())
G_DECLARE_FINAL_TYPE(BounceTimelineModel, bounce_timeline_model, BOUNCE, TIMELINE_MODEL, GObject)

struct _BounceTimelineModel {
    GObject parent_instance;
    guint count;
};

static void bounce_timeline_model_iface_init(GListModelInterface *iface);

G_DEFINE_TYPE_WITH_CODE(BounceTimelineModel, bounce_timeline_model, G_TYPE_OBJECT,
                        G_IMPLEMENT_INTERFACE(G_TYPE_LIST_MODEL, bounce_timeline_model_iface_init))

static GType bounce_timeline_model_get_item_type(GListModel *model) {
    (void)model;
    return BOUNCE_TYPE_TIMELINE_ITEM;
}

static guint bounce_timeline_model_get_n_items(GListModel *model) {
    return BOUNCE_TIMELINE_MODEL(model)->count;
}

static gpointer bounce_timeline_model_get_item(GListModel *model, guint position) {
    BounceTimelineModel *self = BOUNCE_TIMELINE_MODEL(model);
    if (position >= self->count) return NULL;
    return bounce_timeline_item_new(position);
}

static void bounce_timeline_model_iface_init(GListModelInterface *iface) {
    iface->get_item_type = bounce_timeline_model_get_item_type;
    iface->get_n_items = bounce_timeline_model_get_n_items;
    iface->get_item = bounce_timeline_model_get_item;
}

static void bounce_timeline_model_class_init(BounceTimelineModelClass *klass) { (void)klass; }
static void bounce_timeline_model_init(BounceTimelineModel *self) { self->count = 0; }

static void on_timeline_factory_setup(GtkSignalListItemFactory *factory, GtkListItem *item, gpointer data) {
    (void)factory; (void)data;
    gtk_list_item_set_activatable(item, FALSE);
    gtk_list_item_set_selectable(item, FALSE);
    gtk_list_item_set_focusable(item, FALSE);
    GtkWidget *slot = gtk_box_new(GTK_ORIENTATION_VERTICAL, 0);
    gtk_widget_set_hexpand(slot, TRUE);
    gtk_list_item_set_child(item, slot);
}

static void on_timeline_factory_bind(GtkSignalListItemFactory *factory, GtkListItem *item, gpointer data) {
    (void)factory; (void)data;
    GtkWidget *slot = gtk_list_item_get_child(item);
    if (!slot) return;
    bounce_clear_box(slot);
    guint pos = gtk_list_item_get_position(item);
    if (pos != GTK_INVALID_LIST_POSITION) {
        if (g_bounce.conv_bound_slots) {
            g_hash_table_insert(g_bounce.conv_bound_slots, GUINT_TO_POINTER(pos), slot);
            g_object_set_data(G_OBJECT(slot), "bound-pos", GUINT_TO_POINTER(pos + 1));
        }
        goBounceBindTimelineRow(pos, slot);
    }
}

static void on_timeline_factory_unbind(GtkSignalListItemFactory *factory, GtkListItem *item, gpointer data) {
    (void)factory; (void)data;
    GtkWidget *slot = gtk_list_item_get_child(item);
    if (!slot) return;
    guint stored = GPOINTER_TO_UINT(g_object_get_data(G_OBJECT(slot), "bound-pos"));
    if (stored > 0 && g_bounce.conv_bound_slots) {
        guint pos = stored - 1;
        if (g_hash_table_lookup(g_bounce.conv_bound_slots, GUINT_TO_POINTER(pos)) == slot) {
            g_hash_table_remove(g_bounce.conv_bound_slots, GUINT_TO_POINTER(pos));
        }
        g_object_set_data(G_OBJECT(slot), "bound-pos", NULL);
    }
    bounce_clear_box(slot);
}

static void on_conv_back_clicked(GtkButton *btn, gpointer data) {
    (void)btn; (void)data;
    goBounceNarrowBack();
}

static void on_conv_header_clicked(GtkButton *btn, gpointer data) {
    (void)btn; (void)data;
    if (g_bounce.active_thread_id) {
        goBounceOpenActiveThreadInfo();
    }
}

static void on_conv_overflow_action(GSimpleAction *action, GVariant *param, gpointer data) {
    (void)action; (void)param;
    const char *act = (const char *)data;
    if (g_bounce.active_thread_id && act) {
        goBounceConvHeaderAction((char *)act);
    }
}

static gboolean on_link_activated(GtkLabel *label, const char *uri, gpointer data) {
    (void)label; (void)data;
    if (uri && goBounceIsAllowedURL((char *)uri)) {
        GtkUriLauncher *launcher = gtk_uri_launcher_new(uri);
        gtk_uri_launcher_launch(launcher, GTK_WINDOW(g_bounce.window), NULL, NULL, NULL);
        g_object_unref(launcher);
    }
    return TRUE;
}

static void scroll_conv_pin_vadj_bottom(void) {
    if (!g_bounce.conv_scroll || g_bounce.conv_in_pin) return;
    GtkAdjustment *adj = gtk_scrolled_window_get_vadjustment(GTK_SCROLLED_WINDOW(g_bounce.conv_scroll));
    if (!adj) return;
    double upper = gtk_adjustment_get_upper(adj);
    double page = gtk_adjustment_get_page_size(adj);
    double target = upper > page ? upper - page : 0.0;
    if (target > gtk_adjustment_get_value(adj) + 0.5 || target < gtk_adjustment_get_value(adj) - 0.5) {
        g_bounce.conv_in_pin = TRUE;
        gtk_adjustment_set_value(adj, target);
        g_bounce.conv_in_pin = FALSE;
    }
}

static void scroll_conv_cancel_kinetic(void) {
    if (!g_bounce.conv_scroll) return;
    if (gtk_scrolled_window_get_kinetic_scrolling(GTK_SCROLLED_WINDOW(g_bounce.conv_scroll))) {
        gtk_scrolled_window_set_kinetic_scrolling(GTK_SCROLLED_WINDOW(g_bounce.conv_scroll), FALSE);
        gtk_scrolled_window_set_kinetic_scrolling(GTK_SCROLLED_WINDOW(g_bounce.conv_scroll), TRUE);
    }
}

static void scroll_conv_jump_to_last(void) {
    if (!g_bounce.conv_list_view || !g_bounce.conv_timeline_model) return;
    guint n = g_list_model_get_n_items(g_bounce.conv_timeline_model);
    if (n == 0) return;
    scroll_conv_cancel_kinetic();
    g_bounce.conv_in_pin = TRUE;
    gtk_list_view_scroll_to(GTK_LIST_VIEW(g_bounce.conv_list_view), n - 1, GTK_LIST_SCROLL_NONE, NULL);
    g_bounce.conv_in_pin = FALSE;
}

static void on_conv_scroll_begin(GtkEventControllerScroll *ctrl, gpointer data) {
    (void)ctrl; (void)data;
    g_bounce.conv_user_scrolled = TRUE;
}

static void on_conv_scroll_end(GtkEventControllerScroll *ctrl, gpointer data) {
    (void)ctrl; (void)data;
    if (g_bounce.conv_at_bottom) {
        g_bounce.conv_user_scrolled = FALSE;
    }
}

static gboolean on_conv_user_scroll(GtkEventControllerScroll *ctrl, double dx, double dy, gpointer data) {
    (void)ctrl; (void)dx; (void)data;
    if (dy < 0.0) {
        g_bounce.conv_user_scrolled = TRUE;
    } else if (dy > 0.0 && g_bounce.conv_at_bottom) {
        g_bounce.conv_user_scrolled = FALSE;
    }
    return FALSE;
}

static void on_conv_scrollbar_pressed(GtkGestureClick *g, int n_press, double x, double y, gpointer data) {
    (void)g; (void)n_press; (void)x; (void)y; (void)data;
    g_bounce.conv_user_scrolled = TRUE;
}

static void on_conv_scrollbar_released(GtkGestureClick *g, int n_press, double x, double y, gpointer data) {
    (void)g; (void)n_press; (void)x; (void)y; (void)data;
    if (g_bounce.conv_at_bottom) {
        g_bounce.conv_user_scrolled = FALSE;
    }
}

static gboolean on_conv_scroll_key(GtkEventControllerKey *ctrl, guint keyval,
                                   guint keycode, GdkModifierType state, gpointer data) {
    (void)ctrl; (void)keycode; (void)state; (void)data;
    if (keyval == GDK_KEY_Page_Up || keyval == GDK_KEY_Up || keyval == GDK_KEY_Home) {
        g_bounce.conv_user_scrolled = TRUE;
    }
    return FALSE;
}

static void conv_update_jump_btn_visibility(void) {
    if (!g_bounce.conv_jump_btn || !g_bounce.conv_scroll) return;
    guint n = g_bounce.conv_timeline_model ? g_list_model_get_n_items(g_bounce.conv_timeline_model) : 0;
    if (g_bounce.conv_at_bottom || n == 0) {
        gtk_widget_set_visible(g_bounce.conv_jump_btn, FALSE);
        return;
    }
    GtkAdjustment *adj = gtk_scrolled_window_get_vadjustment(GTK_SCROLLED_WINDOW(g_bounce.conv_scroll));
    if (!adj) {
        gtk_widget_set_visible(g_bounce.conv_jump_btn, FALSE);
        return;
    }
    double val = gtk_adjustment_get_value(adj);
    double upper = gtk_adjustment_get_upper(adj);
    double page = gtk_adjustment_get_page_size(adj);
    double dist_from_bottom = upper - (val + page);
    gtk_widget_set_visible(g_bounce.conv_jump_btn, page > 0.0 && dist_from_bottom > page);
}

static gboolean on_jump_btn_scroll(GtkEventControllerScroll *ctrl, double dx, double dy, gpointer data) {
    (void)dx; (void)data;
    if (!g_bounce.conv_scroll || dy == 0.0) return FALSE;
    GtkAdjustment *adj = gtk_scrolled_window_get_vadjustment(GTK_SCROLLED_WINDOW(g_bounce.conv_scroll));
    if (!adj) return FALSE;
    double delta = dy;
    if (gtk_event_controller_scroll_get_unit(ctrl) == GDK_SCROLL_UNIT_WHEEL) {
        double step = gtk_adjustment_get_step_increment(adj);
        if (step < 20.0) {
            double page = gtk_adjustment_get_page_size(adj);
            step = page > 0.0 ? page * 0.12 : 50.0;
        }
        delta = dy * step;
    }
    if (delta < 0.0) {
        g_bounce.conv_user_scrolled = TRUE;
    }
    double lower = gtk_adjustment_get_lower(adj);
    double upper = gtk_adjustment_get_upper(adj);
    double page = gtk_adjustment_get_page_size(adj);
    double max_val = upper > page ? upper - page : lower;
    double next = gtk_adjustment_get_value(adj) + delta;
    if (next < lower) next = lower;
    if (next > max_val) next = max_val;
    gtk_adjustment_set_value(adj, next);
    return TRUE;
}

static guint conv_min_bound_pos(void) {
    if (!g_bounce.conv_bound_slots || g_hash_table_size(g_bounce.conv_bound_slots) == 0) {
        return G_MAXUINT;
    }
    guint min_pos = G_MAXUINT;
    GHashTableIter iter;
    gpointer k, v;
    g_hash_table_iter_init(&iter, g_bounce.conv_bound_slots);
    while (g_hash_table_iter_next(&iter, &k, &v)) {
        guint pos = GPOINTER_TO_UINT(k);
        if (pos < min_pos) min_pos = pos;
    }
    return min_pos;
}

static void on_conv_vadj_changed(GtkAdjustment *adj, gpointer data) {
    (void)data;
    if (g_bounce.conv_in_pin) return;

    double val = gtk_adjustment_get_value(adj);
    double upper = gtk_adjustment_get_upper(adj);
    double page = gtk_adjustment_get_page_size(adj);

    // Sticky-bottom rule: only an explicit user scroll action (wheel/touchpad/scrollbar/key)
    // can unpin from the bottom. Any adjustment emitted by GtkListView layout/splicing/sizing
    // while pinned stays glued to upper - page.
    if (g_bounce.conv_at_bottom && !g_bounce.conv_user_scrolled) {
        double target = upper > page ? upper - page : 0.0;
        if (val < target - 0.5) {
            g_bounce.conv_in_pin = TRUE;
            gtk_adjustment_set_value(adj, target);
            g_bounce.conv_in_pin = FALSE;
        }
        return;
    }

    gboolean at_bottom = (upper <= page + 4.0) || (val + page >= upper - 36.0);
    if (at_bottom != g_bounce.conv_at_bottom) {
        g_bounce.conv_at_bottom = at_bottom;
        if (at_bottom) {
            g_bounce.conv_user_scrolled = FALSE;
        }
        goBounceSetScrolledDown(at_bottom ? 1 : 0);
    }
    conv_update_jump_btn_visibility();

    if (!at_bottom || g_bounce.conv_user_scrolled) {
        guint top_pos = conv_min_bound_pos();
        if (top_pos != G_MAXUINT) {
            goBounceConvCheckLoadOlder(top_pos);
        }
    }
}

static void on_conv_vadj_bounds_changed(GObject *obj, GParamSpec *pspec, gpointer data) {
    (void)obj; (void)pspec; (void)data;
    if (g_bounce.conv_at_bottom && !g_bounce.conv_user_scrolled) {
        scroll_conv_pin_vadj_bottom();
    } else {
        conv_update_jump_btn_visibility();
    }
}

void bounce_conv_scroll_to_bottom(void) {
    if (!g_bounce.conv_scroll) return;
    gboolean was_at_bottom = g_bounce.conv_at_bottom;
    g_bounce.conv_at_bottom = TRUE;
    g_bounce.conv_user_scrolled = FALSE;
    if (g_bounce.conv_jump_btn) {
        gtk_widget_set_visible(g_bounce.conv_jump_btn, FALSE);
    }
    if (!was_at_bottom) {
        goBounceSetScrolledDown(1);
        scroll_conv_jump_to_last();
    } else {
        scroll_conv_pin_vadj_bottom();
    }
}

static void on_jump_to_bottom(GtkButton *btn, gpointer data) {
    (void)btn; (void)data;
    bounce_conv_scroll_to_bottom();
}

static gboolean draft_debounce_cb(gpointer data) {
    (void)data;
    g_bounce.draft_timer_id = 0;
    if (!g_bounce.conv_composer_view || !g_bounce.active_thread_id) return G_SOURCE_REMOVE;
    GtkTextBuffer *buf = gtk_text_view_get_buffer(GTK_TEXT_VIEW(g_bounce.conv_composer_view));
    GtkTextIter start, end;
    gtk_text_buffer_get_bounds(buf, &start, &end);
    g_autofree char *text = gtk_text_buffer_get_text(buf, &start, &end, FALSE);
    goBounceUpdateDraft(g_bounce.active_thread_id, text);
    return G_SOURCE_REMOVE;
}

static void update_char_counter(GtkTextBuffer *buf) {
    if (!g_bounce.conv_char_count) return;
    int chars = gtk_text_buffer_get_char_count(buf);
    if (chars >= 13500) {
        char *lbl = goBounceFormatCharCount(chars);
        gtk_label_set_text(GTK_LABEL(g_bounce.conv_char_count), lbl);
        free(lbl);
        gtk_widget_set_visible(g_bounce.conv_char_count, TRUE);
        if (chars > 15000) {
            gtk_widget_add_css_class(g_bounce.conv_char_count, "bounce-error-text");
        } else {
            gtk_widget_remove_css_class(g_bounce.conv_char_count, "bounce-error-text");
        }
    } else {
        gtk_widget_set_visible(g_bounce.conv_char_count, FALSE);
    }
}

static void composer_sync_scroll_policy(void) {
    if (!g_bounce.conv_composer_scroll || !g_bounce.conv_composer_view) return;
    int max_h = gtk_scrolled_window_get_max_content_height(GTK_SCROLLED_WINDOW(g_bounce.conv_composer_scroll));
    if (max_h <= 0) return;
    int tv_w = gtk_widget_get_width(g_bounce.conv_composer_view);
    int tv_min = 0, tv_nat = 0;
    gtk_widget_measure(g_bounce.conv_composer_view, GTK_ORIENTATION_VERTICAL,
                       tv_w > 0 ? tv_w : 300, &tv_min, &tv_nat, NULL, NULL);
    GtkPolicyType hpol = GTK_POLICY_NEVER, vpol = GTK_POLICY_EXTERNAL;
    gtk_scrolled_window_get_policy(GTK_SCROLLED_WINDOW(g_bounce.conv_composer_scroll), &hpol, &vpol);
    GtkPolicyType want = (tv_nat > max_h) ? GTK_POLICY_AUTOMATIC : GTK_POLICY_EXTERNAL;
    if (vpol != want) {
        gtk_scrolled_window_set_policy(GTK_SCROLLED_WINDOW(g_bounce.conv_composer_scroll), GTK_POLICY_NEVER, want);
    }
}

static gboolean composer_sync_policy_idle(gpointer data) {
    (void)data;
    composer_sync_scroll_policy();
    return G_SOURCE_REMOVE;
}

static void on_composer_buffer_changed(GtkTextBuffer *buf, gpointer data) {
    (void)data;
    update_char_counter(buf);
    composer_sync_scroll_policy();
    g_idle_add(composer_sync_policy_idle, NULL);
    if (g_bounce.draft_timer_id) {
        g_source_remove(g_bounce.draft_timer_id);
    }
    g_bounce.draft_timer_id = g_timeout_add(350, draft_debounce_cb, NULL);

    gint64 now_us = g_get_monotonic_time();
    if (gtk_text_buffer_get_char_count(buf) > 0 && now_us - g_bounce.last_typing_sent > 3000000) {
        g_bounce.last_typing_sent = now_us;
        goBounceSendTyping();
    }
}

static void trigger_send_message(void) {
    if (!g_bounce.conv_composer_view || !g_bounce.active_thread_id) return;
    GtkTextBuffer *buf = gtk_text_view_get_buffer(GTK_TEXT_VIEW(g_bounce.conv_composer_view));
    if (gtk_text_buffer_get_char_count(buf) > 15000) return;

    GtkTextIter start, end;
    gtk_text_buffer_get_bounds(buf, &start, &end);
    g_autofree char *text = gtk_text_buffer_get_text(buf, &start, &end, FALSE);
    if (g_bounce.draft_timer_id) {
        g_source_remove(g_bounce.draft_timer_id);
        g_bounce.draft_timer_id = 0;
    }
    int sent = goBounceSendMessage(text);
    if (sent) {
        gtk_text_buffer_set_text(buf, "", 0);
        if (g_bounce.draft_timer_id) {
            g_source_remove(g_bounce.draft_timer_id);
            g_bounce.draft_timer_id = 0;
        }
    }
}

static void composer_apply_line_bounds(GtkWidget *scroll, GtkWidget *tv) {
    if (!scroll || !tv) return;
    int lh = 20;
    PangoContext *pctx = gtk_widget_get_pango_context(tv);
    if (pctx) {
        PangoFontMetrics *metrics = pango_context_get_metrics(pctx, NULL, NULL);
        if (metrics) {
            int h = pango_font_metrics_get_height(metrics) / PANGO_SCALE;
            if (h <= 0) {
                h = (pango_font_metrics_get_ascent(metrics) + pango_font_metrics_get_descent(metrics)) / PANGO_SCALE;
            }
            pango_font_metrics_unref(metrics);
            if (h >= 12) lh = h;
        }
    }
    int vpad = gtk_text_view_get_top_margin(GTK_TEXT_VIEW(tv)) + gtk_text_view_get_bottom_margin(GTK_TEXT_VIEW(tv));
    gtk_scrolled_window_set_min_content_height(GTK_SCROLLED_WINDOW(scroll), lh + vpad);
    gtk_scrolled_window_set_max_content_height(GTK_SCROLLED_WINDOW(scroll), lh * 5 + vpad);
    composer_sync_scroll_policy();
}

static void on_composer_realize(GtkWidget *tv, gpointer data) {
    composer_apply_line_bounds(GTK_WIDGET(data), tv);
}

static gboolean on_composer_key_pressed(GtkEventControllerKey *ctrl, guint keyval,
                                        guint keycode, GdkModifierType state, gpointer data) {
    (void)ctrl; (void)keycode; (void)data;
    if ((keyval == GDK_KEY_Return || keyval == GDK_KEY_KP_Enter) && !(state & GDK_SHIFT_MASK)) {
        trigger_send_message();
        return TRUE;
    }
    return FALSE;
}

static void on_attach_files_picked(GObject *src, GAsyncResult *res, gpointer data) {
    (void)data;
    g_autoptr(GError) err = NULL;
    g_autoptr(GListModel) files = gtk_file_dialog_open_multiple_finish(GTK_FILE_DIALOG(src), res, &err);
    if (err || !files) return;
    guint n = g_list_model_get_n_items(files);
    for (guint i = 0; i < n; i++) {
        g_autoptr(GFile) f = g_list_model_get_item(files, i);
        g_autofree char *p = g_file_get_path(f);
        if (p) {
            goBounceAddPendingAttachment(p, 0);
        }
    }
}

static void on_attach_clicked(GtkButton *btn, gpointer data) {
    (void)btn; (void)data;
    GtkFileDialog *dlg = gtk_file_dialog_new();
    gtk_file_dialog_open_multiple(dlg, GTK_WINDOW(g_bounce.window), NULL,
                                  on_attach_files_picked, NULL);
    g_object_unref(dlg);
}

static void on_remove_pending_att(GtkButton *btn, gpointer data) {
    (void)btn;
    int idx = GPOINTER_TO_INT(data);
    goBounceRemovePendingAttachment(idx);
}

void bounce_conv_set_pending_attachments(const char **names, const char **sizes, int count) {
    if (!g_bounce.conv_attach_strip) return;
    bounce_clear_box(g_bounce.conv_attach_strip);
    gtk_widget_set_visible(g_bounce.conv_attach_strip, count > 0);
    for (int i = 0; i < count; i++) {
        GtkWidget *chip = gtk_box_new(GTK_ORIENTATION_HORIZONTAL, 6);
        gtk_widget_add_css_class(chip, "bounce-chip");
        g_autofree char *txt = g_strdup_printf("%s (%s)", names[i] ? names[i] : "", sizes[i] ? sizes[i] : "");
        GtkWidget *lbl = gtk_label_new(txt);
        gtk_label_set_ellipsize(GTK_LABEL(lbl), PANGO_ELLIPSIZE_MIDDLE);
        gtk_label_set_max_width_chars(GTK_LABEL(lbl), 24);
        GtkWidget *rm = gtk_button_new_from_icon_name("window-close-symbolic");
        gtk_widget_add_css_class(rm, "flat");
        char *al = goBounceFormatRemoveAttachment(names[i] ? (char *)names[i] : (char *)"");
        bounce_a11y_set_label(rm, al);
        gtk_widget_set_tooltip_text(rm, al);
        free(al);
        g_signal_connect(rm, "clicked", G_CALLBACK(on_remove_pending_att), GINT_TO_POINTER(i));
        gtk_box_append(GTK_BOX(chip), lbl);
        gtk_box_append(GTK_BOX(chip), rm);
        gtk_box_append(GTK_BOX(g_bounce.conv_attach_strip), chip);
    }
}

void bounce_conv_set_typing(const char *typing_text) {
    if (!g_bounce.conv_typing_label) return;
    if (typing_text && typing_text[0]) {
        gtk_label_set_text(GTK_LABEL(g_bounce.conv_typing_label), typing_text);
        gtk_widget_set_visible(g_bounce.conv_typing_label, TRUE);
    } else {
        gtk_widget_set_visible(g_bounce.conv_typing_label, FALSE);
    }
}

static gboolean on_conv_drop_files(GtkDropTarget *target, const GValue *value,
                                   double x, double y, gpointer data) {
    (void)target; (void)x; (void)y; (void)data;
    if (!G_VALUE_HOLDS(value, GDK_TYPE_FILE_LIST)) return FALSE;
    GdkFileList *list = g_value_get_boxed(value);
    if (!list) return FALSE;
    g_autoptr(GSList) files = gdk_file_list_get_files(list);
    for (GSList *it = files; it != NULL; it = it->next) {
        GFile *f = G_FILE(it->data);
        g_autofree char *p = g_file_get_path(f);
        if (p) goBounceAddPendingAttachment(p, 0);
    }
    return TRUE;
}

static void conv_reset_scaffold_refs(void) {
    if (g_bounce.draft_timer_id) {
        g_source_remove(g_bounce.draft_timer_id);
        g_bounce.draft_timer_id = 0;
    }
    g_clear_object(&g_bounce.conv_timeline_model);
    g_clear_pointer(&g_bounce.conv_bound_slots, g_hash_table_destroy);
    g_bounce.conv_root = NULL;
    g_bounce.conv_header_slot = NULL;
    g_bounce.conv_back_btn = NULL;
    g_bounce.conv_timeline_stack = NULL;
    g_bounce.conv_empty_title = NULL;
    g_bounce.conv_empty_sub = NULL;
    g_bounce.conv_scroll = NULL;
    g_bounce.conv_list_view = NULL;
    g_bounce.conv_typing_label = NULL;
    g_bounce.conv_jump_btn = NULL;
    g_bounce.conv_jump_badge = NULL;
    g_bounce.conv_composer_view = NULL;
    g_bounce.conv_composer_scroll = NULL;
    g_bounce.conv_composer_stack = NULL;
    g_bounce.conv_disabled_label = NULL;
    g_bounce.conv_attach_strip = NULL;
    g_bounce.conv_char_count = NULL;
    g_bounce.conv_user_scrolled = FALSE;
    g_bounce.conv_in_pin = FALSE;
}

void bounce_conv_clear_active(const char *select_prompt) {
    conv_reset_scaffold_refs();
    g_bounce.active_kind = 0;
    g_clear_pointer(&g_bounce.active_thread_id, g_free);
    g_bounce.detail_active = FALSE;

    bounce_clear_box(g_bounce.detail_box);
    GtkWidget *lbl = gtk_label_new(select_prompt ? select_prompt : "");
    gtk_widget_add_css_class(lbl, "dim-label");
    gtk_widget_set_vexpand(lbl, TRUE);
    gtk_widget_set_hexpand(lbl, TRUE);
    gtk_widget_set_valign(lbl, GTK_ALIGN_CENTER);
    gtk_widget_set_halign(lbl, GTK_ALIGN_CENTER);
    gtk_box_append(GTK_BOX(g_bounce.detail_box), lbl);

    if (g_bounce.is_narrow && !g_bounce.current_subview) {
        gtk_stack_set_visible_child_name(GTK_STACK(g_bounce.narrow_stack), "sidebar");
    }
}

static void conv_populate_header(BounceThreadKind kind,
                                 const char *title, const char *subtitle,
                                 gboolean is_note_to_self, gboolean online, gboolean muted,
                                 const char *avatar_initial, uint8_t r, uint8_t g, uint8_t b,
                                 const uint8_t *avatar_bytes, int avatar_len) {
    if (!g_bounce.conv_header_slot) return;
    bounce_clear_box(g_bounce.conv_header_slot);

    GtkWidget *hdr = gtk_box_new(GTK_ORIENTATION_HORIZONTAL, 8);
    gtk_widget_add_css_class(hdr, "bounce-subview-header");

    GtkWidget *back = gtk_button_new_from_icon_name("go-previous-symbolic");
    gtk_widget_add_css_class(back, "flat");
    g_autofree char *bl = bounce_tr("conv_back");
    bounce_a11y_set_label(back, bl);
    gtk_widget_set_tooltip_text(back, bl);
    g_signal_connect(back, "clicked", G_CALLBACK(on_conv_back_clicked), NULL);
    gtk_widget_set_visible(back, g_bounce.is_narrow);
    g_bounce.conv_back_btn = back;
    gtk_box_append(GTK_BOX(hdr), back);

    GtkWidget *id_box = gtk_box_new(GTK_ORIENTATION_HORIZONTAL, 10);
    GtkWidget *av = bounce_avatar_new(36, avatar_initial, r, g, b,
                                      avatar_bytes, avatar_len,
                                      (kind == BOUNCE_THREAD_DM && !is_note_to_self) ? online : FALSE,
                                      is_note_to_self, title);
    gtk_box_append(GTK_BOX(id_box), av);

    GtkWidget *tb = gtk_box_new(GTK_ORIENTATION_VERTICAL, 1);
    gtk_widget_set_valign(tb, GTK_ALIGN_CENTER);
    GtkWidget *tl = gtk_label_new(title ? title : "");
    gtk_label_set_xalign(GTK_LABEL(tl), 0.0f);
    gtk_label_set_ellipsize(GTK_LABEL(tl), PANGO_ELLIPSIZE_END);
    gtk_widget_add_css_class(tl, "heading");
    gtk_box_append(GTK_BOX(tb), tl);

    if (!is_note_to_self && subtitle && subtitle[0]) {
        GtkWidget *sl = gtk_label_new(subtitle);
        gtk_label_set_xalign(GTK_LABEL(sl), 0.0f);
        gtk_label_set_ellipsize(GTK_LABEL(sl), PANGO_ELLIPSIZE_END);
        gtk_widget_add_css_class(sl, "dim-label");
        gtk_widget_add_css_class(sl, "caption");
        gtk_box_append(GTK_BOX(tb), sl);
    }
    gtk_box_append(GTK_BOX(id_box), tb);

    if (is_note_to_self) {
        // Note to Self header is intentionally NOT clickable
        gtk_widget_set_hexpand(id_box, TRUE);
        gtk_box_append(GTK_BOX(hdr), id_box);
    } else {
        GtkWidget *hdr_btn = gtk_button_new();
        gtk_widget_add_css_class(hdr_btn, "flat");
        gtk_widget_set_hexpand(hdr_btn, TRUE);
        gtk_button_set_child(GTK_BUTTON(hdr_btn), id_box);
        bounce_a11y_set_label(hdr_btn, title ? title : "");
        g_signal_connect(hdr_btn, "clicked", G_CALLBACK(on_conv_header_clicked), NULL);
        gtk_box_append(GTK_BOX(hdr), hdr_btn);
    }

    g_autoptr(GMenu) omenu = g_menu_new();
    if (is_note_to_self) {
        g_autofree char *m_dis = bounce_tr("conv_disappearing_messages");
        g_autofree char *m_clr = bounce_tr("conv_clear_history");
        g_autofree char *m_hid = bounce_tr("thread_action_hide");
        g_menu_append(omenu, m_dis, "conv.disappearing");
        g_menu_append(omenu, m_clr, "conv.clear");
        g_menu_append(omenu, m_hid, "conv.hide");
    } else {
        g_autofree char *m_inf = bounce_tr("conv_view_info");
        g_autofree char *m_mut = bounce_tr(muted ? "conv_unmute" : "conv_mute");
        g_autofree char *m_clr = bounce_tr("conv_clear_history");
        g_menu_append(omenu, m_inf, "conv.view_info");
        g_menu_append(omenu, m_mut, muted ? "conv.unmute" : "conv.mute");
        g_menu_append(omenu, m_clr, "conv.clear");
    }
    GtkWidget *more_btn = gtk_menu_button_new();
    gtk_menu_button_set_icon_name(GTK_MENU_BUTTON(more_btn), "view-more-symbolic");
    gtk_menu_button_set_has_frame(GTK_MENU_BUTTON(more_btn), FALSE);
    gtk_widget_set_valign(more_btn, GTK_ALIGN_CENTER);
    gtk_menu_button_set_menu_model(GTK_MENU_BUTTON(more_btn), G_MENU_MODEL(omenu));
    g_autofree char *ml = bounce_tr("conv_more_options");
    bounce_a11y_set_label(more_btn, ml);
    gtk_widget_set_tooltip_text(more_btn, ml);
    gtk_box_append(GTK_BOX(hdr), more_btn);
    gtk_box_append(GTK_BOX(g_bounce.conv_header_slot), hdr);
}

void bounce_conv_update_header(BounceThreadKind kind,
                               const char *title, const char *subtitle,
                               gboolean is_note_to_self, gboolean online, gboolean muted,
                               const char *avatar_initial, uint8_t r, uint8_t g, uint8_t b,
                               const uint8_t *avatar_bytes, int avatar_len,
                               const char *disabled_reason) {
    if (!g_bounce.conv_root || !g_bounce.conv_header_slot) return;
    conv_populate_header(kind, title, subtitle, is_note_to_self, online, muted,
                         avatar_initial, r, g, b, avatar_bytes, avatar_len);
    if (g_bounce.conv_disabled_label) {
        gtk_label_set_text(GTK_LABEL(g_bounce.conv_disabled_label), disabled_reason ? disabled_reason : "");
    }
    if (g_bounce.conv_composer_stack) {
        gtk_stack_set_visible_child_name(GTK_STACK(g_bounce.conv_composer_stack),
                                         (disabled_reason && disabled_reason[0]) ? "disabled" : "input");
    }
}

void bounce_conv_open_header(BounceThreadKind kind, const char *thread_id,
                             const char *title, const char *subtitle,
                             gboolean is_note_to_self, gboolean online, gboolean muted,
                             const char *avatar_initial, uint8_t r, uint8_t g, uint8_t b,
                             const uint8_t *avatar_bytes, int avatar_len,
                             const char *draft_text, const char *disabled_reason) {
    conv_reset_scaffold_refs();
    g_bounce.active_kind = kind;
    g_free(g_bounce.active_thread_id);
    g_bounce.active_thread_id = g_strdup(thread_id);
    g_bounce.detail_active = TRUE;
    g_bounce.conv_at_bottom = TRUE;
    g_bounce.conv_user_scrolled = FALSE;
    g_bounce.conv_in_pin = FALSE;

    bounce_clear_box(g_bounce.detail_box);

    GtkWidget *root = gtk_box_new(GTK_ORIENTATION_VERTICAL, 0);
    gtk_widget_set_hexpand(root, TRUE);
    gtk_widget_set_vexpand(root, TRUE);
    g_bounce.conv_root = root;

    // Native GTK4 drag-and-drop file attachment target
    GtkDropTarget *drop = gtk_drop_target_new(GDK_TYPE_FILE_LIST, GDK_ACTION_COPY);
    g_signal_connect(drop, "drop", G_CALLBACK(on_conv_drop_files), NULL);
    gtk_widget_add_controller(root, GTK_EVENT_CONTROLLER(drop));

    // Overflow menu actions registered on root
    GSimpleActionGroup *grp = g_simple_action_group_new();
    const char *acts[] = { "mute", "unmute", "view_info", "disappearing", "clear", "hide" };
    for (int i = 0; i < 6; i++) {
        GSimpleAction *a = g_simple_action_new(acts[i], NULL);
        g_signal_connect(a, "activate", G_CALLBACK(on_conv_overflow_action), (gpointer)acts[i]);
        g_action_map_add_action(G_ACTION_MAP(grp), G_ACTION(a));
        g_object_unref(a);
    }
    gtk_widget_insert_action_group(root, "conv", G_ACTION_GROUP(grp));
    g_object_unref(grp);

    // Conversation header bar slot (rebuilt cleanly on live avatar/title/presence updates)
    g_bounce.conv_header_slot = gtk_box_new(GTK_ORIENTATION_VERTICAL, 0);
    gtk_box_append(GTK_BOX(root), g_bounce.conv_header_slot);
    conv_populate_header(kind, title, subtitle, is_note_to_self, online, muted,
                         avatar_initial, r, g, b, avatar_bytes, avatar_len);

    // Virtualized GtkListView timeline + empty state inside overlay (for Jump-to-Bottom FAB)
    GtkWidget *overlay = gtk_overlay_new();
    gtk_widget_set_vexpand(overlay, TRUE);
    gtk_widget_set_hexpand(overlay, TRUE);

    g_bounce.conv_timeline_stack = gtk_stack_new();
    gtk_widget_set_vexpand(g_bounce.conv_timeline_stack, TRUE);
    gtk_widget_set_hexpand(g_bounce.conv_timeline_stack, TRUE);

    g_bounce.conv_scroll = gtk_scrolled_window_new();
    gtk_scrolled_window_set_policy(GTK_SCROLLED_WINDOW(g_bounce.conv_scroll),
                                   GTK_POLICY_NEVER, GTK_POLICY_AUTOMATIC);
    GtkAdjustment *vadj = gtk_scrolled_window_get_vadjustment(GTK_SCROLLED_WINDOW(g_bounce.conv_scroll));
    g_signal_connect(vadj, "value-changed", G_CALLBACK(on_conv_vadj_changed), NULL);
    g_signal_connect(vadj, "notify::upper", G_CALLBACK(on_conv_vadj_bounds_changed), NULL);
    g_signal_connect(vadj, "notify::page-size", G_CALLBACK(on_conv_vadj_bounds_changed), NULL);

    GtkEventController *sctrl = gtk_event_controller_scroll_new(GTK_EVENT_CONTROLLER_SCROLL_VERTICAL);
    gtk_event_controller_set_propagation_phase(sctrl, GTK_PHASE_CAPTURE);
    g_signal_connect(sctrl, "scroll-begin", G_CALLBACK(on_conv_scroll_begin), NULL);
    g_signal_connect(sctrl, "scroll-end", G_CALLBACK(on_conv_scroll_end), NULL);
    g_signal_connect(sctrl, "scroll", G_CALLBACK(on_conv_user_scroll), NULL);
    gtk_widget_add_controller(g_bounce.conv_scroll, sctrl);

    GtkWidget *vsb = gtk_scrolled_window_get_vscrollbar(GTK_SCROLLED_WINDOW(g_bounce.conv_scroll));
    if (vsb) {
        GtkGesture *sb_click = gtk_gesture_click_new();
        gtk_event_controller_set_propagation_phase(GTK_EVENT_CONTROLLER(sb_click), GTK_PHASE_CAPTURE);
        g_signal_connect(sb_click, "pressed", G_CALLBACK(on_conv_scrollbar_pressed), NULL);
        g_signal_connect(sb_click, "released", G_CALLBACK(on_conv_scrollbar_released), NULL);
        gtk_widget_add_controller(vsb, GTK_EVENT_CONTROLLER(sb_click));
    }

    GtkEventController *skctrl = gtk_event_controller_key_new();
    gtk_event_controller_set_propagation_phase(skctrl, GTK_PHASE_CAPTURE);
    g_signal_connect(skctrl, "key-pressed", G_CALLBACK(on_conv_scroll_key), NULL);
    gtk_widget_add_controller(g_bounce.conv_scroll, skctrl);

    g_bounce.conv_timeline_model = G_LIST_MODEL(g_object_new(BOUNCE_TYPE_TIMELINE_MODEL, NULL));
    g_bounce.conv_bound_slots = g_hash_table_new(g_direct_hash, g_direct_equal);
    GtkSelectionModel *sel = GTK_SELECTION_MODEL(gtk_no_selection_new(g_object_ref(g_bounce.conv_timeline_model)));
    GtkListItemFactory *factory = gtk_signal_list_item_factory_new();
    g_signal_connect(factory, "setup", G_CALLBACK(on_timeline_factory_setup), NULL);
    g_signal_connect(factory, "bind", G_CALLBACK(on_timeline_factory_bind), NULL);
    g_signal_connect(factory, "unbind", G_CALLBACK(on_timeline_factory_unbind), NULL);

    g_bounce.conv_list_view = gtk_list_view_new(sel, factory);
    gtk_widget_add_css_class(g_bounce.conv_list_view, "bounce-timeline-list");
    gtk_scrolled_window_set_child(GTK_SCROLLED_WINDOW(g_bounce.conv_scroll), g_bounce.conv_list_view);
    gtk_stack_add_named(GTK_STACK(g_bounce.conv_timeline_stack), g_bounce.conv_scroll, "list");

    GtkWidget *empty_box = gtk_box_new(GTK_ORIENTATION_VERTICAL, 6);
    gtk_widget_set_vexpand(empty_box, TRUE);
    gtk_widget_set_valign(empty_box, GTK_ALIGN_CENTER);
    gtk_widget_set_halign(empty_box, GTK_ALIGN_CENTER);
    g_bounce.conv_empty_title = gtk_label_new("");
    gtk_widget_add_css_class(g_bounce.conv_empty_title, "heading");
    g_bounce.conv_empty_sub = gtk_label_new("");
    gtk_widget_add_css_class(g_bounce.conv_empty_sub, "dim-label");
    gtk_box_append(GTK_BOX(empty_box), g_bounce.conv_empty_title);
    gtk_box_append(GTK_BOX(empty_box), g_bounce.conv_empty_sub);
    gtk_stack_add_named(GTK_STACK(g_bounce.conv_timeline_stack), empty_box, "empty");
    gtk_stack_set_visible_child_name(GTK_STACK(g_bounce.conv_timeline_stack), "empty");

    gtk_overlay_set_child(GTK_OVERLAY(overlay), g_bounce.conv_timeline_stack);

    g_autofree char *jlb = bounce_tr("conv_jump_to_bottom");
    g_bounce.conv_jump_btn = gtk_button_new();
    gtk_widget_add_css_class(g_bounce.conv_jump_btn, "flat");
    gtk_widget_add_css_class(g_bounce.conv_jump_btn, "bounce-jump-btn");
    GtkWidget *jump_ov = gtk_overlay_new();
    gtk_overlay_set_child(GTK_OVERLAY(jump_ov), bounce_jump_icon_new(46));
    g_bounce.conv_jump_badge = gtk_label_new("");
    gtk_widget_add_css_class(g_bounce.conv_jump_badge, "bounce-badge");
    gtk_widget_set_halign(g_bounce.conv_jump_badge, GTK_ALIGN_END);
    gtk_widget_set_valign(g_bounce.conv_jump_badge, GTK_ALIGN_START);
    gtk_widget_set_visible(g_bounce.conv_jump_badge, FALSE);
    gtk_overlay_add_overlay(GTK_OVERLAY(jump_ov), g_bounce.conv_jump_badge);
    gtk_button_set_child(GTK_BUTTON(g_bounce.conv_jump_btn), jump_ov);
    gtk_widget_set_halign(g_bounce.conv_jump_btn, GTK_ALIGN_END);
    gtk_widget_set_valign(g_bounce.conv_jump_btn, GTK_ALIGN_END);
    gtk_widget_set_margin_end(g_bounce.conv_jump_btn, 18);
    gtk_widget_set_margin_bottom(g_bounce.conv_jump_btn, 14);
    gtk_widget_set_visible(g_bounce.conv_jump_btn, FALSE);
    bounce_a11y_set_label(g_bounce.conv_jump_btn, jlb);
    gtk_widget_set_tooltip_text(g_bounce.conv_jump_btn, jlb);
    g_signal_connect(g_bounce.conv_jump_btn, "clicked", G_CALLBACK(on_jump_to_bottom), NULL);
    GtkEventController *jsctrl = gtk_event_controller_scroll_new(GTK_EVENT_CONTROLLER_SCROLL_VERTICAL);
    g_signal_connect(jsctrl, "scroll-begin", G_CALLBACK(on_conv_scroll_begin), NULL);
    g_signal_connect(jsctrl, "scroll-end", G_CALLBACK(on_conv_scroll_end), NULL);
    g_signal_connect(jsctrl, "scroll", G_CALLBACK(on_jump_btn_scroll), NULL);
    gtk_widget_add_controller(g_bounce.conv_jump_btn, jsctrl);
    gtk_overlay_add_overlay(GTK_OVERLAY(overlay), g_bounce.conv_jump_btn);

    gtk_box_append(GTK_BOX(root), overlay);

    // Typing indicator line
    g_bounce.conv_typing_label = gtk_label_new("");
    gtk_label_set_xalign(GTK_LABEL(g_bounce.conv_typing_label), 0.0f);
    gtk_label_set_ellipsize(GTK_LABEL(g_bounce.conv_typing_label), PANGO_ELLIPSIZE_END);
    gtk_label_set_max_width_chars(GTK_LABEL(g_bounce.conv_typing_label), 40);
    gtk_widget_add_css_class(g_bounce.conv_typing_label, "dim-label");
    gtk_widget_add_css_class(g_bounce.conv_typing_label, "caption");
    gtk_widget_set_margin_start(g_bounce.conv_typing_label, 14);
    gtk_widget_set_margin_end(g_bounce.conv_typing_label, 14);
    gtk_widget_set_margin_bottom(g_bounce.conv_typing_label, 4);
    gtk_widget_set_visible(g_bounce.conv_typing_label, FALSE);
    gtk_box_append(GTK_BOX(root), g_bounce.conv_typing_label);

    // Composer stack ("input" vs "disabled")
    g_bounce.conv_composer_stack = gtk_stack_new();

    GtkWidget *comp_outer = gtk_box_new(GTK_ORIENTATION_VERTICAL, 6);
    gtk_widget_add_css_class(comp_outer, "bounce-composer");

    g_bounce.conv_attach_strip = gtk_box_new(GTK_ORIENTATION_HORIZONTAL, 6);
    gtk_widget_set_visible(g_bounce.conv_attach_strip, FALSE);
    gtk_box_append(GTK_BOX(comp_outer), g_bounce.conv_attach_strip);

    GtkWidget *comp_row = gtk_box_new(GTK_ORIENTATION_HORIZONTAL, 8);

    // Growing message entry: starts at 1 line (GTK_POLICY_EXTERNAL avoids the ~44px
    // vertical scrollbar minimum height), grows up to 5 lines, then switches to
    // GTK_POLICY_AUTOMATIC so the scrollbar appears cleanly. Enter sends; Shift+Enter newline.
    GtkWidget *tv_scroll = gtk_scrolled_window_new();
    gtk_scrolled_window_set_policy(GTK_SCROLLED_WINDOW(tv_scroll), GTK_POLICY_NEVER, GTK_POLICY_EXTERNAL);
    gtk_scrolled_window_set_propagate_natural_height(GTK_SCROLLED_WINDOW(tv_scroll), TRUE);
    gtk_widget_set_hexpand(tv_scroll, TRUE);
    gtk_widget_set_vexpand(tv_scroll, FALSE);
    gtk_widget_set_valign(tv_scroll, GTK_ALIGN_CENTER);
    gtk_widget_add_css_class(tv_scroll, "bounce-composer-text");
    g_bounce.conv_composer_scroll = tv_scroll;

    g_bounce.conv_composer_view = gtk_text_view_new();
    gtk_text_view_set_wrap_mode(GTK_TEXT_VIEW(g_bounce.conv_composer_view), GTK_WRAP_WORD_CHAR);
    gtk_text_view_set_accepts_tab(GTK_TEXT_VIEW(g_bounce.conv_composer_view), FALSE);
    gtk_text_view_set_top_margin(GTK_TEXT_VIEW(g_bounce.conv_composer_view), 6);
    gtk_text_view_set_bottom_margin(GTK_TEXT_VIEW(g_bounce.conv_composer_view), 6);
    gtk_text_view_set_left_margin(GTK_TEXT_VIEW(g_bounce.conv_composer_view), 8);
    gtk_text_view_set_right_margin(GTK_TEXT_VIEW(g_bounce.conv_composer_view), 8);
    composer_apply_line_bounds(tv_scroll, g_bounce.conv_composer_view);
    g_signal_connect(g_bounce.conv_composer_view, "realize", G_CALLBACK(on_composer_realize), tv_scroll);

    g_autofree char *hint = bounce_tr("conv_message_hint");
    bounce_a11y_set_label(g_bounce.conv_composer_view, hint);
    GtkTextBuffer *buf = gtk_text_view_get_buffer(GTK_TEXT_VIEW(g_bounce.conv_composer_view));
    if (draft_text && draft_text[0]) {
        gtk_text_buffer_set_text(buf, draft_text, -1);
        GtkTextIter end_it;
        gtk_text_buffer_get_end_iter(buf, &end_it);
        gtk_text_buffer_place_cursor(buf, &end_it);
    }
    g_signal_connect(buf, "changed", G_CALLBACK(on_composer_buffer_changed), NULL);

    GtkEventController *kctrl = gtk_event_controller_key_new();
    g_signal_connect(kctrl, "key-pressed", G_CALLBACK(on_composer_key_pressed), NULL);
    gtk_widget_add_controller(g_bounce.conv_composer_view, kctrl);

    gtk_scrolled_window_set_child(GTK_SCROLLED_WINDOW(tv_scroll), g_bounce.conv_composer_view);
    gtk_box_append(GTK_BOX(comp_row), tv_scroll);

    // Attach button (+ icon on the right side of the entry; opens file dialog directly)
    GtkWidget *attach_btn = gtk_button_new_from_icon_name("list-add-symbolic");
    gtk_widget_add_css_class(attach_btn, "flat");
    g_autofree char *att_lbl = bounce_tr("conv_attach");
    bounce_a11y_set_label(attach_btn, att_lbl);
    gtk_widget_set_tooltip_text(attach_btn, att_lbl);
    gtk_widget_set_valign(attach_btn, GTK_ALIGN_END);
    g_signal_connect(attach_btn, "clicked", G_CALLBACK(on_attach_clicked), NULL);
    gtk_box_append(GTK_BOX(comp_row), attach_btn);

    gtk_box_append(GTK_BOX(comp_outer), comp_row);

    g_bounce.conv_char_count = gtk_label_new("");
    gtk_label_set_xalign(GTK_LABEL(g_bounce.conv_char_count), 1.0f);
    gtk_widget_add_css_class(g_bounce.conv_char_count, "caption");
    gtk_widget_set_visible(g_bounce.conv_char_count, FALSE);
    gtk_box_append(GTK_BOX(comp_outer), g_bounce.conv_char_count);
    update_char_counter(buf);

    GtkWidget *dis_box = gtk_box_new(GTK_ORIENTATION_HORIZONTAL, 0);
    gtk_widget_add_css_class(dis_box, "bounce-disabled-bar");
    g_bounce.conv_disabled_label = gtk_label_new(disabled_reason ? disabled_reason : "");
    gtk_widget_set_hexpand(g_bounce.conv_disabled_label, TRUE);
    gtk_label_set_wrap(GTK_LABEL(g_bounce.conv_disabled_label), TRUE);
    gtk_label_set_justify(GTK_LABEL(g_bounce.conv_disabled_label), GTK_JUSTIFY_CENTER);
    gtk_widget_add_css_class(g_bounce.conv_disabled_label, "dim-label");
    gtk_box_append(GTK_BOX(dis_box), g_bounce.conv_disabled_label);

    gtk_stack_add_named(GTK_STACK(g_bounce.conv_composer_stack), comp_outer, "input");
    gtk_stack_add_named(GTK_STACK(g_bounce.conv_composer_stack), dis_box, "disabled");
    gtk_stack_set_visible_child_name(GTK_STACK(g_bounce.conv_composer_stack),
                                     (disabled_reason && disabled_reason[0]) ? "disabled" : "input");

    gtk_box_append(GTK_BOX(root), g_bounce.conv_composer_stack);
    gtk_box_append(GTK_BOX(g_bounce.detail_box), root);

    if (g_bounce.is_narrow && !g_bounce.current_subview) {
        gtk_stack_set_visible_child_name(GTK_STACK(g_bounce.narrow_stack), "detail");
    }
    bounce_conv_focus_composer();
}

static gboolean composer_focus_idle_cb(gpointer data) {
    (void)data;
    if (!g_bounce.conv_composer_view || !GTK_IS_TEXT_VIEW(g_bounce.conv_composer_view)) {
        return G_SOURCE_REMOVE;
    }
    if (!g_bounce.conv_composer_stack ||
        g_strcmp0(gtk_stack_get_visible_child_name(GTK_STACK(g_bounce.conv_composer_stack)), "input") != 0) {
        return G_SOURCE_REMOVE;
    }
    if (g_bounce.current_subview != NULL) {
        return G_SOURCE_REMOVE;
    }
    if (g_bounce.modal_stack && g_bounce.modal_stack->len > 0) {
        return G_SOURCE_REMOVE;
    }
    if (gtk_widget_is_visible(g_bounce.conv_composer_view) &&
        gtk_widget_get_mapped(g_bounce.conv_composer_view)) {
        gtk_widget_grab_focus(g_bounce.conv_composer_view);
    }
    return G_SOURCE_REMOVE;
}

void bounce_conv_focus_composer(void) {
    if (!g_bounce.conv_composer_view || !g_bounce.conv_composer_stack) return;
    if (g_strcmp0(gtk_stack_get_visible_child_name(GTK_STACK(g_bounce.conv_composer_stack)), "input") != 0) {
        return;
    }
    g_idle_add(composer_focus_idle_cb, NULL);
}

// --- Timeline Rendering (virtualized GtkListView) ---

void bounce_conv_timeline_set_empty(const char *empty_title, const char *empty_subtitle) {
    if (g_bounce.conv_empty_title) {
        gtk_label_set_text(GTK_LABEL(g_bounce.conv_empty_title), empty_title ? empty_title : "");
    }
    if (g_bounce.conv_empty_sub) {
        gtk_label_set_text(GTK_LABEL(g_bounce.conv_empty_sub), empty_subtitle ? empty_subtitle : "");
    }
}

void bounce_conv_timeline_reset(guint count) {
    if (!g_bounce.conv_timeline_model) return;
    BounceTimelineModel *m = BOUNCE_TIMELINE_MODEL(g_bounce.conv_timeline_model);
    guint old = m->count;
    m->count = count;
    if (old > 0 || count > 0) {
        g_list_model_items_changed(g_bounce.conv_timeline_model, 0, old, count);
    }
}

void bounce_conv_timeline_prepend(guint added) {
    if (!g_bounce.conv_timeline_model || added == 0) return;
    BounceTimelineModel *m = BOUNCE_TIMELINE_MODEL(g_bounce.conv_timeline_model);
    if (g_bounce.conv_bound_slots && g_hash_table_size(g_bounce.conv_bound_slots) > 0) {
        GHashTable *shifted = g_hash_table_new(g_direct_hash, g_direct_equal);
        GHashTableIter iter;
        gpointer k, v;
        g_hash_table_iter_init(&iter, g_bounce.conv_bound_slots);
        while (g_hash_table_iter_next(&iter, &k, &v)) {
            guint new_pos = GPOINTER_TO_UINT(k) + added;
            GtkWidget *slot = GTK_WIDGET(v);
            g_hash_table_insert(shifted, GUINT_TO_POINTER(new_pos), slot);
            g_object_set_data(G_OBJECT(slot), "bound-pos", GUINT_TO_POINTER(new_pos + 1));
        }
        g_hash_table_unref(g_bounce.conv_bound_slots);
        g_bounce.conv_bound_slots = shifted;
    }
    m->count += added;
    g_list_model_items_changed(g_bounce.conv_timeline_model, 0, 0, added);
}

void bounce_conv_timeline_splice(guint pos, guint removed, guint added) {
    if (!g_bounce.conv_timeline_model) return;
    BounceTimelineModel *m = BOUNCE_TIMELINE_MODEL(g_bounce.conv_timeline_model);
    if (pos > m->count) pos = m->count;
    if (removed > m->count - pos) removed = m->count - pos;
    guint new_count = m->count - removed + added;
    // If an insertion/removal before the tail shifts subsequent row positions,
    // notify GTK from pos to the end so every shifted item rebinds its new index.
    if (removed != added && pos + removed < m->count) {
        guint old_tail = m->count - pos;
        guint new_tail = new_count - pos;
        m->count = new_count;
        g_list_model_items_changed(g_bounce.conv_timeline_model, pos, old_tail, new_tail);
        return;
    }
    m->count = new_count;
    if (removed > 0 || added > 0) {
        g_list_model_items_changed(g_bounce.conv_timeline_model, pos, removed, added);
    }
}

void bounce_conv_timeline_rebind(guint pos) {
    if (!g_bounce.conv_bound_slots) return;
    GtkWidget *slot = g_hash_table_lookup(g_bounce.conv_bound_slots, GUINT_TO_POINTER(pos));
    if (!slot) return;
    bounce_clear_box(slot);
    goBounceBindTimelineRow(pos, slot);
}

guint bounce_conv_timeline_get_n_items(void) {
    if (!g_bounce.conv_timeline_model) return 0;
    return g_list_model_get_n_items(g_bounce.conv_timeline_model);
}

typedef struct {
    char *msg_id;
    char *raw_text;
    int att_count;
} BubbleCtx;

static void bubble_ctx_free(gpointer p) {
    BubbleCtx *c = (BubbleCtx *)p;
    if (!c) return;
    g_free(c->msg_id);
    g_free(c->raw_text);
    g_free(c);
}

static void on_bubble_copy_text(GtkButton *btn, gpointer data) {
    GtkWidget *pop = g_object_get_data(G_OBJECT(btn), "popover");
    if (pop) gtk_popover_popdown(GTK_POPOVER(pop));
    BubbleCtx *c = (BubbleCtx *)data;
    if (c && c->raw_text) {
        bounce_gtk_copy_to_clipboard(c->raw_text, TRUE);
    }
}

static void on_save_attachment_folder_picked(GObject *src, GAsyncResult *res, gpointer data) {
    char *msg_id = (char *)data;
    g_autoptr(GError) err = NULL;
    g_autoptr(GFile) dir = gtk_file_dialog_select_folder_finish(GTK_FILE_DIALOG(src), res, &err);
    if (!err && dir) {
        g_autofree char *path = g_file_get_path(dir);
        if (path) {
            goBounceSaveMessageAttachments(msg_id, path);
        }
    }
    g_free(msg_id);
}

static void on_bubble_save_attachments(GtkButton *btn, gpointer data) {
    GtkWidget *pop = g_object_get_data(G_OBJECT(btn), "popover");
    if (pop) gtk_popover_popdown(GTK_POPOVER(pop));
    BubbleCtx *c = (BubbleCtx *)data;
    if (!c || !c->msg_id) return;
    GtkFileDialog *dlg = gtk_file_dialog_new();
    gtk_file_dialog_select_folder(dlg, GTK_WINDOW(g_bounce.window), NULL,
                                  on_save_attachment_folder_picked, g_strdup(c->msg_id));
    g_object_unref(dlg);
}

static void on_bubble_right_click(GtkGestureClick *g, int n_press, double x, double y, gpointer data) {
    (void)g; (void)n_press;
    GtkWidget *bubble = GTK_WIDGET(data);
    BubbleCtx *c = g_object_get_data(G_OBJECT(bubble), "bubble-ctx");
    if (!c) return;
    if ((!c->raw_text || !c->raw_text[0]) && c->att_count == 0) return;

    GtkWidget *pop = gtk_popover_new();
    gtk_widget_set_parent(pop, bubble);
    GdkRectangle rect = { (int)x, (int)y, 1, 1 };
    gtk_popover_set_pointing_to(GTK_POPOVER(pop), &rect);
    GtkWidget *vbox = gtk_box_new(GTK_ORIENTATION_VERTICAL, 2);

    if (c->raw_text && c->raw_text[0]) {
        g_autofree char *lbl = bounce_tr("conv_copy_text");
        GtkWidget *b = gtk_button_new_with_label(lbl);
        gtk_widget_add_css_class(b, "flat");
        g_object_set_data(G_OBJECT(b), "popover", pop);
        g_signal_connect(b, "clicked", G_CALLBACK(on_bubble_copy_text), c);
        gtk_box_append(GTK_BOX(vbox), b);
    }
    if (c->att_count > 0) {
        g_autofree char *lbl = bounce_tr(c->att_count > 1 ? "conv_save_attachments" : "conv_save_attachment");
        GtkWidget *b = gtk_button_new_with_label(lbl);
        gtk_widget_add_css_class(b, "flat");
        g_object_set_data(G_OBJECT(b), "popover", pop);
        g_signal_connect(b, "clicked", G_CALLBACK(on_bubble_save_attachments), c);
        gtk_box_append(GTK_BOX(vbox), b);
    }

    gtk_popover_set_child(GTK_POPOVER(pop), vbox);
    g_signal_connect(pop, "closed", G_CALLBACK(gtk_widget_unparent), NULL);
    gtk_popover_popup(GTK_POPOVER(pop));
}

static void on_read_more_clicked(GtkButton *btn, gpointer data) {
    (void)btn;
    const char *msg_id = (const char *)data;
    if (msg_id) goBounceOpenExpandedMessage((char *)msg_id);
}

static void on_sender_avatar_clicked(GtkButton *btn, gpointer data) {
    (void)btn;
    const char *uid = (const char *)data;
    if (uid) goBounceOpenMemberQuickCard((char *)uid);
}

typedef struct {
    char *msg_id;
    int index;
} ImageClickCtx;

static void image_click_ctx_free(gpointer p) {
    ImageClickCtx *c = (ImageClickCtx *)p;
    if (!c) return;
    g_free(c->msg_id);
    g_free(c);
}

static void on_image_clicked(GtkButton *btn, gpointer data) {
    (void)btn;
    ImageClickCtx *c = (ImageClickCtx *)data;
    if (c && c->msg_id) {
        goBounceOpenImageViewer(c->msg_id, c->index);
    }
}

static void on_video_play_clicked(GtkButton *btn, gpointer data) {
    (void)btn;
    const char *fid = (const char *)data;
    if (fid) goBounceOpenVideoPlayer((char *)fid);
}

static void on_file_save_dest_picked(GObject *src, GAsyncResult *res, gpointer data) {
    char *fid = (char *)data;
    g_autoptr(GError) err = NULL;
    g_autoptr(GFile) f = gtk_file_dialog_save_finish(GTK_FILE_DIALOG(src), res, &err);
    if (!err && f) {
        g_autofree char *path = g_file_get_path(f);
        if (path) {
            goBounceDownloadOrSaveFile(fid, path);
        }
    }
    g_free(fid);
}

static void on_file_download_clicked(GtkButton *btn, gpointer data) {
    const char *fid = (const char *)data;
    const char *fname = g_object_get_data(G_OBJECT(btn), "file-name");
    GtkFileDialog *dlg = gtk_file_dialog_new();
    if (fname && fname[0]) {
        gtk_file_dialog_set_initial_name(dlg, fname);
    }
    gtk_file_dialog_save(dlg, GTK_WINDOW(g_bounce.window), NULL, on_file_save_dest_picked, g_strdup(fid));
    g_object_unref(dlg);
}

static void on_file_cancel_clicked(GtkButton *btn, gpointer data) {
    (void)btn;
    const char *fid = (const char *)data;
    if (fid) goBounceCancelDownload((char *)fid);
}

// --- Aspect-preserving / extreme-center-crop image widget for chat bubbles ---

#define BOUNCE_TYPE_IMAGE_VIEW (bounce_image_view_get_type())
G_DECLARE_FINAL_TYPE(BounceImageView, bounce_image_view, BOUNCE, IMAGE_VIEW, GtkWidget)

struct _BounceImageView {
    GtkWidget parent_instance;
    GdkTexture *texture;
    int target_w;
    int target_h;
    int min_w;
    gboolean center_crop;
};

G_DEFINE_FINAL_TYPE(BounceImageView, bounce_image_view, GTK_TYPE_WIDGET)

static GtkSizeRequestMode bounce_image_view_get_request_mode(GtkWidget *widget) {
    (void)widget;
    return GTK_SIZE_REQUEST_HEIGHT_FOR_WIDTH;
}

static void bounce_image_view_measure(GtkWidget *widget, GtkOrientation orientation, int for_size,
                                      int *minimum, int *natural,
                                      int *minimum_baseline, int *natural_baseline) {
    BounceImageView *self = BOUNCE_IMAGE_VIEW(widget);
    if (minimum_baseline) *minimum_baseline = -1;
    if (natural_baseline) *natural_baseline = -1;

    if (orientation == GTK_ORIENTATION_HORIZONTAL) {
        *minimum = self->min_w;
        *natural = self->target_w;
    } else {
        int w = self->target_w;
        if (for_size > 0 && for_size < w) {
            w = for_size;
        }
        int h = self->target_h;
        if (self->target_w > 0 && w != self->target_w) {
            h = (int)((double)w * (double)self->target_h / (double)self->target_w + 0.5);
            if (h < 1) h = 1;
        }
        *minimum = h;
        *natural = h;
    }
}

static void bounce_image_view_snapshot(GtkWidget *widget, GtkSnapshot *snapshot) {
    BounceImageView *self = BOUNCE_IMAGE_VIEW(widget);
    int iw = gtk_widget_get_width(widget);
    int ih = gtk_widget_get_height(widget);
    if (!self->texture || iw <= 0 || ih <= 0) return;

    double width = (double)iw;
    double height = (double)ih;

    GskRoundedRect rr;
    graphene_rect_t bounds = GRAPHENE_RECT_INIT(0.0f, 0.0f, (float)width, (float)height);
    gsk_rounded_rect_init_from_rect(&rr, &bounds, 8.0f);
    gtk_snapshot_push_rounded_clip(snapshot, &rr);

    if (self->center_crop) {
        double tw = (double)gdk_texture_get_width(self->texture);
        double th = (double)gdk_texture_get_height(self->texture);
        if (tw > 0.0 && th > 0.0) {
            double sx = width / tw;
            double sy = height / th;
            double scale = sx > sy ? sx : sy;
            double dw = tw * scale;
            double dh = th * scale;
            double dx = (width - dw) / 2.0;
            double dy = (height - dh) / 2.0;
            graphene_rect_t dst = GRAPHENE_RECT_INIT((float)dx, (float)dy, (float)dw, (float)dh);
            gtk_snapshot_append_scaled_texture(snapshot, self->texture, GSK_SCALING_FILTER_TRILINEAR, &dst);
        }
    } else {
        gtk_snapshot_append_scaled_texture(snapshot, self->texture, GSK_SCALING_FILTER_TRILINEAR, &bounds);
    }

    gtk_snapshot_pop(snapshot);
}

static void bounce_image_view_dispose(GObject *obj) {
    BounceImageView *self = BOUNCE_IMAGE_VIEW(obj);
    g_clear_object(&self->texture);
    G_OBJECT_CLASS(bounce_image_view_parent_class)->dispose(obj);
}

static void bounce_image_view_class_init(BounceImageViewClass *klass) {
    GObjectClass *oc = G_OBJECT_CLASS(klass);
    GtkWidgetClass *wc = GTK_WIDGET_CLASS(klass);
    oc->dispose = bounce_image_view_dispose;
    wc->get_request_mode = bounce_image_view_get_request_mode;
    wc->measure = bounce_image_view_measure;
    wc->snapshot = bounce_image_view_snapshot;
}

static void bounce_image_view_init(BounceImageView *self) {
    self->texture = NULL;
    self->target_w = 1;
    self->target_h = 1;
    self->min_w = 1;
    self->center_crop = FALSE;
}

static GtkWidget *bounce_image_view_new(GdkTexture *tex, int target_w, int target_h,
                                        gboolean is_grid, gboolean center_crop) {
    BounceImageView *self = g_object_new(BOUNCE_TYPE_IMAGE_VIEW, NULL);
    self->texture = tex ? g_object_ref(tex) : NULL;
    self->target_w = target_w > 0 ? target_w : 1;
    self->target_h = target_h > 0 ? target_h : 1;
    int shrink_floor = is_grid ? 80 : 160;
    self->min_w = self->target_w < shrink_floor ? self->target_w : shrink_floor;
    self->center_crop = center_crop;
    return GTK_WIDGET(self);
}

static void bounce_compute_image_display_size(int src_w, int src_h, gboolean is_grid,
                                              int *out_w, int *out_h, gboolean *out_crop) {
    const int max_w = is_grid ? 186 : 378;
    const int max_h = is_grid ? 252 : 420;
    const int extreme_sq = is_grid ? 186 : 300;
    const int min_dim = 48;

    if (src_w <= 0 || src_h <= 0) {
        *out_w = extreme_sq;
        *out_h = extreme_sq;
        *out_crop = FALSE;
        return;
    }

    double ratio = (double)src_w / (double)src_h;
    if (ratio > 3.0 || ratio < (1.0 / 3.0)) {
        *out_w = extreme_sq;
        *out_h = extreme_sq;
        *out_crop = TRUE;
        return;
    }

    double w = (double)src_w;
    double h = (double)src_h;
    if (w > max_w || h > max_h) {
        double sx = (double)max_w / w;
        double sy = (double)max_h / h;
        double s = sx < sy ? sx : sy;
        w *= s;
        h *= s;
    }
    if (w < min_dim && h < min_dim) {
        double s = (double)min_dim / (w > h ? w : h);
        w *= s;
        h *= s;
    }
    int iw = (int)(w + 0.5);
    int ih = (int)(h + 0.5);
    if (iw < 1) iw = 1;
    if (ih < 1) ih = 1;
    *out_w = iw;
    *out_h = ih;
    *out_crop = FALSE;
}

void bounce_conv_populate_timeline_slot(GtkWidget *slot, const BounceTimelineRowData *r) {
    if (!slot || !r) return;

    if (r->show_date_pill && r->date_pill_text && r->date_pill_text[0]) {
        GtkWidget *pill = gtk_label_new(r->date_pill_text);
        gtk_widget_add_css_class(pill, "bounce-date-pill");
        gtk_widget_set_halign(pill, GTK_ALIGN_CENTER);
        gtk_box_append(GTK_BOX(slot), pill);
    }

    if (r->is_system) {
        GtkWidget *sys = gtk_label_new(r->text_raw ? r->text_raw : "");
        gtk_widget_add_css_class(sys, "bounce-sys-row");
        gtk_label_set_wrap(GTK_LABEL(sys), TRUE);
        gtk_label_set_wrap_mode(GTK_LABEL(sys), PANGO_WRAP_WORD_CHAR);
        gtk_label_set_max_width_chars(GTK_LABEL(sys), 60);
        gtk_label_set_justify(GTK_LABEL(sys), GTK_JUSTIFY_CENTER);
        gtk_label_set_xalign(GTK_LABEL(sys), 0.5f);
        gtk_widget_set_halign(sys, GTK_ALIGN_CENTER);
        gtk_box_append(GTK_BOX(slot), sys);
        return;
    }

    GtkWidget *row = gtk_box_new(GTK_ORIENTATION_HORIZONTAL, 6);
    gtk_widget_set_margin_top(row, r->merged_with_prev ? 1 : 6);
    gtk_widget_set_margin_bottom(row, r->merged_with_next ? 1 : 6);
    gtk_widget_set_margin_start(row, r->is_outgoing ? 60 : 0);
    gtk_widget_set_margin_end(row, r->is_outgoing ? 0 : 60);
    gtk_widget_set_halign(row, r->is_outgoing ? GTK_ALIGN_END : GTK_ALIGN_START);

    // Group sender avatar on left for incoming group messages, aligned to the
    // bottom of the last bubble in a consecutive run from the same sender.
    if (!r->is_outgoing && g_bounce.active_kind == BOUNCE_THREAD_GROUP) {
        if (!r->merged_with_next) {
            GtkWidget *av = bounce_avatar_new(32, r->author_initial, r->author_r, r->author_g, r->author_b,
                                              r->author_img, r->author_img_len, FALSE, FALSE, r->author_name);
            GtkWidget *av_btn = gtk_button_new();
            gtk_widget_add_css_class(av_btn, "flat");
            gtk_widget_add_css_class(av_btn, "bounce-avatar-btn");
            gtk_widget_set_valign(av_btn, GTK_ALIGN_END);
            gtk_button_set_child(GTK_BUTTON(av_btn), av);
            bounce_a11y_set_label(av_btn, r->author_name ? r->author_name : "");
            char *uid_copy = g_strdup(r->author_id ? r->author_id : "");
            g_object_set_data_full(G_OBJECT(av_btn), "author-uid", uid_copy, g_free);
            g_signal_connect(av_btn, "clicked", G_CALLBACK(on_sender_avatar_clicked), uid_copy);
            gtk_box_append(GTK_BOX(row), av_btn);
        } else {
            GtkWidget *spacer = gtk_box_new(GTK_ORIENTATION_HORIZONTAL, 0);
            gtk_widget_set_size_request(spacer, 32, 1);
            gtk_box_append(GTK_BOX(row), spacer);
        }
    }

    GtkWidget *bubble = gtk_box_new(GTK_ORIENTATION_VERTICAL, 6);
    gtk_widget_add_css_class(bubble, r->is_outgoing ? "bounce-bubble-out" : "bounce-bubble-in");
    if (!r->merged_with_prev && r->merged_with_next) {
        gtk_widget_add_css_class(bubble, "bounce-merge-top");
    } else if (r->merged_with_prev && r->merged_with_next) {
        gtk_widget_add_css_class(bubble, "bounce-merge-mid");
    } else if (r->merged_with_prev && !r->merged_with_next) {
        gtk_widget_add_css_class(bubble, "bounce-merge-bot");
    }
    if (r->pending) gtk_widget_add_css_class(bubble, "bounce-bubble-pending");

    // Separate image attachments (for 1-col or 2-col grid) vs videos/files
    int img_count = 0;
    int video_thumb_count = 0;
    for (int i = 0; i < r->attachment_count; i++) {
        if (r->attachments[i].is_image) img_count++;
        else if (r->attachments[i].is_video && r->attachments[i].downloaded) video_thumb_count++;
    }
    gboolean has_media = (img_count > 0 || video_thumb_count > 0);

    if (!r->is_outgoing && !r->merged_with_prev && g_bounce.active_kind == BOUNCE_THREAD_GROUP &&
        r->author_name && r->author_name[0]) {
        GtkWidget *an = gtk_label_new(r->author_name);
        gtk_label_set_xalign(GTK_LABEL(an), 0.0f);
        gtk_label_set_ellipsize(GTK_LABEL(an), PANGO_ELLIPSIZE_END);
        gtk_label_set_max_width_chars(GTK_LABEL(an), has_media ? 30 : 40);
        gtk_widget_add_css_class(an, "caption");
        PangoAttrList *attrs = pango_attr_list_new();
        pango_attr_list_insert(attrs, pango_attr_weight_new(PANGO_WEIGHT_BOLD));
        pango_attr_list_insert(attrs, pango_attr_foreground_new(
            (guint16)r->author_r * 257,
            (guint16)r->author_g * 257,
            (guint16)r->author_b * 257));
        gtk_label_set_attributes(GTK_LABEL(an), attrs);
        pango_attr_list_unref(attrs);
        gtk_box_append(GTK_BOX(bubble), an);
    }

    if (img_count > 0) {
        GtkWidget *grid = gtk_grid_new();
        gtk_grid_set_row_spacing(GTK_GRID(grid), 4);
        gtk_grid_set_column_spacing(GTK_GRID(grid), 4);
        int idx = 0;
        for (int i = 0; i < r->attachment_count; i++) {
            const BounceAttachmentData *a = &r->attachments[i];
            if (!a->is_image) continue;
            g_autoptr(GdkTexture) tex = NULL;
            int src_w = a->width;
            int src_h = a->height;
            if (a->thumb_bytes && a->thumb_len > 0) {
                tex = bounce_texture_from_bytes(a->thumb_bytes, a->thumb_len);
                if (tex) {
                    int tw = gdk_texture_get_width(tex);
                    int th = gdk_texture_get_height(tex);
                    if (tw > 0 && th > 0) {
                        src_w = tw;
                        src_h = th;
                    }
                }
            } else if (a->blurhash_rgba && a->bh_w > 0 && a->bh_h > 0) {
                tex = bounce_texture_from_rgba(a->blurhash_rgba, a->bh_w, a->bh_h);
            }
            int pw = 0, ph = 0;
            gboolean center_crop = FALSE;
            bounce_compute_image_display_size(src_w, src_h, img_count > 1, &pw, &ph, &center_crop);

            GtkWidget *pic = bounce_image_view_new(tex, pw, ph, img_count > 1, center_crop);

            GtkWidget *ibtn = gtk_button_new();
            gtk_widget_add_css_class(ibtn, "flat");
            gtk_widget_add_css_class(ibtn, "bounce-img-btn");
            gtk_widget_set_halign(ibtn, GTK_ALIGN_CENTER);
            gtk_widget_set_valign(ibtn, GTK_ALIGN_CENTER);
            gtk_button_set_child(GTK_BUTTON(ibtn), pic);
            g_autofree char *pl = bounce_tr("conv_photo");
            bounce_a11y_set_label(ibtn, a->name && a->name[0] ? a->name : pl);
            ImageClickCtx *ictx = g_new0(ImageClickCtx, 1);
            ictx->msg_id = g_strdup(r->id);
            ictx->index = idx;
            g_object_set_data_full(G_OBJECT(ibtn), "img-ctx", ictx, image_click_ctx_free);
            g_signal_connect(ibtn, "clicked", G_CALLBACK(on_image_clicked), ictx);
            gtk_grid_attach(GTK_GRID(grid), ibtn, idx % 2, idx / 2, 1, 1);
            idx++;
        }
        gtk_box_append(GTK_BOX(bubble), grid);
    }

    // Video & file attachment cards
    for (int i = 0; i < r->attachment_count; i++) {
        const BounceAttachmentData *a = &r->attachments[i];
        if (a->is_image) continue;

        if (a->is_video && a->downloaded) {
            g_autoptr(GdkTexture) tex = NULL;
            int src_w = a->width;
            int src_h = a->height;
            if (a->thumb_bytes && a->thumb_len > 0) {
                tex = bounce_texture_from_bytes(a->thumb_bytes, a->thumb_len);
                if (tex) {
                    int tw = gdk_texture_get_width(tex);
                    int th = gdk_texture_get_height(tex);
                    if (tw > 0 && th > 0) {
                        src_w = tw;
                        src_h = th;
                    }
                }
            }

            GtkWidget *ov = gtk_overlay_new();
            if (tex) {
                int pw = 0, ph = 0;
                gboolean center_crop = FALSE;
                bounce_compute_image_display_size(src_w, src_h, FALSE, &pw, &ph, &center_crop);
                GtkWidget *pic = bounce_image_view_new(tex, pw, ph, FALSE, center_crop);
                gtk_overlay_set_child(GTK_OVERLAY(ov), pic);
            } else {
                GtkWidget *ph_box = gtk_box_new(GTK_ORIENTATION_VERTICAL, 0);
                gtk_widget_add_css_class(ph_box, "bounce-video-placeholder");
                gtk_widget_set_size_request(ph_box, 260, 156);
                gtk_overlay_set_child(GTK_OVERLAY(ov), ph_box);
            }

            GtkWidget *play_badge = gtk_box_new(GTK_ORIENTATION_HORIZONTAL, 0);
            gtk_widget_add_css_class(play_badge, "bounce-video-play-badge");
            gtk_widget_set_halign(play_badge, GTK_ALIGN_CENTER);
            gtk_widget_set_valign(play_badge, GTK_ALIGN_CENTER);
            gtk_widget_set_can_target(play_badge, FALSE);
            GtkWidget *play_ic = gtk_image_new_from_icon_name("media-playback-start-symbolic");
            gtk_image_set_pixel_size(GTK_IMAGE(play_ic), 28);
            gtk_widget_set_hexpand(play_ic, TRUE);
            gtk_widget_set_vexpand(play_ic, TRUE);
            gtk_widget_set_halign(play_ic, GTK_ALIGN_CENTER);
            gtk_widget_set_valign(play_ic, GTK_ALIGN_CENTER);
            gtk_widget_set_margin_start(play_ic, 3);
            gtk_box_append(GTK_BOX(play_badge), play_ic);
            gtk_overlay_add_overlay(GTK_OVERLAY(ov), play_badge);

            GtkWidget *vbtn = gtk_button_new();
            gtk_widget_add_css_class(vbtn, "flat");
            gtk_widget_add_css_class(vbtn, "bounce-img-btn");
            gtk_widget_add_css_class(vbtn, "bounce-video-btn");
            gtk_widget_set_halign(vbtn, GTK_ALIGN_CENTER);
            gtk_widget_set_valign(vbtn, GTK_ALIGN_CENTER);
            gtk_widget_set_cursor_from_name(vbtn, "pointer");
            gtk_button_set_child(GTK_BUTTON(vbtn), ov);

            g_autofree char *pl = bounce_tr("conv_play_video");
            bounce_a11y_set_label(vbtn, (a->name && a->name[0]) ? a->name : pl);
            if (a->name && a->name[0]) {
                gtk_widget_set_tooltip_text(vbtn, a->name);
            }
            char *fid_copy = g_strdup(a->id ? a->id : "");
            g_object_set_data_full(G_OBJECT(vbtn), "file-id", fid_copy, g_free);
            g_signal_connect(vbtn, "clicked", G_CALLBACK(on_video_play_clicked), fid_copy);
            gtk_box_append(GTK_BOX(bubble), vbtn);
            continue;
        }

        GtkWidget *card = gtk_box_new(GTK_ORIENTATION_HORIZONTAL, 8);
        gtk_widget_add_css_class(card, "bounce-file-card");

        GtkWidget *ic = gtk_image_new_from_icon_name(a->is_video ? "media-playback-start-symbolic" : "text-x-generic-symbolic");
        gtk_box_append(GTK_BOX(card), ic);

        GtkWidget *info = gtk_box_new(GTK_ORIENTATION_VERTICAL, 2);
        gtk_widget_set_hexpand(info, TRUE);
        GtkWidget *fn = gtk_label_new(a->name ? a->name : "");
        gtk_label_set_xalign(GTK_LABEL(fn), 0.0f);
        gtk_label_set_ellipsize(GTK_LABEL(fn), PANGO_ELLIPSIZE_MIDDLE);
        gtk_label_set_max_width_chars(GTK_LABEL(fn), 28);
        GtkWidget *sz = gtk_label_new(a->size_str ? a->size_str : "");
        gtk_label_set_xalign(GTK_LABEL(sz), 0.0f);
        gtk_widget_add_css_class(sz, "bounce-meta");
        gtk_box_append(GTK_BOX(info), fn);
        gtk_box_append(GTK_BOX(info), sz);

        if (!a->downloaded && (a->wanted || (a->embedded && a->progress < 1.0))) {
            GtkWidget *pb = gtk_progress_bar_new();
            gtk_progress_bar_set_fraction(GTK_PROGRESS_BAR(pb), a->progress < 0 ? 0 : (a->progress > 1 ? 1 : a->progress));
            gtk_box_append(GTK_BOX(info), pb);
        }
        gtk_box_append(GTK_BOX(card), info);

        char *fid_copy = g_strdup(a->id ? a->id : "");
        g_object_set_data_full(G_OBJECT(card), "file-id", fid_copy, g_free);

        if (a->downloaded) {
            g_autofree char *sl = bounce_tr("action_save");
            GtkWidget *sbtn = gtk_button_new_with_label(sl);
            g_object_set_data_full(G_OBJECT(sbtn), "file-name", g_strdup(a->name ? a->name : "file"), g_free);
            g_signal_connect(sbtn, "clicked", G_CALLBACK(on_file_download_clicked), fid_copy);
            gtk_box_append(GTK_BOX(card), sbtn);
        } else if (a->embedded) {
            g_autofree char *rl = bounce_tr("conv_receiving");
            GtkWidget *rlbl = gtk_label_new(rl);
            gtk_widget_add_css_class(rlbl, "dim-label");
            gtk_box_append(GTK_BOX(card), rlbl);
        } else if (a->wanted) {
            g_autofree char *cl = bounce_tr("conv_cancel_download");
            GtkWidget *cbtn = gtk_button_new_with_label(cl);
            g_signal_connect(cbtn, "clicked", G_CALLBACK(on_file_cancel_clicked), fid_copy);
            gtk_box_append(GTK_BOX(card), cbtn);
        } else {
            g_autofree char *dl = bounce_tr("conv_download");
            GtkWidget *dbtn = gtk_button_new_with_label(dl);
            g_object_set_data_full(G_OBJECT(dbtn), "file-name", g_strdup(a->name ? a->name : "file"), g_free);
            g_signal_connect(dbtn, "clicked", G_CALLBACK(on_file_download_clicked), fid_copy);
            gtk_box_append(GTK_BOX(card), dbtn);
        }

        gtk_box_append(GTK_BOX(bubble), card);
    }

    // Message body text with safe http/https links
    if (r->text_markup && r->text_markup[0]) {
        GtkWidget *txt = gtk_label_new(NULL);
        gtk_label_set_markup(GTK_LABEL(txt), r->text_markup);
        gtk_label_set_xalign(GTK_LABEL(txt), 0.0f);
        gtk_label_set_wrap(GTK_LABEL(txt), TRUE);
        gtk_label_set_wrap_mode(GTK_LABEL(txt), PANGO_WRAP_WORD_CHAR);
        gtk_label_set_max_width_chars(GTK_LABEL(txt), has_media ? 44 : 58);
        gtk_label_set_selectable(GTK_LABEL(txt), TRUE);
        g_signal_connect(txt, "activate-link", G_CALLBACK(on_link_activated), NULL);
        gtk_box_append(GTK_BOX(bubble), txt);
    }

    if (r->truncated) {
        g_autofree char *rml = bounce_tr("readmore_read_more");
        GtkWidget *rm = gtk_button_new_with_label(rml);
        gtk_widget_add_css_class(rm, "flat");
        gtk_widget_set_halign(rm, GTK_ALIGN_START);
        char *mid = g_strdup(r->id ? r->id : "");
        g_object_set_data_full(G_OBJECT(rm), "msg-id", mid, g_free);
        g_signal_connect(rm, "clicked", G_CALLBACK(on_read_more_clicked), mid);
        gtk_box_append(GTK_BOX(bubble), rm);
    }

    // Footer metadata collapses onto the last bubble of a merged run (matches Android ChatBubble)
    if (!r->merged_with_next) {
        GtkWidget *meta = gtk_box_new(GTK_ORIENTATION_HORIZONTAL, 6);
        gtk_widget_set_halign(meta, GTK_ALIGN_END);

        if (r->expires) {
            g_autofree char *dl = bounce_tr("conv_disappearing");
            GtkWidget *dic = bounce_status_icon_new("disappears", 13, dl);
            if (dic) gtk_box_append(GTK_BOX(meta), dic);
        }
        if (r->time_str && r->time_str[0]) {
            GtkWidget *tl = gtk_label_new(r->time_str);
            gtk_widget_add_css_class(tl, "bounce-meta");
            if (r->full_time_str && r->full_time_str[0]) {
                gtk_widget_set_tooltip_text(tl, r->full_time_str);
            }
            gtk_box_append(GTK_BOX(meta), tl);
        }
        if (r->is_outgoing && r->delivery != BOUNCE_DELIVERY_NONE) {
            GtkWidget *dl = bounce_delivery_icon_new(r->delivery, 14, r->delivery_label);
            if (dl) gtk_box_append(GTK_BOX(meta), dl);
        }
        gtk_box_append(GTK_BOX(bubble), meta);
    }

    // Bubble right-click context menu
    BubbleCtx *bctx = g_new0(BubbleCtx, 1);
    bctx->msg_id = g_strdup(r->id ? r->id : "");
    bctx->raw_text = g_strdup(r->text_raw ? r->text_raw : "");
    bctx->att_count = r->attachment_count;
    g_object_set_data_full(G_OBJECT(bubble), "bubble-ctx", bctx, bubble_ctx_free);

    GtkGesture *rclick = gtk_gesture_click_new();
    gtk_gesture_single_set_button(GTK_GESTURE_SINGLE(rclick), GDK_BUTTON_SECONDARY);
    g_signal_connect(rclick, "pressed", G_CALLBACK(on_bubble_right_click), bubble);
    gtk_widget_add_controller(bubble, GTK_EVENT_CONTROLLER(rclick));

    // Composite accessible label for screen readers
    g_autofree char *a11y = g_strdup_printf("%s: %s %s %s",
                                            r->author_name ? r->author_name : "",
                                            r->text_raw ? r->text_raw : "",
                                            r->time_str ? r->time_str : "",
                                            r->delivery_label ? r->delivery_label : "");
    bounce_a11y_set_label(bubble, a11y);

    gtk_box_append(GTK_BOX(row), bubble);
    gtk_box_append(GTK_BOX(slot), row);
}

void bounce_conv_timeline_commit(gboolean scroll_bottom, int unread_below) {
    if (!g_bounce.conv_timeline_stack || !g_bounce.conv_timeline_model) return;
    guint n = g_list_model_get_n_items(g_bounce.conv_timeline_model);
    gtk_stack_set_visible_child_name(GTK_STACK(g_bounce.conv_timeline_stack),
                                     n > 0 ? "list" : "empty");

    gboolean was_at_bottom = g_bounce.conv_at_bottom;
    if (scroll_bottom) {
        g_bounce.conv_at_bottom = TRUE;
        g_bounce.conv_user_scrolled = FALSE;
    }
    if (n > 0 && g_bounce.conv_at_bottom && !g_bounce.conv_user_scrolled) {
        if (!was_at_bottom || (scroll_bottom && gtk_adjustment_get_upper(gtk_scrolled_window_get_vadjustment(GTK_SCROLLED_WINDOW(g_bounce.conv_scroll))) < 1.0)) {
            scroll_conv_jump_to_last();
        } else {
            scroll_conv_pin_vadj_bottom();
        }
    }
    if (g_bounce.conv_jump_btn) {
        conv_update_jump_btn_visibility();
        if (g_bounce.conv_jump_badge) {
            if (unread_below > 0) {
                g_autofree char *lbl = unread_below > 999
                    ? bounce_tr("thread_unread_overflow")
                    : g_strdup_printf("%d", unread_below);
                gtk_label_set_text(GTK_LABEL(g_bounce.conv_jump_badge), lbl);
                gtk_widget_set_visible(g_bounce.conv_jump_badge, TRUE);
            } else {
                gtk_widget_set_visible(g_bounce.conv_jump_badge, FALSE);
            }
        }
    }
}

// --- Group Invite Screen ---

typedef struct {
    char *group_id;
    GtkWidget *block_check;
    GtkWidget *dialog;
} RejectInviteCtx;

static void reject_invite_ctx_free(gpointer p) {
    RejectInviteCtx *c = (RejectInviteCtx *)p;
    if (!c) return;
    g_free(c->group_id);
    g_free(c);
}

static void on_invite_join_clicked(GtkButton *btn, gpointer data) {
    (void)btn;
    const char *gid = (const char *)data;
    if (gid) goBounceAcceptGroupInvite((char *)gid);
}

static void on_reject_dialog_confirm(GtkButton *btn, gpointer data) {
    (void)btn;
    RejectInviteCtx *c = (RejectInviteCtx *)data;
    gboolean block = gtk_check_button_get_active(GTK_CHECK_BUTTON(c->block_check));
    char *gid = g_strdup(c->group_id);
    bounce_modal_close(c->dialog);
    goBounceRejectGroupInvite(gid, block ? 1 : 0);
    g_free(gid);
}

static void on_reject_dialog_cancel(GtkButton *btn, gpointer data) {
    (void)btn;
    bounce_modal_close(GTK_WIDGET(data));
}

static void on_invite_reject_clicked(GtkButton *btn, gpointer data) {
    (void)btn;
    const char *gid = (const char *)data;
    g_autofree char *title = bounce_tr("group_invite_reject_title");
    g_autofree char *body = bounce_tr("group_invite_reject_body");
    g_autofree char *blk = bounce_tr("group_invite_block_permanently");
    g_autofree char *rej = bounce_tr("group_invite_reject");
    g_autofree char *can = bounce_tr("action_cancel");

    GtkWidget *win = bounce_modal_new(title, 400, 220, FALSE);
    GtkWidget *vbox = gtk_box_new(GTK_ORIENTATION_VERTICAL, 12);
    gtk_widget_set_margin_start(vbox, 18);
    gtk_widget_set_margin_end(vbox, 18);
    gtk_widget_set_margin_top(vbox, 18);
    gtk_widget_set_margin_bottom(vbox, 18);

    GtkWidget *blbl = gtk_label_new(body);
    gtk_label_set_wrap(GTK_LABEL(blbl), TRUE);
    gtk_label_set_xalign(GTK_LABEL(blbl), 0.0f);
    gtk_box_append(GTK_BOX(vbox), blbl);

    GtkWidget *chk = gtk_check_button_new_with_label(blk);
    gtk_box_append(GTK_BOX(vbox), chk);

    GtkWidget *btns = gtk_box_new(GTK_ORIENTATION_HORIZONTAL, 8);
    gtk_widget_set_halign(btns, GTK_ALIGN_END);
    GtkWidget *cbtn = gtk_button_new_with_label(can);
    g_signal_connect(cbtn, "clicked", G_CALLBACK(on_reject_dialog_cancel), win);
    GtkWidget *rbtn = gtk_button_new_with_label(rej);
    gtk_widget_add_css_class(rbtn, "destructive-action");

    RejectInviteCtx *ctx = g_new0(RejectInviteCtx, 1);
    ctx->group_id = g_strdup(gid);
    ctx->block_check = chk;
    ctx->dialog = win;
    g_object_set_data_full(G_OBJECT(win), "reject-ctx", ctx, reject_invite_ctx_free);
    g_signal_connect(rbtn, "clicked", G_CALLBACK(on_reject_dialog_confirm), ctx);

    gtk_box_append(GTK_BOX(btns), cbtn);
    gtk_box_append(GTK_BOX(btns), rbtn);
    gtk_box_append(GTK_BOX(vbox), btns);

    bounce_modal_set_child(win, vbox);
    bounce_modal_present(win);
}

void bounce_conv_show_group_invite(const char *group_id, const char *group_name,
                                   const char *invited_by_text,
                                   const char *avatar_initial, uint8_t r, uint8_t g, uint8_t b,
                                   const uint8_t *avatar_bytes, int avatar_len,
                                   const char **member_names, const gboolean *member_admins, int member_count,
                                   const char **invite_names, int invite_count) {
    conv_reset_scaffold_refs();
    g_bounce.active_kind = BOUNCE_THREAD_GROUP;
    g_free(g_bounce.active_thread_id);
    g_bounce.active_thread_id = g_strdup(group_id);
    g_bounce.detail_active = TRUE;

    bounce_clear_box(g_bounce.detail_box);

    GtkWidget *root = gtk_box_new(GTK_ORIENTATION_VERTICAL, 0);
    g_autofree char *inv_title = bounce_tr("group_invite_title");
    g_autofree char *back_lbl = bounce_tr("conv_back");
    if (g_bounce.is_narrow) {
        GtkWidget *hdr = bounce_subview_header(inv_title, back_lbl, G_CALLBACK(on_conv_back_clicked), NULL, NULL);
        gtk_box_append(GTK_BOX(root), hdr);
    }

    GtkWidget *col = gtk_box_new(GTK_ORIENTATION_VERTICAL, 14);
    GtkWidget *av = bounce_avatar_new(76, avatar_initial, r, g, b, avatar_bytes, avatar_len, FALSE, FALSE, group_name);
    gtk_widget_set_halign(av, GTK_ALIGN_CENTER);
    gtk_box_append(GTK_BOX(col), av);

    GtkWidget *gn = gtk_label_new(group_name ? group_name : "");
    gtk_label_set_xalign(GTK_LABEL(gn), 0.5f);
    gtk_label_set_ellipsize(GTK_LABEL(gn), PANGO_ELLIPSIZE_END);
    gtk_widget_set_hexpand(gn, TRUE);
    if (group_name && group_name[0]) gtk_widget_set_tooltip_text(gn, group_name);
    gtk_widget_add_css_class(gn, "bounce-locked-title");
    gtk_box_append(GTK_BOX(col), gn);

    GtkWidget *ib = gtk_label_new(invited_by_text ? invited_by_text : "");
    gtk_widget_add_css_class(ib, "dim-label");
    gtk_label_set_wrap(GTK_LABEL(ib), TRUE);
    gtk_label_set_wrap_mode(GTK_LABEL(ib), PANGO_WRAP_WORD_CHAR);
    gtk_label_set_justify(GTK_LABEL(ib), GTK_JUSTIFY_CENTER);
    gtk_box_append(GTK_BOX(col), ib);

    char *gid_copy = g_strdup(group_id);
    g_object_set_data_full(G_OBJECT(col), "inv-gid", gid_copy, g_free);

    GtkWidget *btns = gtk_box_new(GTK_ORIENTATION_HORIZONTAL, 10);
    gtk_widget_set_halign(btns, GTK_ALIGN_CENTER);
    g_autofree char *join_lbl = bounce_tr("group_invite_join");
    g_autofree char *rej_lbl = bounce_tr("group_invite_reject");
    GtkWidget *jbtn = gtk_button_new_with_label(join_lbl);
    gtk_widget_add_css_class(jbtn, "suggested-action");
    g_signal_connect(jbtn, "clicked", G_CALLBACK(on_invite_join_clicked), gid_copy);
    GtkWidget *rbtn = gtk_button_new_with_label(rej_lbl);
    gtk_widget_add_css_class(rbtn, "destructive-action");
    g_signal_connect(rbtn, "clicked", G_CALLBACK(on_invite_reject_clicked), gid_copy);
    gtk_box_append(GTK_BOX(btns), jbtn);
    gtk_box_append(GTK_BOX(btns), rbtn);
    gtk_box_append(GTK_BOX(col), btns);

    if (member_count > 0) {
        g_autofree char *mh = bounce_tr("group_invite_current_members");
        g_autofree char *adm = bounce_tr("group_info_admin");
        g_autofree char *msh = bounce_tr("threads_search");
        GtkWidget *sec = bounce_section_new(mh);
        GtkWidget *lb = bounce_listbox_new();
        for (int i = 0; i < member_count; i++) {
            GtkWidget *badge = NULL;
            if (member_admins[i]) {
                badge = gtk_label_new(adm);
                gtk_widget_add_css_class(badge, "bounce-badge-muted");
            }
            GtkWidget *mrow = bounce_action_row_new(member_names[i], NULL, badge, FALSE);
            bounce_row_ellipsize_title(mrow);
            gtk_list_box_append(GTK_LIST_BOX(lb), mrow);
        }
        gtk_box_append(GTK_BOX(sec), bounce_user_list_wrap(lb, member_count, 294, msh, NULL, NULL, NULL));
        gtk_box_append(GTK_BOX(col), sec);
    }

    if (invite_count > 0) {
        g_autofree char *ih = bounce_tr("group_invite_pending_invites");
        g_autofree char *ish = bounce_tr("threads_search");
        GtkWidget *sec = bounce_section_new(ih);
        GtkWidget *lb = bounce_listbox_new();
        for (int i = 0; i < invite_count; i++) {
            GtkWidget *irow = bounce_action_row_new(invite_names[i], NULL, NULL, FALSE);
            bounce_row_ellipsize_title(irow);
            gtk_list_box_append(GTK_LIST_BOX(lb), irow);
        }
        gtk_box_append(GTK_BOX(sec), bounce_user_list_wrap(lb, invite_count, 294, ish, NULL, NULL, NULL));
        gtk_box_append(GTK_BOX(col), sec);
    }

    gtk_box_append(GTK_BOX(root), bounce_clamped_scroll(col, 520));
    gtk_box_append(GTK_BOX(g_bounce.detail_box), root);

    if (g_bounce.is_narrow && !g_bounce.current_subview) {
        gtk_stack_set_visible_child_name(GTK_STACK(g_bounce.narrow_stack), "detail");
    }
}

// --- Expanded Message Dialog ---

static void on_expanded_copy(GtkButton *btn, gpointer data) {
    (void)btn;
    bounce_gtk_copy_to_clipboard((const char *)data, TRUE);
}

static void on_modal_close_btn(GtkButton *btn, gpointer data) {
    (void)btn;
    bounce_modal_close(GTK_WIDGET(data));
}

void bounce_show_expanded_message(const char *sender, const char *full_time,
                                  const char *raw_text, const char *markup) {
    g_autofree char *title = bounce_tr("readmore_dialog_title");
    GtkWidget *win = bounce_modal_new(title, 560, 520, FALSE);
    GtkWidget *vbox = gtk_box_new(GTK_ORIENTATION_VERTICAL, 10);
    gtk_widget_set_margin_start(vbox, 16);
    gtk_widget_set_margin_end(vbox, 16);
    gtk_widget_set_margin_top(vbox, 14);
    gtk_widget_set_margin_bottom(vbox, 14);

    GtkWidget *hdr = gtk_box_new(GTK_ORIENTATION_HORIZONTAL, 8);
    GtkWidget *sl = gtk_label_new(sender ? sender : "");
    gtk_widget_add_css_class(sl, "heading");
    gtk_widget_set_hexpand(sl, TRUE);
    gtk_label_set_xalign(GTK_LABEL(sl), 0.0f);
    gtk_label_set_ellipsize(GTK_LABEL(sl), PANGO_ELLIPSIZE_END);
    if (sender && sender[0]) gtk_widget_set_tooltip_text(sl, sender);
    GtkWidget *tl = gtk_label_new(full_time ? full_time : "");
    gtk_widget_add_css_class(tl, "dim-label");
    gtk_box_append(GTK_BOX(hdr), sl);
    gtk_box_append(GTK_BOX(hdr), tl);
    gtk_box_append(GTK_BOX(vbox), hdr);

    GtkWidget *scroll = gtk_scrolled_window_new();
    gtk_scrolled_window_set_policy(GTK_SCROLLED_WINDOW(scroll), GTK_POLICY_NEVER, GTK_POLICY_AUTOMATIC);
    gtk_widget_set_vexpand(scroll, TRUE);
    gtk_widget_set_hexpand(scroll, TRUE);
    GtkWidget *body = gtk_label_new(NULL);
    gtk_label_set_markup(GTK_LABEL(body), markup ? markup : "");
    gtk_label_set_wrap(GTK_LABEL(body), TRUE);
    gtk_label_set_wrap_mode(GTK_LABEL(body), PANGO_WRAP_WORD_CHAR);
    gtk_label_set_max_width_chars(GTK_LABEL(body), 64);
    gtk_widget_set_hexpand(body, TRUE);
    gtk_label_set_xalign(GTK_LABEL(body), 0.0f);
    gtk_label_set_yalign(GTK_LABEL(body), 0.0f);
    gtk_label_set_selectable(GTK_LABEL(body), TRUE);
    g_signal_connect(body, "activate-link", G_CALLBACK(on_link_activated), NULL);
    gtk_scrolled_window_set_child(GTK_SCROLLED_WINDOW(scroll), body);
    gtk_box_append(GTK_BOX(vbox), scroll);

    char *raw_copy = g_strdup(raw_text ? raw_text : "");
    g_object_set_data_full(G_OBJECT(win), "raw-copy", raw_copy, g_free);

    GtkWidget *btns = gtk_box_new(GTK_ORIENTATION_HORIZONTAL, 8);
    gtk_widget_set_halign(btns, GTK_ALIGN_END);
    g_autofree char *cp = bounce_tr("action_copy");
    g_autofree char *cl = bounce_tr("action_close");
    GtkWidget *cp_btn = gtk_button_new_with_label(cp);
    g_signal_connect(cp_btn, "clicked", G_CALLBACK(on_expanded_copy), raw_copy);
    GtkWidget *cl_btn = gtk_button_new_with_label(cl);
    g_signal_connect(cl_btn, "clicked", G_CALLBACK(on_modal_close_btn), win);
    gtk_box_append(GTK_BOX(btns), cp_btn);
    gtk_box_append(GTK_BOX(btns), cl_btn);
    gtk_box_append(GTK_BOX(vbox), btns);

    bounce_modal_set_child(win, vbox);
    bounce_modal_present(win);
}

// --- Image Viewer Overlay ---

typedef struct {
    GtkWidget *win;
    GtkWidget *pic;
    GtkWidget *count_lbl;
    GtkWidget *prev_btn;
    GtkWidget *next_btn;
    char **file_ids;
    char **names;
    int count;
    int index;
    double zoom;
} ImageViewerState;

static void iv_state_free(gpointer p) {
    ImageViewerState *st = (ImageViewerState *)p;
    if (!st) return;
    for (int i = 0; i < st->count; i++) {
        g_free(st->file_ids[i]);
        g_free(st->names[i]);
    }
    g_free(st->file_ids);
    g_free(st->names);
    g_free(st);
}

static void iv_load_current(ImageViewerState *st) {
    if (!st || st->index < 0 || st->index >= st->count) return;
    int len = 0;
    void *raw = goBounceGetFileBytes(st->file_ids[st->index], &len);
    if (raw && len > 0) {
        g_autoptr(GdkTexture) tex = bounce_texture_from_bytes((const uint8_t *)raw, len);
        if (tex) {
            gtk_picture_set_paintable(GTK_PICTURE(st->pic), GDK_PAINTABLE(tex));
            int tw = gdk_texture_get_width(tex);
            int th = gdk_texture_get_height(tex);
            if (st->zoom > 1.0 && tw > 0 && th > 0) {
                gtk_widget_set_size_request(st->pic, (int)(tw * st->zoom), (int)(th * st->zoom));
            } else {
                gtk_widget_set_size_request(st->pic, -1, -1);
            }
        }
        free(raw);
    }
    if (st->count > 1) {
        char *cstr = goBounceFormatPhotoCount(st->index + 1, st->count);
        gtk_label_set_text(GTK_LABEL(st->count_lbl), cstr);
        free(cstr);
    }
    gtk_widget_set_sensitive(st->prev_btn, st->index > 0);
    gtk_widget_set_sensitive(st->next_btn, st->index < st->count - 1);
}

static void on_iv_prev(GtkButton *b, gpointer data) {
    (void)b;
    ImageViewerState *st = (ImageViewerState *)data;
    if (st->index > 0) { st->index--; st->zoom = 1.0; iv_load_current(st); }
}

static void on_iv_next(GtkButton *b, gpointer data) {
    (void)b;
    ImageViewerState *st = (ImageViewerState *)data;
    if (st->index < st->count - 1) { st->index++; st->zoom = 1.0; iv_load_current(st); }
}

static void on_iv_zoom_in(GtkButton *b, gpointer data) {
    (void)b;
    ImageViewerState *st = (ImageViewerState *)data;
    if (st->zoom < 4.0) { st->zoom += 0.5; iv_load_current(st); }
}

static void on_iv_zoom_out(GtkButton *b, gpointer data) {
    (void)b;
    ImageViewerState *st = (ImageViewerState *)data;
    if (st->zoom > 1.0) { st->zoom -= 0.5; if (st->zoom < 1.0) st->zoom = 1.0; iv_load_current(st); }
}

static void on_iv_save_picked(GObject *src, GAsyncResult *res, gpointer data) {
    char *fid = (char *)data;
    g_autoptr(GError) err = NULL;
    g_autoptr(GFile) f = gtk_file_dialog_save_finish(GTK_FILE_DIALOG(src), res, &err);
    if (!err && f) {
        g_autofree char *path = g_file_get_path(f);
        if (path) goBounceDownloadOrSaveFile(fid, path);
    }
    g_free(fid);
}

static void on_iv_save(GtkButton *b, gpointer data) {
    (void)b;
    ImageViewerState *st = (ImageViewerState *)data;
    char *suggested = goBounceSuggestedImageName(st->file_ids[st->index], st->names[st->index]);
    GtkFileDialog *dlg = gtk_file_dialog_new();
    gtk_file_dialog_set_initial_name(dlg, suggested);
    free(suggested);
    gtk_file_dialog_save(dlg, GTK_WINDOW(st->win), NULL, on_iv_save_picked, g_strdup(st->file_ids[st->index]));
    g_object_unref(dlg);
}

static gboolean on_iv_key(GtkEventControllerKey *ctrl, guint keyval, guint kc, GdkModifierType mod, gpointer data) {
    (void)ctrl; (void)kc; (void)mod;
    ImageViewerState *st = (ImageViewerState *)data;
    if (keyval == GDK_KEY_Left) { on_iv_prev(NULL, st); return TRUE; }
    if (keyval == GDK_KEY_Right) { on_iv_next(NULL, st); return TRUE; }
    if (keyval == GDK_KEY_plus || keyval == GDK_KEY_equal) { on_iv_zoom_in(NULL, st); return TRUE; }
    if (keyval == GDK_KEY_minus) { on_iv_zoom_out(NULL, st); return TRUE; }
    return FALSE;
}

void bounce_show_image_viewer(const char *title, const char **file_ids, const char **names,
                              int count, int start_index) {
    if (count <= 0) return;
    GtkWidget *win = bounce_modal_new(title ? title : "", 820, 640, FALSE);
    ImageViewerState *st = g_new0(ImageViewerState, 1);
    st->win = win;
    st->count = count;
    st->index = (start_index >= 0 && start_index < count) ? start_index : 0;
    st->zoom = 1.0;
    st->file_ids = g_new0(char *, count);
    st->names = g_new0(char *, count);
    for (int i = 0; i < count; i++) {
        st->file_ids[i] = g_strdup(file_ids[i] ? file_ids[i] : "");
        st->names[i] = g_strdup(names[i] ? names[i] : "");
    }
    g_object_set_data_full(G_OBJECT(win), "iv-state", st, iv_state_free);

    GtkWidget *vbox = gtk_box_new(GTK_ORIENTATION_VERTICAL, 0);
    GtkWidget *bar = gtk_box_new(GTK_ORIENTATION_HORIZONTAL, 8);
    gtk_widget_add_css_class(bar, "bounce-subview-header");

    st->prev_btn = gtk_button_new_from_icon_name("go-previous-symbolic");
    st->next_btn = gtk_button_new_from_icon_name("go-next-symbolic");
    g_signal_connect(st->prev_btn, "clicked", G_CALLBACK(on_iv_prev), st);
    g_signal_connect(st->next_btn, "clicked", G_CALLBACK(on_iv_next), st);
    gtk_widget_set_visible(st->prev_btn, count > 1);
    gtk_widget_set_visible(st->next_btn, count > 1);

    st->count_lbl = gtk_label_new("");
    gtk_widget_set_hexpand(st->count_lbl, TRUE);

    GtkWidget *zout = gtk_button_new_from_icon_name("zoom-out-symbolic");
    GtkWidget *zin = gtk_button_new_from_icon_name("zoom-in-symbolic");
    g_signal_connect(zout, "clicked", G_CALLBACK(on_iv_zoom_out), st);
    g_signal_connect(zin, "clicked", G_CALLBACK(on_iv_zoom_in), st);

    g_autofree char *sl = bounce_tr("action_save");
    g_autofree char *cl = bounce_tr("action_close");
    GtkWidget *save_btn = gtk_button_new_with_label(sl);
    g_signal_connect(save_btn, "clicked", G_CALLBACK(on_iv_save), st);
    GtkWidget *close_btn = gtk_button_new_with_label(cl);
    g_signal_connect(close_btn, "clicked", G_CALLBACK(on_modal_close_btn), win);

    gtk_box_append(GTK_BOX(bar), st->prev_btn);
    gtk_box_append(GTK_BOX(bar), st->next_btn);
    gtk_box_append(GTK_BOX(bar), st->count_lbl);
    gtk_box_append(GTK_BOX(bar), zout);
    gtk_box_append(GTK_BOX(bar), zin);
    gtk_box_append(GTK_BOX(bar), save_btn);
    gtk_box_append(GTK_BOX(bar), close_btn);
    gtk_box_append(GTK_BOX(vbox), bar);

    GtkWidget *scroll = gtk_scrolled_window_new();
    gtk_widget_set_vexpand(scroll, TRUE);
    gtk_widget_set_hexpand(scroll, TRUE);
    st->pic = gtk_picture_new();
    gtk_picture_set_content_fit(GTK_PICTURE(st->pic), GTK_CONTENT_FIT_CONTAIN);
    gtk_scrolled_window_set_child(GTK_SCROLLED_WINDOW(scroll), st->pic);
    gtk_box_append(GTK_BOX(vbox), scroll);

    GtkEventController *kc = gtk_event_controller_key_new();
    g_signal_connect(kc, "key-pressed", G_CALLBACK(on_iv_key), st);
    gtk_widget_add_controller(win, kc);

    iv_load_current(st);
    bounce_modal_set_child(win, vbox);
    bounce_modal_present(win);
}

// --- Video Player Overlay (Encrypted Blob Streaming via BounceBlobStream) ---

typedef struct {
    GtkWidget *win;
    GtkWidget *card;
    GtkWidget *top_bar;
    GtkWidget *fs_revealer;
    GtkWidget *video;
    GtkWidget *err_bar;
    GtkMediaStream *mf;
    gboolean fullscreen;
    gboolean prev_win_fullscreen;
    guint hide_timer;
    double last_mx;
    double last_my;
} VideoPlayerState;

static void video_player_cancel_hide_timer(VideoPlayerState *st) {
    if (st && st->hide_timer != 0) {
        g_source_remove(st->hide_timer);
        st->hide_timer = 0;
    }
}

static gboolean video_player_hide_fs_bar_cb(gpointer data) {
    VideoPlayerState *st = (VideoPlayerState *)data;
    st->hide_timer = 0;
    if (st->fullscreen && st->fs_revealer && GTK_IS_REVEALER(st->fs_revealer) &&
        st->mf && gtk_media_stream_get_playing(st->mf)) {
        gtk_revealer_set_reveal_child(GTK_REVEALER(st->fs_revealer), FALSE);
    }
    return G_SOURCE_REMOVE;
}

static void video_player_reveal_fs_bar(VideoPlayerState *st) {
    if (!st || !st->fullscreen || !st->fs_revealer || !GTK_IS_REVEALER(st->fs_revealer)) return;
    gtk_revealer_set_reveal_child(GTK_REVEALER(st->fs_revealer), TRUE);
    video_player_cancel_hide_timer(st);
    if (st->mf && gtk_media_stream_get_playing(st->mf)) {
        st->hide_timer = g_timeout_add(2500, video_player_hide_fs_bar_cb, st);
    }
}

static void video_player_set_fullscreen(VideoPlayerState *st, gboolean fs) {
    if (!st || st->fullscreen == fs) return;
    st->fullscreen = fs;
    if (fs) {
        st->prev_win_fullscreen = g_bounce.window ? gtk_window_is_fullscreen(GTK_WINDOW(g_bounce.window)) : FALSE;
        gtk_widget_add_css_class(st->win, "bounce-video-fs-backdrop");
        if (st->card) {
            gtk_widget_add_css_class(st->card, "bounce-video-fs-card");
            gtk_widget_set_margin_start(st->card, 0);
            gtk_widget_set_margin_end(st->card, 0);
            gtk_widget_set_margin_top(st->card, 0);
            gtk_widget_set_margin_bottom(st->card, 0);
        }
        if (st->top_bar) gtk_widget_set_visible(st->top_bar, FALSE);
        if (st->fs_revealer) {
            gtk_widget_set_visible(st->fs_revealer, TRUE);
            video_player_reveal_fs_bar(st);
        }
        if (g_bounce.window) {
            gtk_window_fullscreen(GTK_WINDOW(g_bounce.window));
        }
    } else {
        video_player_cancel_hide_timer(st);
        gtk_widget_remove_css_class(st->win, "bounce-video-fs-backdrop");
        if (st->card) {
            gtk_widget_remove_css_class(st->card, "bounce-video-fs-card");
            gtk_widget_set_margin_start(st->card, 24);
            gtk_widget_set_margin_end(st->card, 24);
            gtk_widget_set_margin_top(st->card, 24);
            gtk_widget_set_margin_bottom(st->card, 24);
        }
        if (st->fs_revealer) {
            gtk_revealer_set_reveal_child(GTK_REVEALER(st->fs_revealer), FALSE);
            gtk_widget_set_visible(st->fs_revealer, FALSE);
        }
        if (st->top_bar) gtk_widget_set_visible(st->top_bar, TRUE);
        if (g_bounce.window && !st->prev_win_fullscreen) {
            gtk_window_unfullscreen(GTK_WINDOW(g_bounce.window));
        }
    }
}

static void video_player_toggle_play(VideoPlayerState *st) {
    if (!st || !st->mf) return;
    if (gtk_media_stream_get_playing(st->mf)) {
        gtk_media_stream_pause(st->mf);
    } else {
        if (gtk_media_stream_get_ended(st->mf)) {
            gtk_media_stream_seek(st->mf, 0);
        }
        gtk_media_stream_play(st->mf);
    }
}

static void on_video_media_error(GObject *media, GParamSpec *pspec, gpointer data) {
    (void)pspec;
    VideoPlayerState *st = (VideoPlayerState *)data;
    const GError *err = gtk_media_stream_get_error(GTK_MEDIA_STREAM(media));
    if (err && st && st->err_bar && GTK_IS_WIDGET(st->err_bar)) {
        gtk_widget_set_visible(st->err_bar, TRUE);
    }
}

static void on_video_media_playing(GObject *media, GParamSpec *pspec, gpointer data) {
    (void)media;
    (void)pspec;
    VideoPlayerState *st = (VideoPlayerState *)data;
    if (!st || !st->fullscreen) return;
    video_player_reveal_fs_bar(st);
}

static void on_video_toggle_fullscreen(GtkButton *b, gpointer data) {
    (void)b;
    VideoPlayerState *st = (VideoPlayerState *)data;
    if (st) video_player_set_fullscreen(st, !st->fullscreen);
}

static void on_video_window_fullscreen_notify(GObject *obj, GParamSpec *pspec, gpointer data) {
    (void)pspec;
    VideoPlayerState *st = (VideoPlayerState *)data;
    if (!st || !st->fullscreen) return;
    if (!gtk_window_is_fullscreen(GTK_WINDOW(obj))) {
        video_player_set_fullscreen(st, FALSE);
    }
}

static void on_video_surface_pressed(GtkGestureClick *gesture, int n_press,
                                     double x, double y, gpointer data) {
    (void)n_press;
    VideoPlayerState *st = (VideoPlayerState *)data;
    if (!st || !st->video || !st->mf) return;
    GtkWidget *picked = gtk_widget_pick(st->video, x, y, GTK_PICK_DEFAULT);
    if (picked) {
        if (GTK_IS_MEDIA_CONTROLS(picked) ||
            gtk_widget_get_ancestor(picked, GTK_TYPE_MEDIA_CONTROLS) != NULL ||
            GTK_IS_BUTTON(picked) ||
            gtk_widget_get_ancestor(picked, GTK_TYPE_BUTTON) != NULL ||
            GTK_IS_SCALE(picked) ||
            gtk_widget_get_ancestor(picked, GTK_TYPE_SCALE) != NULL ||
            GTK_IS_POPOVER(picked) ||
            gtk_widget_get_ancestor(picked, GTK_TYPE_POPOVER) != NULL) {
            return;
        }
    }
    video_player_toggle_play(st);
    gtk_widget_grab_focus(st->win);
    if (st->fullscreen) {
        video_player_reveal_fs_bar(st);
    }
    gtk_gesture_set_state(GTK_GESTURE(gesture), GTK_EVENT_SEQUENCE_CLAIMED);
}

static void on_video_motion(GtkEventControllerMotion *ctrl, double x, double y, gpointer data) {
    (void)ctrl;
    VideoPlayerState *st = (VideoPlayerState *)data;
    if (!st || !st->fullscreen) return;
    if (x == st->last_mx && y == st->last_my) return;
    st->last_mx = x;
    st->last_my = y;
    video_player_reveal_fs_bar(st);
}

static gboolean on_video_modal_escape(GtkWidget *modal) {
    VideoPlayerState *st = g_object_get_data(G_OBJECT(modal), "vid-state");
    if (st && st->fullscreen) {
        video_player_set_fullscreen(st, FALSE);
        return TRUE;
    }
    return FALSE;
}

static gboolean on_video_key_pressed(GtkEventControllerKey *ctrl, guint keyval,
                                     guint keycode, GdkModifierType state, gpointer data) {
    (void)ctrl; (void)keycode; (void)state;
    VideoPlayerState *st = (VideoPlayerState *)data;
    if (!st) return FALSE;
    if (keyval == GDK_KEY_Escape) {
        if (st->fullscreen) {
            video_player_set_fullscreen(st, FALSE);
            return TRUE;
        }
        return FALSE;
    }
    if (keyval == GDK_KEY_f || keyval == GDK_KEY_F || keyval == GDK_KEY_F11) {
        video_player_set_fullscreen(st, !st->fullscreen);
        return TRUE;
    }
    if (keyval == GDK_KEY_space) {
        GtkWidget *focus = g_bounce.window ? gtk_window_get_focus(GTK_WINDOW(g_bounce.window)) : NULL;
        if (!focus || !GTK_IS_BUTTON(focus)) {
            video_player_toggle_play(st);
            return TRUE;
        }
    }
    return FALSE;
}

static void video_player_state_free(gpointer p) {
    VideoPlayerState *st = (VideoPlayerState *)p;
    if (!st) return;
    video_player_cancel_hide_timer(st);
    if (g_bounce.window && GTK_IS_WINDOW(g_bounce.window)) {
        g_signal_handlers_disconnect_by_data(g_bounce.window, st);
        if (st->fullscreen && !st->prev_win_fullscreen) {
            gtk_window_unfullscreen(GTK_WINDOW(g_bounce.window));
        }
    }
    if (st->mf) {
        g_signal_handlers_disconnect_by_data(st->mf, st);
        gtk_media_stream_pause(st->mf);
        gtk_media_file_clear(GTK_MEDIA_FILE(st->mf));
        g_clear_object(&st->mf);
    }
    g_free(st);
}

static GtkWidget *video_player_build_bar(VideoPlayerState *st, const char *fname,
                                         char *fid_copy, gboolean is_fs_bar) {
    GtkWidget *bar = gtk_box_new(GTK_ORIENTATION_HORIZONTAL, 8);
    gtk_widget_add_css_class(bar, is_fs_bar ? "bounce-video-fs-bar" : "bounce-subview-header");

    GtkWidget *flbl = gtk_label_new(fname);
    gtk_label_set_xalign(GTK_LABEL(flbl), 0.0f);
    gtk_label_set_ellipsize(GTK_LABEL(flbl), PANGO_ELLIPSIZE_MIDDLE);
    gtk_widget_set_hexpand(flbl, TRUE);

    g_autofree char *sv = bounce_tr("video_save");
    g_autofree char *fs_lbl = bounce_tr(is_fs_bar ? "video_exit_fullscreen" : "video_fullscreen");
    g_autofree char *cl = bounce_tr("video_close");

    GtkWidget *save_btn = gtk_button_new_with_label(sv);
    if (is_fs_bar) gtk_widget_add_css_class(save_btn, "flat");
    g_object_set_data_full(G_OBJECT(save_btn), "file-name", g_strdup(fname), g_free);
    g_signal_connect(save_btn, "clicked", G_CALLBACK(on_file_download_clicked), fid_copy);

    GtkWidget *fs_btn = gtk_button_new_from_icon_name(is_fs_bar ? "view-restore-symbolic" : "view-fullscreen-symbolic");
    if (is_fs_bar) gtk_widget_add_css_class(fs_btn, "flat");
    gtk_widget_set_tooltip_text(fs_btn, fs_lbl);
    bounce_a11y_set_label(fs_btn, fs_lbl);
    g_signal_connect(fs_btn, "clicked", G_CALLBACK(on_video_toggle_fullscreen), st);

    GtkWidget *close_btn = gtk_button_new_with_label(cl);
    if (is_fs_bar) gtk_widget_add_css_class(close_btn, "flat");
    g_signal_connect(close_btn, "clicked", G_CALLBACK(on_modal_close_btn), st->win);

    gtk_box_append(GTK_BOX(bar), flbl);
    gtk_box_append(GTK_BOX(bar), save_btn);
    gtk_box_append(GTK_BOX(bar), fs_btn);
    gtk_box_append(GTK_BOX(bar), close_btn);
    return bar;
}

void bounce_show_video_player(const char *file_id, const char *filename,
                              uint64_t reader_handle, int64_t file_size) {
    g_autofree char *untitled = bounce_tr("video_untitled");
    const char *fname = (filename && filename[0]) ? filename : untitled;
    GtkWidget *win = bounce_modal_new(fname, 820, 580, FALSE);

    VideoPlayerState *st = g_new0(VideoPlayerState, 1);
    st->win = win;
    st->card = g_object_get_data(G_OBJECT(win), "modal-card");
    st->last_mx = -1.0;
    st->last_my = -1.0;

    char *fid_copy = g_strdup(file_id ? file_id : "");
    g_object_set_data_full(G_OBJECT(win), "vid-fid", fid_copy, g_free);
    g_object_set_data_full(G_OBJECT(win), "vid-state", st, video_player_state_free);
    g_object_set_data(G_OBJECT(win), "modal-escape-cb", (gpointer)on_video_modal_escape);

    GtkWidget *vbox = gtk_box_new(GTK_ORIENTATION_VERTICAL, 0);
    st->top_bar = video_player_build_bar(st, fname, fid_copy, FALSE);
    gtk_box_append(GTK_BOX(vbox), st->top_bar);

    g_autofree char *fail_t = bounce_tr("video_playback_failed");
    g_autofree char *fail_d = bounce_tr("video_playback_failed_detail");
    g_autofree char *fail_full = g_strdup_printf("%s — %s", fail_t, fail_d);
    st->err_bar = bounce_banner_new(BOUNCE_BANNER_ERROR, fail_full, NULL, NULL, NULL, FALSE, NULL, NULL);
    gtk_widget_set_visible(st->err_bar, FALSE);
    gtk_box_append(GTK_BOX(vbox), st->err_bar);

    GtkMediaStream *mf = gtk_media_file_new();
    GInputStream *stream = bounce_blob_stream_new(reader_handle, file_size);
    gtk_media_file_set_input_stream(GTK_MEDIA_FILE(mf), stream);
    g_object_unref(stream);
    st->mf = mf; // transfer owned ref to st
    g_signal_connect(mf, "notify::error", G_CALLBACK(on_video_media_error), st);
    g_signal_connect(mf, "notify::playing", G_CALLBACK(on_video_media_playing), st);

    GtkWidget *video = gtk_video_new_for_media_stream(mf);
    gtk_video_set_autoplay(GTK_VIDEO(video), TRUE);
    gtk_widget_set_vexpand(video, TRUE);
    gtk_widget_set_hexpand(video, TRUE);
    st->video = video;

    GtkGesture *click = gtk_gesture_click_new();
    gtk_gesture_single_set_button(GTK_GESTURE_SINGLE(click), GDK_BUTTON_PRIMARY);
    gtk_event_controller_set_propagation_phase(GTK_EVENT_CONTROLLER(click), GTK_PHASE_CAPTURE);
    g_signal_connect(click, "pressed", G_CALLBACK(on_video_surface_pressed), st);
    gtk_widget_add_controller(video, GTK_EVENT_CONTROLLER(click));

    GtkWidget *vid_overlay = gtk_overlay_new();
    gtk_widget_set_vexpand(vid_overlay, TRUE);
    gtk_widget_set_hexpand(vid_overlay, TRUE);
    gtk_overlay_set_child(GTK_OVERLAY(vid_overlay), video);

    GtkWidget *fs_rev = gtk_revealer_new();
    gtk_revealer_set_transition_type(GTK_REVEALER(fs_rev), GTK_REVEALER_TRANSITION_TYPE_SLIDE_DOWN);
    gtk_revealer_set_transition_duration(GTK_REVEALER(fs_rev), 160);
    gtk_revealer_set_reveal_child(GTK_REVEALER(fs_rev), FALSE);
    gtk_widget_set_valign(fs_rev, GTK_ALIGN_START);
    gtk_widget_set_halign(fs_rev, GTK_ALIGN_FILL);
    gtk_widget_set_visible(fs_rev, FALSE);
    gtk_revealer_set_child(GTK_REVEALER(fs_rev), video_player_build_bar(st, fname, fid_copy, TRUE));
    st->fs_revealer = fs_rev;
    gtk_overlay_add_overlay(GTK_OVERLAY(vid_overlay), fs_rev);

    GtkEventController *motion = gtk_event_controller_motion_new();
    g_signal_connect(motion, "motion", G_CALLBACK(on_video_motion), st);
    gtk_widget_add_controller(vid_overlay, motion);

    GtkEventController *kc = gtk_event_controller_key_new();
    gtk_event_controller_set_propagation_phase(kc, GTK_PHASE_CAPTURE);
    g_signal_connect(kc, "key-pressed", G_CALLBACK(on_video_key_pressed), st);
    gtk_widget_add_controller(win, kc);

    if (g_bounce.window && GTK_IS_WINDOW(g_bounce.window)) {
        g_signal_connect(g_bounce.window, "notify::fullscreened",
                         G_CALLBACK(on_video_window_fullscreen_notify), st);
    }

    gtk_box_append(GTK_BOX(vbox), vid_overlay);
    bounce_modal_set_child(win, vbox);
    bounce_modal_present(win);
}

// --- Group Member Quick Card ---

typedef struct {
    GtkWidget *win;
    char *uid;
    GtkWidget *avatar_slot;
    GtkWidget *name_lbl;
} MemberCardCtx;

static MemberCardCtx *g_active_member_card = NULL;

static void member_card_ctx_free(gpointer p) {
    MemberCardCtx *c = (MemberCardCtx *)p;
    if (!c) return;
    if (g_active_member_card == c) {
        g_active_member_card = NULL;
    }
    g_free(c->uid);
    g_free(c);
}

static void on_card_message(GtkButton *b, gpointer data) {
    (void)b;
    GtkWidget *win = GTK_WIDGET(data);
    MemberCardCtx *c = g_object_get_data(G_OBJECT(win), "card-ctx");
    if (!c || !c->uid) return;
    char *uid = g_strdup(c->uid);
    bounce_modal_close(win);
    goBounceOpenThread((int)BOUNCE_THREAD_DM, uid);
    g_free(uid);
}

static void on_card_details(GtkButton *b, gpointer data) {
    (void)b;
    GtkWidget *win = GTK_WIDGET(data);
    MemberCardCtx *c = g_object_get_data(G_OBJECT(win), "card-ctx");
    if (!c || !c->uid) return;
    char *uid = g_strdup(c->uid);
    bounce_modal_close(win);
    goBounceOpenContactProfile(uid);
    g_free(uid);
}

static void on_card_avatar_photo(GtkButton *b, gpointer data) {
    (void)b;
    const char *uid = (const char *)data;
    if (uid) goBounceOpenUserAvatarViewer((char *)uid);
}

static void member_card_populate_avatar(MemberCardCtx *c, const char *display_name,
                                        const char *initial, uint8_t r, uint8_t g, uint8_t b,
                                        const uint8_t *avatar_bytes, int avatar_len, gboolean has_photo) {
    if (!c || !c->avatar_slot) return;
    bounce_clear_box(c->avatar_slot);
    GtkWidget *av = bounce_avatar_new(72, initial, r, g, b, avatar_bytes, avatar_len, FALSE, FALSE, display_name);
    if (has_photo) {
        GtkWidget *abtn = gtk_button_new();
        gtk_widget_add_css_class(abtn, "flat");
        gtk_widget_set_halign(abtn, GTK_ALIGN_CENTER);
        gtk_button_set_child(GTK_BUTTON(abtn), av);
        g_signal_connect(abtn, "clicked", G_CALLBACK(on_card_avatar_photo), c->uid);
        gtk_box_append(GTK_BOX(c->avatar_slot), abtn);
    } else {
        gtk_widget_set_halign(av, GTK_ALIGN_CENTER);
        gtk_box_append(GTK_BOX(c->avatar_slot), av);
    }
}

const char *bounce_member_card_get_uid(void) {
    if (!g_active_member_card || !g_active_member_card->uid) return NULL;
    return g_active_member_card->uid;
}

void bounce_member_card_update(const char *user_id, const char *display_name,
                               const char *initial, uint8_t r, uint8_t g, uint8_t b,
                               const uint8_t *avatar_bytes, int avatar_len, gboolean has_photo) {
    MemberCardCtx *c = g_active_member_card;
    if (!c || !c->win || !c->uid || !user_id || strcmp(c->uid, user_id) != 0) return;
    bounce_modal_set_title(c->win, display_name ? display_name : "");
    if (c->name_lbl && GTK_IS_LABEL(c->name_lbl)) {
        gtk_label_set_text(GTK_LABEL(c->name_lbl), display_name ? display_name : "");
        gtk_widget_set_tooltip_text(c->name_lbl, (display_name && display_name[0]) ? display_name : NULL);
    }
    member_card_populate_avatar(c, display_name, initial, r, g, b, avatar_bytes, avatar_len, has_photo);
}

void bounce_show_member_quick_card(const char *user_id, const char *display_name,
                                   const char *initial, uint8_t r, uint8_t g, uint8_t b,
                                   const uint8_t *avatar_bytes, int avatar_len, gboolean has_photo) {
    GtkWidget *win = bounce_modal_new(display_name ? display_name : "", 320, 260, FALSE);
    MemberCardCtx *c = g_new0(MemberCardCtx, 1);
    c->win = win;
    c->uid = g_strdup(user_id ? user_id : "");
    g_active_member_card = c;
    g_object_set_data_full(G_OBJECT(win), "card-ctx", c, member_card_ctx_free);

    GtkWidget *vbox = gtk_box_new(GTK_ORIENTATION_VERTICAL, 12);
    gtk_widget_set_margin_start(vbox, 20);
    gtk_widget_set_margin_end(vbox, 20);
    gtk_widget_set_margin_top(vbox, 20);
    gtk_widget_set_margin_bottom(vbox, 20);
    gtk_widget_set_halign(vbox, GTK_ALIGN_FILL);

    c->avatar_slot = gtk_box_new(GTK_ORIENTATION_VERTICAL, 0);
    gtk_widget_set_halign(c->avatar_slot, GTK_ALIGN_CENTER);
    member_card_populate_avatar(c, display_name, initial, r, g, b, avatar_bytes, avatar_len, has_photo);
    gtk_box_append(GTK_BOX(vbox), c->avatar_slot);

    c->name_lbl = gtk_label_new(display_name ? display_name : "");
    gtk_label_set_xalign(GTK_LABEL(c->name_lbl), 0.5f);
    gtk_label_set_ellipsize(GTK_LABEL(c->name_lbl), PANGO_ELLIPSIZE_END);
    gtk_label_set_max_width_chars(GTK_LABEL(c->name_lbl), 28);
    gtk_widget_set_hexpand(c->name_lbl, TRUE);
    if (display_name && display_name[0]) gtk_widget_set_tooltip_text(c->name_lbl, display_name);
    gtk_widget_add_css_class(c->name_lbl, "title-4");
    gtk_box_append(GTK_BOX(vbox), c->name_lbl);

    GtkWidget *btns = gtk_box_new(GTK_ORIENTATION_HORIZONTAL, 10);
    gtk_widget_set_halign(btns, GTK_ALIGN_CENTER);
    g_autofree char *ml = bounce_tr("user_card_message");
    g_autofree char *dl = bounce_tr("user_card_details");
    GtkWidget *mbtn = gtk_button_new_with_label(ml);
    gtk_widget_add_css_class(mbtn, "suggested-action");
    g_signal_connect(mbtn, "clicked", G_CALLBACK(on_card_message), win);
    GtkWidget *dbtn = gtk_button_new_with_label(dl);
    g_signal_connect(dbtn, "clicked", G_CALLBACK(on_card_details), win);
    gtk_box_append(GTK_BOX(btns), mbtn);
    gtk_box_append(GTK_BOX(btns), dbtn);
    gtk_box_append(GTK_BOX(vbox), btns);

    bounce_modal_set_child(win, vbox);
    bounce_modal_present(win);
}

gboolean bounce_smoke_conv_has_scaffold(void) {
    return g_bounce.conv_root != NULL && g_bounce.conv_timeline_model != NULL;
}

char *bounce_smoke_member_card_name(void) {
    if (!g_active_member_card || !g_active_member_card->name_lbl) return NULL;
    return g_strdup(gtk_label_get_text(GTK_LABEL(g_active_member_card->name_lbl)));
}

int bounce_smoke_check_image_sizing(void) {
    int w = 0, h = 0;
    gboolean crop = FALSE;

    // 16:9 landscape -> capped at 378w, exact aspect ratio, no crop
    bounce_compute_image_display_size(1920, 1080, FALSE, &w, &h, &crop);
    if (w != 378 || h != 213 || crop) return 70;

    // 9:16 portrait -> capped at 420h, exact aspect ratio, no crop
    bounce_compute_image_display_size(1080, 1920, FALSE, &w, &h, &crop);
    if (w != 236 || h != 420 || crop) return 71;

    // 3:1 boundary -> exact aspect ratio, no crop
    bounce_compute_image_display_size(900, 300, FALSE, &w, &h, &crop);
    if (w != 378 || h != 126 || crop) return 72;

    // Extreme wide (> 3:1) -> center-cropped square
    bounce_compute_image_display_size(1200, 200, FALSE, &w, &h, &crop);
    if (w != 300 || h != 300 || !crop) return 73;

    // Extreme tall (< 1:3) -> center-cropped square
    bounce_compute_image_display_size(200, 1200, FALSE, &w, &h, &crop);
    if (w != 300 || h != 300 || !crop) return 74;

    // Small image -> preserves native size without upscaling
    bounce_compute_image_display_size(150, 100, FALSE, &w, &h, &crop);
    if (w != 150 || h != 100 || crop) return 75;

    // Multi-image grid tiles
    bounce_compute_image_display_size(1920, 1080, TRUE, &w, &h, &crop);
    if (w != 186 || h != 105 || crop) return 76;
    bounce_compute_image_display_size(1200, 200, TRUE, &w, &h, &crop);
    if (w != 186 || h != 186 || !crop) return 77;

    // Verify BounceImageView supports shrinking horizontally while reporting exact height-for-width
    uint8_t px[4] = { 200, 80, 40, 255 };
    g_autoptr(GdkTexture) sample_tex = bounce_texture_from_rgba(px, 1, 1);
    GtkWidget *pic = bounce_image_view_new(sample_tex, 378, 213, FALSE, FALSE);
    g_object_ref_sink(pic);
    int min_w = 0, nat_w = 0, min_h = 0, nat_h = 0, narrow_min_h = 0, narrow_nat_h = 0;
    gtk_widget_measure(pic, GTK_ORIENTATION_HORIZONTAL, -1, &min_w, &nat_w, NULL, NULL);
    gtk_widget_measure(pic, GTK_ORIENTATION_VERTICAL, 378, &min_h, &nat_h, NULL, NULL);
    gtk_widget_measure(pic, GTK_ORIENTATION_VERTICAL, 200, &narrow_min_h, &narrow_nat_h, NULL, NULL);
    g_object_unref(pic);
    if (min_w != 160 || nat_w != 378 || min_h != 213 || nat_h != 213) return 78;
    if (narrow_min_h != 113 || narrow_nat_h != 113) return 82;

    // Verify opposite-side margins on outgoing vs incoming message rows
    GtkWidget *slot = gtk_box_new(GTK_ORIENTATION_VERTICAL, 0);
    g_object_ref_sink(slot);
    BounceTimelineRowData out_r = {0};
    out_r.id = "m1"; out_r.is_outgoing = TRUE; out_r.text_markup = "hi";
    bounce_conv_populate_timeline_slot(slot, &out_r);
    GtkWidget *out_row = gtk_widget_get_first_child(slot);
    if (!out_row || gtk_widget_get_margin_start(out_row) != 60 || gtk_widget_get_margin_end(out_row) != 0) {
        g_object_unref(slot);
        return 79;
    }
    bounce_clear_box(slot);
    BounceTimelineRowData in_r = {0};
    in_r.id = "m2"; in_r.is_outgoing = FALSE; in_r.text_markup = "hi";
    bounce_conv_populate_timeline_slot(slot, &in_r);
    GtkWidget *in_row = gtk_widget_get_first_child(slot);
    if (!in_row || gtk_widget_get_margin_start(in_row) != 0 || gtk_widget_get_margin_end(in_row) != 60) {
        g_object_unref(slot);
        return 80;
    }

    // Verify image bubble row reports non-collapsed minimum height at both wide (600px) and narrow (320px) widths
    bounce_clear_box(slot);
    BounceAttachmentData att = {0};
    att.id = "f1"; att.name = "photo.png"; att.is_image = TRUE; att.width = 1920; att.height = 1080;
    BounceTimelineRowData img_r = {0};
    img_r.id = "m3"; img_r.is_outgoing = TRUE; img_r.attachments = &att; img_r.attachment_count = 1;
    bounce_conv_populate_timeline_slot(slot, &img_r);
    int smin_w = 0, snat_w = 0, smin_h = 0, snat_h = 0, nmin_h = 0, nnat_h = 0;
    gtk_widget_measure(slot, GTK_ORIENTATION_HORIZONTAL, -1, &smin_w, &snat_w, NULL, NULL);
    gtk_widget_measure(slot, GTK_ORIENTATION_VERTICAL, 600, &smin_h, &snat_h, NULL, NULL);
    gtk_widget_measure(slot, GTK_ORIENTATION_VERTICAL, 320, &nmin_h, &nnat_h, NULL, NULL);
    if (smin_w > 280 || snat_w < 430 || snat_w > 500 || smin_h < 213 || nmin_h < 120) {
        g_object_unref(slot);
        return 81;
    }
    g_object_unref(slot);
    return 0;
}
