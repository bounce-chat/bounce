//go:build (linux && !android) || freebsd || openbsd

#include "c_ui.h"
#include "_cgo_export.h"
#include <stdlib.h>
#include <string.h>

BounceApp g_bounce = {0};

char *bounce_tr(const char *key) {
    return goBounceTr((char *)(key ? key : ""));
}

// Theme-safe CSS relying exclusively on GTK named colors so Bounce inherits
// native themes across GNOME, KDE Breeze-GTK, Xfce Greybird, LXQt, and HighContrast.
static const char *BOUNCE_CSS =
    ".bounce-section { margin-top: 8px; margin-bottom: 12px; }\n"
    ".bounce-section-heading { font-weight: 700; margin-bottom: 4px; }\n"
    ".boxed-list { border: 1px solid @borders; border-radius: 10px; background-color: @theme_base_color; }\n"
    ".boxed-list > row { border-bottom: 1px solid alpha(@borders, 0.55); }\n"
    ".boxed-list > row:last-child { border-bottom: none; }\n"
    ".bounce-user-scroll-box { border: 1px solid @borders; border-radius: 10px; background-color: @theme_base_color; }\n"
    ".bounce-user-scroll-box .boxed-list { border: none; border-radius: 0; background-color: transparent; }\n"
    ".bounce-row-title { font-weight: 500; }\n"
    ".bounce-subview-header { padding: 8px 12px; border-bottom: 1px solid @borders; background-color: @theme_bg_color; }\n"
    ".bounce-sidebar { border-right: 1px solid @borders; background-color: @theme_bg_color; }\n"
    ".bounce-sidebar-footer { padding: 8px 10px; border-top: 1px solid @borders; background-color: @theme_bg_color; }\n"
    ".bounce-banner { padding: 8px 12px; border-bottom: 1px solid @borders; }\n"
    ".bounce-banner-info { background-color: alpha(@theme_selected_bg_color, 0.14); color: @theme_fg_color; }\n"
    ".bounce-banner-warning { background-color: alpha(@warning_color, 0.20); color: @theme_fg_color; }\n"
    ".bounce-banner-error { background-color: alpha(@error_color, 0.22); color: @theme_fg_color; font-weight: 600; }\n"
    ".bounce-toast { background-color: @theme_fg_color; color: @theme_bg_color; border-radius: 999px; padding: 8px 18px; margin-bottom: 24px; box-shadow: 0 3px 10px alpha(black, 0.28); }\n"
    ".bounce-badge { background-color: @theme_selected_bg_color; color: @theme_selected_fg_color; border-radius: 999px; padding: 1px 7px; font-size: 0.8em; font-weight: 700; }\n"
    ".bounce-badge-muted { background-color: alpha(@theme_fg_color, 0.14); color: @theme_fg_color; border-radius: 999px; padding: 1px 7px; font-size: 0.78em; }\n"
    ".bounce-badge-danger { background-color: alpha(@error_color, 0.20); color: @error_color; border-radius: 999px; padding: 1px 7px; font-size: 0.78em; font-weight: 600; }\n"
    "list.bounce-thread-list { background-color: transparent; padding: 4px 0; }\n"
    "list.bounce-thread-list > row.bounce-thread-row { padding: 8px 10px; border-radius: 8px; margin: 2px 6px; color: @theme_fg_color; }\n"
    "list.bounce-thread-list > row.bounce-thread-row:hover { background-color: alpha(@theme_fg_color, 0.05); }\n"
    "list.bounce-thread-list > row.bounce-thread-row:selected { background-color: alpha(@theme_fg_color, 0.09); color: @theme_fg_color; }\n"
    "list.bounce-thread-list > row.bounce-thread-row:selected:hover { background-color: alpha(@theme_fg_color, 0.12); color: @theme_fg_color; }\n"
    "list.bounce-thread-list > row.bounce-thread-row:selected label { color: inherit; }\n"
    ".bounce-date-pill { background-color: alpha(@theme_fg_color, 0.09); border-radius: 999px; padding: 3px 12px; font-size: 0.82em; margin: 8px 0; }\n"
    ".bounce-sys-row { padding: 4px 12px; font-size: 0.85em; opacity: 0.78; }\n"
    "listview.bounce-timeline-list { background-color: transparent; padding: 10px 8px 0 8px; }\n"
    "listview.bounce-timeline-list > row { background-color: transparent; padding: 0; margin: 0; border: none; outline: none; }\n"
    "listview.bounce-timeline-list > row:hover,\n"
    "listview.bounce-timeline-list > row:selected,\n"
    "listview.bounce-timeline-list > row:focus { background-color: transparent; }\n"
    ".bounce-avatar-btn { padding: 0; min-width: 0; min-height: 0; border-radius: 999px; }\n"
    ".bounce-avatar-edit-badge { background-color: @theme_bg_color; color: @theme_fg_color; border: 2px solid @borders; border-radius: 999px; min-width: 36px; min-height: 36px; box-shadow: 0 2px 6px alpha(black, 0.22); }\n"
    ".bounce-avatar-btn:hover .bounce-avatar-edit-badge { background-color: @theme_selected_bg_color; color: @theme_selected_fg_color; border-color: @theme_selected_bg_color; }\n"
    ".bounce-img-btn { padding: 0; min-width: 0; min-height: 0; border-radius: 8px; }\n"
    ".bounce-video-placeholder { background-color: alpha(black, 0.78); border-radius: 8px; }\n"
    ".bounce-video-play-badge { background-color: alpha(black, 0.58); color: white; border: 2px solid alpha(white, 0.88); border-radius: 999px; min-width: 56px; min-height: 56px; box-shadow: 0 2px 10px alpha(black, 0.42); }\n"
    ".bounce-video-btn:hover .bounce-video-play-badge { background-color: alpha(black, 0.76); border-color: white; }\n"
    ".bounce-video-fs-backdrop { background-color: black; }\n"
    ".bounce-video-fs-card { background-color: black; border: none; border-radius: 0; box-shadow: none; }\n"
    ".bounce-video-fs-bar { padding: 10px 14px; background-color: alpha(black, 0.68); color: white; }\n"
    ".bounce-video-fs-bar label { color: white; }\n"
    ".bounce-video-fs-bar button { color: white; }\n"
    ".bounce-bubble-in { background-color: @theme_base_color; border: 1px solid alpha(@borders, 0.75); border-radius: 16px; padding: 8px 12px; }\n"
    ".bounce-bubble-out { background-color: alpha(@theme_selected_bg_color, 0.18); border: 1px solid alpha(@theme_selected_bg_color, 0.35); border-radius: 16px; padding: 8px 12px; }\n"
    ".bounce-bubble-out.bounce-merge-top { border-bottom-right-radius: 4px; }\n"
    ".bounce-bubble-out.bounce-merge-mid { border-top-right-radius: 4px; border-bottom-right-radius: 4px; }\n"
    ".bounce-bubble-out.bounce-merge-bot { border-top-right-radius: 4px; }\n"
    ".bounce-bubble-out.bounce-merge-top:dir(rtl) { border-bottom-right-radius: 16px; border-bottom-left-radius: 4px; }\n"
    ".bounce-bubble-out.bounce-merge-mid:dir(rtl) { border-radius: 4px 16px 16px 4px; }\n"
    ".bounce-bubble-out.bounce-merge-bot:dir(rtl) { border-top-right-radius: 16px; border-top-left-radius: 4px; }\n"
    ".bounce-bubble-in.bounce-merge-top { border-bottom-left-radius: 4px; }\n"
    ".bounce-bubble-in.bounce-merge-mid { border-top-left-radius: 4px; border-bottom-left-radius: 4px; }\n"
    ".bounce-bubble-in.bounce-merge-bot { border-top-left-radius: 4px; }\n"
    ".bounce-bubble-in.bounce-merge-top:dir(rtl) { border-bottom-left-radius: 16px; border-bottom-right-radius: 4px; }\n"
    ".bounce-bubble-in.bounce-merge-mid:dir(rtl) { border-radius: 16px 4px 4px 16px; }\n"
    ".bounce-bubble-in.bounce-merge-bot:dir(rtl) { border-top-left-radius: 16px; border-top-right-radius: 4px; }\n"
    ".bounce-bubble-pending { opacity: 0.72; }\n"
    ".bounce-meta { font-size: 0.76em; opacity: 0.72; }\n"
    ".bounce-composer { padding: 8px 12px; border-top: 1px solid @borders; background-color: @theme_bg_color; }\n"
    ".bounce-composer-text { border: 1px solid @borders; border-radius: 10px; padding: 0; min-height: 0; background-color: @theme_base_color; }\n"
    ".bounce-composer-text textview { background-color: transparent; padding: 0; min-height: 0; }\n"
    ".bounce-disabled-bar { padding: 12px 16px; border-top: 1px solid @borders; background-color: alpha(@theme_fg_color, 0.06); }\n"
    ".bounce-chip { background-color: alpha(@theme_fg_color, 0.09); border-radius: 8px; padding: 4px 8px; }\n"
    ".bounce-file-card { background-color: alpha(@theme_fg_color, 0.06); border: 1px solid alpha(@borders, 0.7); border-radius: 10px; padding: 8px 10px; }\n"
    ".bounce-jump-btn { border-radius: 999px; padding: 0; min-width: 0; min-height: 0; background-color: transparent; box-shadow: none; }\n"
    ".bounce-jump-btn:hover { opacity: 0.9; background-color: transparent; }\n"
    ".bounce-camera-preview { border: 1px solid @borders; border-radius: 10px; background-color: black; }\n"
    ".bounce-recovery-code { font-family: monospace; font-size: 1.15em; font-weight: 700; padding: 14px; border: 1px solid @borders; border-radius: 10px; background-color: @theme_base_color; }\n"
    ".bounce-error-text { color: @error_color; }\n"
    ".bounce-danger-btn { color: @error_color; }\n"
    ".bounce-dim-row { opacity: 0.65; }\n"
    ".bounce-locked-title { font-size: 1.4em; font-weight: 700; }\n"
    ".bounce-modal-backdrop { background-color: alpha(black, 0.45); }\n"
    ".bounce-modal-card { background-color: @theme_bg_color; color: @theme_fg_color; border: 1px solid @borders; border-radius: 12px; box-shadow: 0 8px 28px alpha(black, 0.35); }\n"
    ".bounce-modal-header { padding: 10px 14px; border-bottom: 1px solid @borders; }\n";

static gboolean drain_idle_cb(gpointer data) {
    (void)data;
    goBounceDrainUI();
    return G_SOURCE_REMOVE;
}

void bounce_gtk_schedule_drain(void) {
    g_idle_add(drain_idle_cb, NULL);
}

static gboolean active_heartbeat_cb(gpointer data) {
    (void)data;
    if (g_bounce.window_active) {
        goBounceActiveHeartbeat();
    }
    return G_SOURCE_CONTINUE;
}

static gboolean timestamp_tick_cb(gpointer data) {
    (void)data;
    goBounceMinuteTick();
    return G_SOURCE_CONTINUE;
}

static void on_window_is_active(GObject *obj, GParamSpec *pspec, gpointer data) {
    (void)pspec;
    (void)data;
    gboolean active = gtk_window_is_active(GTK_WINDOW(obj));
    g_bounce.window_active = active;
    goBounceSetForeground(active ? 1 : 0);
}

static void on_window_size_notify(GObject *obj, GParamSpec *pspec, gpointer data) {
    (void)pspec;
    (void)data;
    int w = gtk_widget_get_width(GTK_WIDGET(obj));
    int h = gtk_widget_get_height(GTK_WIDGET(obj));
    if (w > 0 && h > 0) {
        bounce_shell_check_narrow(w);
        goBounceWindowSizeChanged(w, h);
    }
}

static gboolean on_window_close_request(GtkWindow *win, gpointer data) {
    (void)data;
    if (g_bounce.close_to_tray && g_bounce.tray_available) {
        gtk_widget_set_visible(GTK_WIDGET(win), FALSE);
        goBounceSetForeground(0);
        return TRUE;
    }
    return FALSE;
}

static void action_open_thread(GSimpleAction *action, GVariant *param, gpointer data) {
    (void)action;
    (void)data;
    const char *tid = param ? g_variant_get_string(param, NULL) : "";
    bounce_gtk_present_window();
    if (tid && tid[0]) {
        goBounceOpenNotificationThread((char *)tid);
    }
}

static void action_mark_read(GSimpleAction *action, GVariant *param, gpointer data) {
    (void)action;
    (void)data;
    const char *tid = param ? g_variant_get_string(param, NULL) : "";
    if (tid && tid[0]) {
        goBounceNotificationMarkRead((char *)tid);
    }
}

static gboolean modal_is_open(void) {
    return g_bounce.modal_stack != NULL && g_bounce.modal_stack->len > 0;
}

static void action_focus_search(GSimpleAction *action, GVariant *param, gpointer data) {
    (void)action; (void)param; (void)data;
    if (modal_is_open()) return;
    if (g_bounce.search_entry && gtk_widget_get_visible(g_bounce.main_container)) {
        bounce_shell_show_split();
        bounce_shell_set_search_open(TRUE);
        gtk_widget_grab_focus(g_bounce.search_entry);
    }
}

static void action_open_settings(GSimpleAction *action, GVariant *param, gpointer data) {
    (void)action; (void)param; (void)data;
    if (modal_is_open()) return;
    goBounceOpenDestination((char *)"settings");
}

static void action_quit(GSimpleAction *action, GVariant *param, gpointer data) {
    (void)action; (void)param; (void)data;
    bounce_gtk_quit();
}

static gboolean widget_is_or_inside(GtkWidget *w, GtkWidget *ancestor) {
    if (!w || !ancestor) return FALSE;
    return w == ancestor || gtk_widget_is_ancestor(w, ancestor);
}

static GtkWidget *find_text_input_ancestor(GtkWidget *w) {
    if (!w) return NULL;
    GtkWidget *a = NULL;
    if (GTK_IS_SEARCH_ENTRY(w)) return w;
    if ((a = gtk_widget_get_ancestor(w, GTK_TYPE_SEARCH_ENTRY)) != NULL) return a;
    if (GTK_IS_PASSWORD_ENTRY(w)) return w;
    if ((a = gtk_widget_get_ancestor(w, GTK_TYPE_PASSWORD_ENTRY)) != NULL) return a;
    if (GTK_IS_ENTRY(w)) return w;
    if ((a = gtk_widget_get_ancestor(w, GTK_TYPE_ENTRY)) != NULL) return a;
    if (GTK_IS_TEXT_VIEW(w)) return w;
    if ((a = gtk_widget_get_ancestor(w, GTK_TYPE_TEXT_VIEW)) != NULL) return a;
    if (GTK_IS_EDITABLE(w)) return w;
    return NULL;
}

static gboolean picked_is_interactive(GtkWidget *picked) {
    if (!picked) return FALSE;
    if (GTK_IS_BUTTON(picked) || gtk_widget_get_ancestor(picked, GTK_TYPE_BUTTON) != NULL) return TRUE;
    if (GTK_IS_MENU_BUTTON(picked) || gtk_widget_get_ancestor(picked, GTK_TYPE_MENU_BUTTON) != NULL) return TRUE;
    if (GTK_IS_SWITCH(picked) || gtk_widget_get_ancestor(picked, GTK_TYPE_SWITCH) != NULL) return TRUE;
    if (GTK_IS_DROP_DOWN(picked) || gtk_widget_get_ancestor(picked, GTK_TYPE_DROP_DOWN) != NULL) return TRUE;
    if (GTK_IS_CHECK_BUTTON(picked) || gtk_widget_get_ancestor(picked, GTK_TYPE_CHECK_BUTTON) != NULL) return TRUE;
    if (GTK_IS_POPOVER(picked) || gtk_widget_get_ancestor(picked, GTK_TYPE_POPOVER) != NULL) return TRUE;
    if (GTK_IS_SCROLLBAR(picked) || gtk_widget_get_ancestor(picked, GTK_TYPE_SCROLLBAR) != NULL) return TRUE;
    if (GTK_IS_EDITABLE(picked) || find_text_input_ancestor(picked) != NULL) return TRUE;
    if (GTK_IS_LABEL(picked) && gtk_label_get_selectable(GTK_LABEL(picked))) return TRUE;
    return FALSE;
}

static void on_window_bg_pressed(GtkGestureClick *gesture, int n_press,
                                 double x, double y, gpointer data) {
    (void)gesture; (void)n_press; (void)data;
    if (!g_bounce.window || modal_is_open()) return;

    GtkWidget *focus = gtk_window_get_focus(GTK_WINDOW(g_bounce.window));
    GtkWidget *picked = gtk_widget_pick(g_bounce.window, x, y, GTK_PICK_DEFAULT);

    // 1. Clicking dead space outside the sidebar search box blurs it (collapsing it if empty),
    //    and also collapses it if it was left visible and empty while unfocused.
    if (g_bounce.search_entry && gtk_widget_get_visible(g_bounce.search_entry)) {
        gboolean search_focused = focus && widget_is_or_inside(focus, g_bounce.search_entry);
        const char *q = gtk_editable_get_text(GTK_EDITABLE(g_bounce.search_entry));
        gboolean search_empty = (!q || !q[0]);
        if (search_focused || search_empty) {
            if (!widget_is_or_inside(picked, g_bounce.search_entry) &&
                !widget_is_or_inside(picked, g_bounce.search_btn) &&
                !picked_is_interactive(picked)) {
                if (search_focused) {
                    gtk_window_set_focus(GTK_WINDOW(g_bounce.window), NULL);
                } else {
                    bounce_shell_set_search_open(FALSE);
                }
                return;
            }
        }
    }

    if (!focus) return;

    // 2. On settings/detail subviews, clicking dead space blurs text inputs while leaving
    //    the conversation composer's native desktop focus behavior untouched.
    if (g_bounce.current_subview && g_bounce.subview_slot && widget_is_or_inside(focus, g_bounce.subview_slot)) {
        GtkWidget *input = find_text_input_ancestor(focus);
        if (!input) return;
        if (widget_is_or_inside(picked, input) || picked_is_interactive(picked)) {
            return;
        }
        gtk_window_set_focus(GTK_WINDOW(g_bounce.window), NULL);
    }
}

static gboolean on_window_key_pressed(GtkEventControllerKey *ctrl, guint keyval,
                                      guint keycode, GdkModifierType state, gpointer data) {
    (void)ctrl; (void)keycode; (void)state; (void)data;
    if (keyval == GDK_KEY_Escape) {
        if (bounce_modal_handle_escape()) {
            return TRUE;
        }
        if (g_bounce.current_subview != NULL) {
            goBounceCloseSubview();
            return TRUE;
        }
        if (g_bounce.is_narrow && g_bounce.detail_active) {
            goBounceNarrowBack();
            return TRUE;
        }
    }
    return FALSE;
}

typedef struct {
    int width;
    int height;
    gboolean dark;
    gboolean rtl;
    gboolean close_to_tray;
} StartArgs;

static StartArgs g_start_args;

gboolean bounce_gtk_has_theme_icon(const char *name) {
    if (!name || !name[0]) return FALSE;
    GdkDisplay *display = gdk_display_get_default();
    if (!display) return FALSE;
    GtkIconTheme *theme = gtk_icon_theme_get_for_display(display);
    return theme && gtk_icon_theme_has_icon(theme, name);
}

static GdkTexture *scale_window_icon_texture(cairo_surface_t *src_surf, int src_w, int src_h, int size) {
    int stride = cairo_format_stride_for_width(CAIRO_FORMAT_ARGB32, size);
    gsize buf_len = (gsize)stride * (gsize)size;
    guchar *buf = g_malloc0(buf_len);
    cairo_surface_t *dst = cairo_image_surface_create_for_data(buf, CAIRO_FORMAT_ARGB32, size, size, stride);
    cairo_t *cr = cairo_create(dst);

    double sx = (double)size / (double)src_w;
    double sy = (double)size / (double)src_h;
    double scale = sx < sy ? sx : sy;
    double dx = ((double)size - (double)src_w * scale) * 0.5;
    double dy = ((double)size - (double)src_h * scale) * 0.5;

    cairo_translate(cr, dx, dy);
    cairo_scale(cr, scale, scale);
    cairo_set_source_surface(cr, src_surf, 0.0, 0.0);
    cairo_pattern_set_filter(cairo_get_source(cr), CAIRO_FILTER_BEST);
    cairo_paint(cr);

    cairo_destroy(cr);
    cairo_surface_flush(dst);
    cairo_surface_destroy(dst);

    g_autoptr(GBytes) bytes = g_bytes_new_take(buf, buf_len);
    return gdk_memory_texture_new(size, size, GDK_MEMORY_DEFAULT, bytes, (gsize)stride);
}

static void on_window_realize_fallback_icon(GtkWidget *win, gpointer data) {
    (void)data;
    GdkSurface *surface = gtk_native_get_surface(GTK_NATIVE(win));
    if (!surface || !GDK_IS_TOPLEVEL(surface)) return;

    int len = 0;
    void *raw = goBounceAssetAppIcon(&len);
    if (!raw || len <= 0) {
        free(raw);
        return;
    }
    g_autoptr(GdkTexture) src_tex = bounce_texture_from_bytes((const uint8_t *)raw, len);
    free(raw);
    if (!src_tex) return;

    int src_w = gdk_texture_get_width(src_tex);
    int src_h = gdk_texture_get_height(src_tex);
    if (src_w <= 0 || src_h <= 0) return;

    int src_stride = cairo_format_stride_for_width(CAIRO_FORMAT_ARGB32, src_w);
    guchar *src_buf = g_malloc((gsize)src_stride * (gsize)src_h);
    gdk_texture_download(src_tex, src_buf, (gsize)src_stride);
    cairo_surface_t *src_surf = cairo_image_surface_create_for_data(
        src_buf, CAIRO_FORMAT_ARGB32, src_w, src_h, src_stride);

    static const int icon_sizes[] = { 16, 32, 48, 128 };
    GList *icons = NULL;
    for (gsize i = 0; i < G_N_ELEMENTS(icon_sizes); i++) {
        GdkTexture *scaled = scale_window_icon_texture(src_surf, src_w, src_h, icon_sizes[i]);
        if (scaled) {
            icons = g_list_append(icons, scaled);
        }
    }

    if (icons) {
        gdk_toplevel_set_icon_list(GDK_TOPLEVEL(surface), icons);
        g_list_free_full(icons, g_object_unref);
    }

    cairo_surface_destroy(src_surf);
    g_free(src_buf);
}

static void on_app_activate(GtkApplication *app, gpointer user_data) {
    (void)user_data;
    if (g_bounce.window) {
        gtk_widget_set_visible(g_bounce.window, TRUE);
        gtk_window_present(GTK_WINDOW(g_bounce.window));
        return;
    }

    g_bounce.app = app;
    g_bounce.dark_theme = g_start_args.dark;
    g_bounce.rtl = g_start_args.rtl;
    g_bounce.close_to_tray = g_start_args.close_to_tray;

    // Apply initial theme and RTL direction
    GtkSettings *settings = gtk_settings_get_default();
    if (settings) {
        g_object_set(settings, "gtk-application-prefer-dark-theme", g_bounce.dark_theme, NULL);
    }
    gtk_widget_set_default_direction(g_bounce.rtl ? GTK_TEXT_DIR_RTL : GTK_TEXT_DIR_LTR);

    // Load theme-safe CSS
    g_bounce.css_provider = gtk_css_provider_new();
    gtk_css_provider_load_from_string(g_bounce.css_provider, BOUNCE_CSS);
    GdkDisplay *display = gdk_display_get_default();
    if (display) {
        gtk_style_context_add_provider_for_display(
            display,
            GTK_STYLE_PROVIDER(g_bounce.css_provider),
            GTK_STYLE_PROVIDER_PRIORITY_APPLICATION);
    }

    // Register GApplication actions (notifications + desktop shortcuts)
    const GActionEntry app_actions[] = {
        { "open-thread", action_open_thread, "s", NULL, NULL, {0} },
        { "mark-read", action_mark_read, "s", NULL, NULL, {0} },
        { "focus-search", action_focus_search, NULL, NULL, NULL, {0} },
        { "open-settings", action_open_settings, NULL, NULL, NULL, {0} },
        { "quit", action_quit, NULL, NULL, NULL, {0} },
    };
    g_action_map_add_action_entries(G_ACTION_MAP(app), app_actions, G_N_ELEMENTS(app_actions), NULL);

    const char *acc_search[] = { "<Primary>k", NULL };
    const char *acc_settings[] = { "<Primary>comma", NULL };
    const char *acc_quit[] = { "<Primary>q", NULL };
    gtk_application_set_accels_for_action(app, "app.focus-search", acc_search);
    gtk_application_set_accels_for_action(app, "app.open-settings", acc_settings);
    gtk_application_set_accels_for_action(app, "app.quit", acc_quit);

    // Main window
    g_bounce.window = gtk_application_window_new(app);
    g_autofree char *app_name = bounce_tr("app_name");
    gtk_window_set_title(GTK_WINDOW(g_bounce.window), app_name);
    gtk_window_set_default_size(GTK_WINDOW(g_bounce.window), g_start_args.width, g_start_args.height);
    if (bounce_gtk_has_theme_icon("bounce")) {
        gtk_window_set_icon_name(GTK_WINDOW(g_bounce.window), "bounce");
    } else {
        g_signal_connect_after(g_bounce.window, "realize", G_CALLBACK(on_window_realize_fallback_icon), NULL);
    }

    g_signal_connect(g_bounce.window, "notify::is-active", G_CALLBACK(on_window_is_active), NULL);
    g_signal_connect(g_bounce.window, "notify::default-width", G_CALLBACK(on_window_size_notify), NULL);
    g_signal_connect(g_bounce.window, "notify::default-height", G_CALLBACK(on_window_size_notify), NULL);
    g_signal_connect(g_bounce.window, "close-request", G_CALLBACK(on_window_close_request), NULL);

    GtkEventController *key_ctrl = gtk_event_controller_key_new();
    g_signal_connect(key_ctrl, "key-pressed", G_CALLBACK(on_window_key_pressed), NULL);
    gtk_widget_add_controller(g_bounce.window, key_ctrl);

    GtkGesture *bg_click = gtk_gesture_click_new();
    gtk_gesture_single_set_button(GTK_GESTURE_SINGLE(bg_click), GDK_BUTTON_PRIMARY);
    g_signal_connect(bg_click, "pressed", G_CALLBACK(on_window_bg_pressed), NULL);
    gtk_widget_add_controller(g_bounce.window, GTK_EVENT_CONTROLLER(bg_click));

    // Toast overlay wrapping root stack
    g_bounce.toast_overlay = gtk_overlay_new();
    g_bounce.root_stack = gtk_stack_new();
    gtk_stack_set_transition_type(GTK_STACK(g_bounce.root_stack), GTK_STACK_TRANSITION_TYPE_CROSSFADE);
    gtk_stack_set_transition_duration(GTK_STACK(g_bounce.root_stack), 120);

    g_bounce.locked_container = gtk_box_new(GTK_ORIENTATION_VERTICAL, 0);
    g_bounce.onboarding_container = gtk_box_new(GTK_ORIENTATION_VERTICAL, 0);
    g_bounce.main_container = gtk_box_new(GTK_ORIENTATION_VERTICAL, 0);

    gtk_stack_add_named(GTK_STACK(g_bounce.root_stack), g_bounce.locked_container, "locked");
    gtk_stack_add_named(GTK_STACK(g_bounce.root_stack), g_bounce.onboarding_container, "onboarding");
    gtk_stack_add_named(GTK_STACK(g_bounce.root_stack), g_bounce.main_container, "main");
    gtk_stack_set_visible_child_name(GTK_STACK(g_bounce.root_stack), "locked");

    bounce_shell_init_widgets();

    gtk_overlay_set_child(GTK_OVERLAY(g_bounce.toast_overlay), g_bounce.root_stack);

    // In-window modal overlay layer (above root_stack, below toasts)
    g_bounce.modal_layer = gtk_overlay_new();
    gtk_widget_set_hexpand(g_bounce.modal_layer, TRUE);
    gtk_widget_set_vexpand(g_bounce.modal_layer, TRUE);
    gtk_widget_set_visible(g_bounce.modal_layer, FALSE);
    g_bounce.modal_stack = g_ptr_array_new();
    gtk_overlay_add_overlay(GTK_OVERLAY(g_bounce.toast_overlay), g_bounce.modal_layer);

    g_bounce.toast_revealer = gtk_revealer_new();
    gtk_revealer_set_transition_type(GTK_REVEALER(g_bounce.toast_revealer), GTK_REVEALER_TRANSITION_TYPE_SLIDE_UP);
    gtk_widget_set_halign(g_bounce.toast_revealer, GTK_ALIGN_CENTER);
    gtk_widget_set_valign(g_bounce.toast_revealer, GTK_ALIGN_END);
    gtk_widget_set_can_target(g_bounce.toast_revealer, FALSE);

    g_bounce.toast_label = gtk_label_new("");
    gtk_widget_add_css_class(g_bounce.toast_label, "bounce-toast");
    gtk_revealer_set_child(GTK_REVEALER(g_bounce.toast_revealer), g_bounce.toast_label);
    gtk_overlay_add_overlay(GTK_OVERLAY(g_bounce.toast_overlay), g_bounce.toast_revealer);

    gtk_window_set_child(GTK_WINDOW(g_bounce.window), g_bounce.toast_overlay);
    gtk_window_present(GTK_WINDOW(g_bounce.window));

    g_bounce.active_timer_id = g_timeout_add_seconds(30, active_heartbeat_cb, NULL);
    g_bounce.timestamp_timer_id = g_timeout_add_seconds(60, timestamp_tick_cb, NULL);

    goBounceGTKReady();
}

static void on_app_shutdown(GApplication *app, gpointer user_data) {
    (void)app;
    (void)user_data;
    bounce_camera_stop();
    if (g_bounce.active_timer_id) {
        g_source_remove(g_bounce.active_timer_id);
        g_bounce.active_timer_id = 0;
    }
    if (g_bounce.timestamp_timer_id) {
        g_source_remove(g_bounce.timestamp_timer_id);
        g_bounce.timestamp_timer_id = 0;
    }
    if (g_bounce.toast_timer_id) {
        g_source_remove(g_bounce.toast_timer_id);
        g_bounce.toast_timer_id = 0;
    }
    if (g_bounce.draft_timer_id) {
        g_source_remove(g_bounce.draft_timer_id);
        g_bounce.draft_timer_id = 0;
    }
    if (g_bounce.modal_stack) {
        g_ptr_array_free(g_bounce.modal_stack, TRUE);
        g_bounce.modal_stack = NULL;
    }
    goBounceGTKShutdown();
}

int bounce_gtk_run(int width, int height, gboolean dark, gboolean rtl, gboolean close_to_tray) {
    gst_init(NULL, NULL);
    g_start_args.width = width > 0 ? width : 960;
    g_start_args.height = height > 0 ? height : 700;
    g_start_args.dark = dark;
    g_start_args.rtl = rtl;
    g_start_args.close_to_tray = close_to_tray;

    GtkApplication *app = gtk_application_new("chat.bounce", G_APPLICATION_DEFAULT_FLAGS);
    g_signal_connect(app, "activate", G_CALLBACK(on_app_activate), NULL);
    g_signal_connect(app, "shutdown", G_CALLBACK(on_app_shutdown), NULL);

    int status = g_application_run(G_APPLICATION(app), 0, NULL);
    g_object_unref(app);
    return status;
}

void bounce_gtk_quit(void) {
    g_bounce.close_to_tray = FALSE;
    if (g_bounce.app) {
        g_application_quit(G_APPLICATION(g_bounce.app));
    }
}

void bounce_gtk_present_window(void) {
    if (g_bounce.window) {
        gtk_widget_set_visible(g_bounce.window, TRUE);
        gtk_window_present(GTK_WINDOW(g_bounce.window));
    }
}

void bounce_gtk_set_dark_theme(gboolean dark) {
    g_bounce.dark_theme = dark;
    GtkSettings *settings = gtk_settings_get_default();
    if (settings) {
        g_object_set(settings, "gtk-application-prefer-dark-theme", dark, NULL);
    }
}

void bounce_gtk_set_rtl(gboolean rtl) {
    g_bounce.rtl = rtl;
    gtk_widget_set_default_direction(rtl ? GTK_TEXT_DIR_RTL : GTK_TEXT_DIR_LTR);
    if (g_bounce.window) {
        gtk_widget_set_direction(g_bounce.window, rtl ? GTK_TEXT_DIR_RTL : GTK_TEXT_DIR_LTR);
    }
}

void bounce_gtk_set_tray_state(gboolean close_to_tray, gboolean available) {
    g_bounce.close_to_tray = close_to_tray;
    g_bounce.tray_available = available;
}

void bounce_gtk_set_root_view(BounceRootView view) {
    if (!g_bounce.root_stack) return;
    const char *name = "locked";
    if (view == BOUNCE_ROOT_ONBOARDING) name = "onboarding";
    else if (view == BOUNCE_ROOT_MAIN) name = "main";
    if (view != BOUNCE_ROOT_ONBOARDING) {
        bounce_camera_stop();
    }
    gtk_stack_set_visible_child_name(GTK_STACK(g_bounce.root_stack), name);
}

static gboolean hide_toast_cb(gpointer data) {
    (void)data;
    g_bounce.toast_timer_id = 0;
    if (g_bounce.toast_revealer) {
        gtk_revealer_set_reveal_child(GTK_REVEALER(g_bounce.toast_revealer), FALSE);
    }
    return G_SOURCE_REMOVE;
}

void bounce_gtk_show_toast(const char *message, gboolean high_priority) {
    if (!g_bounce.toast_label || !message || !message[0]) return;
    if (g_bounce.toast_timer_id) {
        g_source_remove(g_bounce.toast_timer_id);
        g_bounce.toast_timer_id = 0;
    }
    gtk_label_set_text(GTK_LABEL(g_bounce.toast_label), message);
    gtk_revealer_set_reveal_child(GTK_REVEALER(g_bounce.toast_revealer), TRUE);
    bounce_a11y_announce(g_bounce.window, message, high_priority);
    g_bounce.toast_timer_id = g_timeout_add_seconds(3, hide_toast_cb, NULL);
}

void bounce_gtk_post_notification(const char *id, const char *title, const char *body,
                                  const char *open_thread, gboolean show_mark_read,
                                  const uint8_t *icon_png, int icon_len) {
    if (!g_bounce.app || !id) return;
    g_autoptr(GNotification) notif = g_notification_new(title ? title : "Bounce");
    if (body && body[0]) {
        g_notification_set_body(notif, body);
    }
    if (icon_png && icon_len > 0) {
        g_autoptr(GBytes) bytes = g_bytes_new(icon_png, (gsize)icon_len);
        g_autoptr(GIcon) icon = g_bytes_icon_new(bytes);
        g_notification_set_icon(notif, icon);
    }
    if (open_thread && open_thread[0]) {
        g_notification_set_default_action_and_target(notif, "app.open-thread", "s", open_thread);
        if (show_mark_read) {
            g_autofree char *mr = bounce_tr("notification_mark_read");
            g_notification_add_button_with_target(notif, mr, "app.mark-read", "s", open_thread);
        }
    }
    g_application_send_notification(G_APPLICATION(g_bounce.app), id, notif);
}

void bounce_gtk_clear_notification(const char *id) {
    if (!g_bounce.app || !id) return;
    g_application_withdraw_notification(G_APPLICATION(g_bounce.app), id);
}

void bounce_gtk_copy_to_clipboard(const char *text, gboolean show_toast) {
    if (!text) return;
    GdkDisplay *display = gdk_display_get_default();
    if (display) {
        GdkClipboard *cb = gdk_display_get_clipboard(display);
        if (cb) {
            gdk_clipboard_set_text(cb, text);
        }
    }
    if (show_toast) {
        g_autofree char *msg = bounce_tr("copied_to_clipboard");
        bounce_gtk_show_toast(msg, FALSE);
    }
}

// Headless GTK4, accessibility, RTL, CSS, and BounceBlobStream smoke test.
// Intended to run under Xvfb (e.g. `xvfb-run go test ./ui/gtk/ -run TestGTKSmoke`) with G_DEBUG=fatal-criticals.
int bounce_gtk_smoke_test(uint64_t reader_handle, int64_t file_size) {
    if (!gtk_init_check()) {
        return 1;
    }

    // 1. Verify theme-safe CSS parses cleanly without syntax errors
    GtkCssProvider *css = gtk_css_provider_new();
    gtk_css_provider_load_from_string(css, BOUNCE_CSS);
    GdkDisplay *display = gdk_display_get_default();
    if (display) {
        gtk_style_context_add_provider_for_display(
            display, GTK_STYLE_PROVIDER(css), GTK_STYLE_PROVIDER_PRIORITY_APPLICATION);
    }

    // 2. Verify RTL direction toggle
    gtk_widget_set_default_direction(GTK_TEXT_DIR_RTL);
    if (gtk_widget_get_default_direction() != GTK_TEXT_DIR_RTL) {
        g_object_unref(css);
        return 2;
    }
    gtk_widget_set_default_direction(GTK_TEXT_DIR_LTR);

    // 3. Verify accessible reusable primitives & window construction
    GtkWidget *win = gtk_window_new();
    g_bounce.window = win;
    GtkWidget *box = gtk_box_new(GTK_ORIENTATION_VERTICAL, 8);
    GtkWidget *av = bounce_avatar_new(40, "A", 40, 120, 180, NULL, 0, TRUE, FALSE, "Alice");
    GtkWidget *sw = NULL;
    GtkWidget *srow = bounce_switch_row_new("Read receipts", "Send read receipts", TRUE, &sw);
    const char *items[2] = { "Off", "1 hour" };
    GtkWidget *dd = NULL;
    GtkWidget *crow = bounce_combo_row_new("Disappearing messages", NULL, items, 2, 1, &dd);
    GtkWidget *banner = bounce_banner_new(BOUNCE_BANNER_WARNING, "Offline", NULL, NULL, NULL, FALSE, NULL, NULL);
    GtkWidget *lb = bounce_listbox_new();
    gtk_list_box_append(GTK_LIST_BOX(lb), srow);
    gtk_list_box_append(GTK_LIST_BOX(lb), crow);
    gtk_box_append(GTK_BOX(box), av);
    gtk_box_append(GTK_BOX(box), banner);
    gtk_box_append(GTK_BOX(box), lb);
    gtk_window_set_child(GTK_WINDOW(win), box);

    if (!GTK_IS_SWITCH(sw) || !GTK_IS_DROP_DOWN(dd) ||
        gtk_drop_down_get_selected(GTK_DROP_DOWN(dd)) != 1) {
        gtk_window_destroy(GTK_WINDOW(win));
        g_bounce.window = NULL;
        g_object_unref(css);
        return 3;
    }

    // 3b. Verify bounce_user_list_wrap threshold (<=7 plain, >7 search + scroll box + live filter)
    GtkWidget *lb7 = bounce_listbox_new();
    for (int i = 0; i < 7; i++) {
        g_autofree char *nm = g_strdup_printf("User %d", i + 1);
        gtk_list_box_append(GTK_LIST_BOX(lb7), bounce_action_row_new(nm, NULL, NULL, FALSE));
    }
    GtkWidget *s7 = NULL;
    GtkWidget *w7 = bounce_user_list_wrap(lb7, 7, 294, "Search", NULL, NULL, &s7);
    gtk_box_append(GTK_BOX(box), w7);
    if (w7 != lb7 || s7 != NULL) {
        gtk_window_destroy(GTK_WINDOW(win));
        g_bounce.window = NULL;
        g_object_unref(css);
        return 7;
    }

    GtkWidget *lb8 = bounce_listbox_new();
    GtkWidget *row1 = NULL, *row8 = NULL;
    for (int i = 0; i < 8; i++) {
        g_autofree char *nm = g_strdup_printf("User %d", i + 1);
        GtkWidget *r = bounce_action_row_new(nm, NULL, NULL, FALSE);
        if (i == 0) row1 = r;
        if (i == 7) row8 = r;
        gtk_list_box_append(GTK_LIST_BOX(lb8), r);
    }
    GtkWidget *s8 = NULL;
    GtkWidget *w8 = bounce_user_list_wrap(lb8, 8, 294, "Search", NULL, NULL, &s8);
    gtk_box_append(GTK_BOX(box), w8);
    if (w8 == lb8 || !s8 || !GTK_IS_SEARCH_ENTRY(s8)) {
        gtk_window_destroy(GTK_WINDOW(win));
        g_bounce.window = NULL;
        g_object_unref(css);
        return 8;
    }
    gtk_editable_set_text(GTK_EDITABLE(s8), "user 8");
    if (gtk_widget_get_child_visible(row1) || !gtk_widget_get_child_visible(row8)) {
        gtk_window_destroy(GTK_WINDOW(win));
        g_bounce.window = NULL;
        g_object_unref(css);
        return 9;
    }
    gtk_editable_set_text(GTK_EDITABLE(s8), "");
    if (!gtk_widget_get_child_visible(row1) || !gtk_widget_get_child_visible(row8)) {
        gtk_window_destroy(GTK_WINDOW(win));
        g_bounce.window = NULL;
        g_object_unref(css);
        return 10;
    }

    // 4. Verify BounceBlobStream GInputStream + GSeekable read/seek/close
    if (reader_handle != 0 && file_size > 4) {
        GInputStream *stream = bounce_blob_stream_new(reader_handle, file_size);
        char buf[8] = {0};
        g_autoptr(GError) err = NULL;
        gssize n1 = g_input_stream_read(stream, buf, 4, NULL, &err);
        if (err || n1 != 4 || memcmp(buf, "BOUN", 4) != 0) {
            g_object_unref(stream);
            gtk_window_destroy(GTK_WINDOW(win));
            g_bounce.window = NULL;
            g_object_unref(css);
            return 4;
        }
        if (!g_seekable_seek(G_SEEKABLE(stream), 2, G_SEEK_SET, NULL, &err) || err) {
            g_object_unref(stream);
            gtk_window_destroy(GTK_WINDOW(win));
            g_bounce.window = NULL;
            g_object_unref(css);
            return 5;
        }
        gssize n2 = g_input_stream_read(stream, buf, 4, NULL, &err);
        if (err || n2 != 4 || memcmp(buf, "UNCE", 4) != 0) {
            g_object_unref(stream);
            gtk_window_destroy(GTK_WINDOW(win));
            g_bounce.window = NULL;
            g_object_unref(css);
            return 6;
        }
        g_input_stream_close(stream, NULL, NULL);
        g_object_unref(stream);
    }

    gtk_window_destroy(GTK_WINDOW(win));
    g_bounce.window = NULL;
    if (display) {
        gtk_style_context_remove_provider_for_display(display, GTK_STYLE_PROVIDER(css));
    }
    g_object_unref(css);
    return 0;
}

int bounce_gtk_smoke_init_shell(void) {
    if (!gtk_init_check()) return 1;
    g_bounce.window = gtk_window_new();
    g_bounce.toast_overlay = gtk_overlay_new();
    g_bounce.root_stack = gtk_stack_new();
    g_bounce.locked_container = gtk_box_new(GTK_ORIENTATION_VERTICAL, 0);
    g_bounce.onboarding_container = gtk_box_new(GTK_ORIENTATION_VERTICAL, 0);
    g_bounce.main_container = gtk_box_new(GTK_ORIENTATION_VERTICAL, 0);
    gtk_stack_add_named(GTK_STACK(g_bounce.root_stack), g_bounce.locked_container, "locked");
    gtk_stack_add_named(GTK_STACK(g_bounce.root_stack), g_bounce.onboarding_container, "onboarding");
    gtk_stack_add_named(GTK_STACK(g_bounce.root_stack), g_bounce.main_container, "main");
    bounce_shell_init_widgets();
    gtk_overlay_set_child(GTK_OVERLAY(g_bounce.toast_overlay), g_bounce.root_stack);
    g_bounce.modal_layer = gtk_overlay_new();
    gtk_widget_set_visible(g_bounce.modal_layer, FALSE);
    g_bounce.modal_stack = g_ptr_array_new();
    gtk_overlay_add_overlay(GTK_OVERLAY(g_bounce.toast_overlay), g_bounce.modal_layer);
    gtk_window_set_child(GTK_WINDOW(g_bounce.window), g_bounce.toast_overlay);
    return 0;
}

void bounce_gtk_smoke_teardown_shell(void) {
    bounce_camera_stop();
    if (g_bounce.timestamp_timer_id) {
        g_source_remove(g_bounce.timestamp_timer_id);
        g_bounce.timestamp_timer_id = 0;
    }
    if (g_bounce.modal_stack) {
        g_ptr_array_free(g_bounce.modal_stack, TRUE);
        g_bounce.modal_stack = NULL;
    }
    g_clear_object(&g_bounce.conv_timeline_model);
    g_clear_pointer(&g_bounce.conv_bound_slots, g_hash_table_destroy);
    if (g_bounce.window) {
        gtk_window_destroy(GTK_WINDOW(g_bounce.window));
    }
    memset(&g_bounce, 0, sizeof(g_bounce));
}

int bounce_gtk_smoke_avatar_and_banners(const uint8_t *img_bytes, int img_len,
                                        uint8_t expect_r, uint8_t expect_g, uint8_t expect_b) {
    // 1. Verify avatar image renders accurately through a deferred Cairo recording surface
    GtkWidget *av = bounce_avatar_new(40, "A", 10, 10, 10, img_bytes, img_len, FALSE, FALSE, "Alice");
    g_object_ref_sink(av);
    uint8_t r = 0, g = 0, b = 0, a = 0;
    int rc = bounce_avatar_smoke_sample_center(av, &r, &g, &b, &a);
    g_object_unref(av);
    if (rc != 0) return 10;
    if (a < 250 ||
        abs((int)r - (int)expect_r) > 4 ||
        abs((int)g - (int)expect_g) > 4 ||
        abs((int)b - (int)expect_b) > 4) {
        return 11;
    }

    // 2. Verify banners sit full-width above split_paned when wide, and above sidebar when narrow
    bounce_shell_check_narrow(960);
    if (gtk_widget_get_parent(g_bounce.banner_box) != g_bounce.wide_banner_slot) return 20;
    if (gtk_widget_get_parent(g_bounce.wide_banner_slot) != g_bounce.wide_box) return 21;

    bounce_shell_check_narrow(600);
    if (gtk_widget_get_parent(g_bounce.banner_box) != g_bounce.sidebar_banner_slot) return 22;
    if (gtk_widget_get_parent(g_bounce.sidebar_banner_slot) != g_bounce.sidebar_box) return 23;

    bounce_shell_check_narrow(960);
    if (gtk_widget_get_parent(g_bounce.banner_box) != g_bounce.wide_banner_slot) return 24;

    // 3. Verify all 6 chat_bubble status asset icons + jump_to_bottom asset icon load valid paintables
    const char *icon_names[6] = { "pending", "synced", "delivered", "read", "error", "disappears" };
    for (int i = 0; i < 6; i++) {
        GtkWidget *ic = bounce_status_icon_new(icon_names[i], 14, icon_names[i]);
        g_object_ref_sink(ic);
        GdkPaintable *p = gtk_image_get_paintable(GTK_IMAGE(ic));
        g_object_unref(ic);
        if (!p) return 30 + i;
    }
    {
        GtkWidget *jic = bounce_jump_icon_new(46);
        g_object_ref_sink(jic);
        GdkPaintable *jp = gtk_image_get_paintable(GTK_IMAGE(jic));
        g_object_unref(jic);
        if (!jp) return 36;
    }

    // 4. Verify composer starts at 1 line, grows up to 5 lines, and caps thereafter
    if (g_bounce.conv_composer_scroll && g_bounce.conv_composer_view) {
        GtkTextBuffer *buf = gtk_text_view_get_buffer(GTK_TEXT_VIEW(g_bounce.conv_composer_view));
        int min_1 = 0, min_h = 0, nat_1 = 0, nat_3 = 0, nat_10 = 0;
        int max_cap = gtk_scrolled_window_get_max_content_height(GTK_SCROLLED_WINDOW(g_bounce.conv_composer_scroll));
        gtk_text_buffer_set_text(buf, "", 0);
        while (g_main_context_iteration(NULL, FALSE)) {}
        gtk_widget_measure(g_bounce.conv_composer_scroll, GTK_ORIENTATION_VERTICAL, 400, &min_1, &nat_1, NULL, NULL);
        gtk_text_buffer_set_text(buf, "line1\nline2\nline3", -1);
        while (g_main_context_iteration(NULL, FALSE)) {}
        gtk_widget_measure(g_bounce.conv_composer_scroll, GTK_ORIENTATION_VERTICAL, 400, &min_h, &nat_3, NULL, NULL);
        gtk_text_buffer_set_text(buf, "1\n2\n3\n4\n5\n6\n7\n8\n9\n10", -1);
        while (g_main_context_iteration(NULL, FALSE)) {}
        gtk_widget_measure(g_bounce.conv_composer_scroll, GTK_ORIENTATION_VERTICAL, 400, &min_h, &nat_10, NULL, NULL);
        gtk_text_buffer_set_text(buf, "", 0);
        if (min_1 < 24 || nat_1 > 38) return 39;
        if (nat_3 <= nat_1) return 40;
        if (nat_10 <= nat_3) return 41;
        if (nat_10 > max_cap + 6) return 42;
    }

    // 5. Verify in-window stacked modals keep everything inside the single main window
    GtkWidget *m1 = bounce_modal_new("First", 360, 240, FALSE);
    bounce_modal_set_child(m1, gtk_label_new("One"));
    bounce_modal_present(m1);
    if (!gtk_widget_get_visible(g_bounce.modal_layer)) return 50;
    if (gtk_widget_get_sensitive(g_bounce.root_stack)) return 51;

    bounce_show_info_dialog("Second", "Nested in-window alert", "OK");
    if (!g_bounce.modal_stack || g_bounce.modal_stack->len != 2) return 52;
    if (gtk_widget_get_sensitive(m1)) return 53;

    // Escape closes top modal first, restoring sensitivity on m1, then closes m1
    if (!bounce_modal_handle_escape()) return 54;
    if (g_bounce.modal_stack->len != 1 || !gtk_widget_get_sensitive(m1)) return 55;
    if (!bounce_modal_handle_escape()) return 56;
    if (g_bounce.modal_stack->len != 0 || gtk_widget_get_visible(g_bounce.modal_layer)) return 57;
    if (!gtk_widget_get_sensitive(g_bounce.root_stack)) return 58;

    // 6. Verify sidebar footer sits below the thread list with Bounce icon on far left,
    // search entry swapping in its place, and borderless search + menu buttons on far right.
    if (!g_bounce.sidebar_footer) return 60;
    if (gtk_widget_get_last_child(g_bounce.sidebar_box) != g_bounce.sidebar_footer) return 61;
    if (gtk_widget_get_first_child(g_bounce.sidebar_footer) != g_bounce.footer_icon) return 62;
    if (gtk_widget_get_next_sibling(g_bounce.footer_icon) != g_bounce.search_entry) return 63;
    if (gtk_widget_get_next_sibling(g_bounce.search_entry) != g_bounce.search_btn) return 64;
    if (gtk_widget_get_next_sibling(g_bounce.search_btn) != g_bounce.menu_btn) return 65;
    if (gtk_widget_get_next_sibling(g_bounce.menu_btn) != NULL) return 66;
    if (gtk_image_get_pixel_size(GTK_IMAGE(g_bounce.footer_icon)) != 24) return 67;
    if (gtk_button_get_has_frame(GTK_BUTTON(g_bounce.search_btn))) return 68;
    if (gtk_menu_button_get_has_frame(GTK_MENU_BUTTON(g_bounce.menu_btn))) return 69;
    if (gtk_menu_button_get_direction(GTK_MENU_BUTTON(g_bounce.menu_btn)) != GTK_ARROW_UP) return 70;
    const char *icon = gtk_menu_button_get_icon_name(GTK_MENU_BUTTON(g_bounce.menu_btn));
    if (!icon || strcmp(icon, "open-menu-symbolic") != 0) return 71;
    if (gtk_widget_get_visible(g_bounce.search_entry) || !gtk_widget_get_visible(g_bounce.footer_icon)) return 72;
    bounce_shell_set_search_open(TRUE);
    if (!gtk_widget_get_visible(g_bounce.search_entry) || gtk_widget_get_visible(g_bounce.footer_icon)) return 73;
    bounce_shell_set_search_open(FALSE);
    if (gtk_widget_get_visible(g_bounce.search_entry) || !gtk_widget_get_visible(g_bounce.footer_icon)) return 74;

    // 7. Verify image bubble aspect-ratio sizing, extreme-ratio square cropping, and opposite-side margins
    int img_rc = bounce_smoke_check_image_sizing();
    if (img_rc != 0) return img_rc;
    return 0;
}
