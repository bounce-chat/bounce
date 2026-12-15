//go:build (linux && !android) || freebsd || openbsd

#include "c_ui.h"
#include "_cgo_export.h"
#include <string.h>

void bounce_shell_set_search_open(gboolean open) {
    if (!g_bounce.search_entry || !g_bounce.footer_icon) return;
    gtk_widget_set_visible(g_bounce.search_entry, open);
    gtk_widget_set_visible(g_bounce.footer_icon, !open);
}

static void on_search_changed(GtkSearchEntry *entry, gpointer data) {
    (void)data;
    const char *q = gtk_editable_get_text(GTK_EDITABLE(entry));
    goBounceThreadSearchChanged((char *)q);
}

static void on_search_btn_clicked(GtkButton *btn, gpointer data) {
    (void)btn; (void)data;
    if (!g_bounce.search_entry) return;
    if (gtk_widget_get_visible(g_bounce.search_entry)) {
        const char *q = gtk_editable_get_text(GTK_EDITABLE(g_bounce.search_entry));
        if (!q || !q[0]) {
            bounce_shell_set_search_open(FALSE);
            return;
        }
        gtk_widget_grab_focus(g_bounce.search_entry);
        return;
    }
    bounce_shell_set_search_open(TRUE);
    gtk_widget_grab_focus(g_bounce.search_entry);
}

static void on_search_focus_leave(GtkEventControllerFocus *ctrl, gpointer data) {
    (void)ctrl; (void)data;
    if (!g_bounce.search_entry) return;
    const char *q = gtk_editable_get_text(GTK_EDITABLE(g_bounce.search_entry));
    if (!q || !q[0]) {
        bounce_shell_set_search_open(FALSE);
    }
}

static void on_search_entry_pressed(GtkGestureClick *gesture, int n_press,
                                    double x, double y, gpointer data) {
    (void)gesture; (void)n_press; (void)x; (void)y; (void)data;
    if (g_bounce.search_entry && gtk_widget_get_visible(g_bounce.search_entry)) {
        gtk_widget_grab_focus(g_bounce.search_entry);
    }
}

static void on_search_stopped(GtkSearchEntry *entry, gpointer data) {
    (void)data;
    const char *q = gtk_editable_get_text(GTK_EDITABLE(entry));
    if (q && q[0]) {
        gtk_editable_set_text(GTK_EDITABLE(entry), "");
    }
    bounce_shell_set_search_open(FALSE);
}

static void on_nav_action(GSimpleAction *action, GVariant *param, gpointer data) {
    (void)param;
    const char *dest = (const char *)data;
    (void)action;
    goBounceOpenDestination((char *)dest);
}

static void on_recovery_banner_clicked(GtkButton *btn, gpointer data) {
    (void)btn; (void)data;
    goBounceOpenSecurityRecovery();
}

static void on_recovery_banner_dismiss(GtkButton *btn, gpointer data) {
    (void)btn; (void)data;
    goBounceDismissRecoveryBanner();
}

void bounce_shell_init_widgets(void) {
    g_bounce.shell_stack = gtk_stack_new();
    gtk_stack_set_transition_type(GTK_STACK(g_bounce.shell_stack), GTK_STACK_TRANSITION_TYPE_SLIDE_LEFT_RIGHT);
    gtk_stack_set_transition_duration(GTK_STACK(g_bounce.shell_stack), 140);
    gtk_widget_set_hexpand(g_bounce.shell_stack, TRUE);
    gtk_widget_set_vexpand(g_bounce.shell_stack, TRUE);

    // Build sidebar widget
    g_bounce.sidebar_box = gtk_box_new(GTK_ORIENTATION_VERTICAL, 0);
    gtk_widget_add_css_class(g_bounce.sidebar_box, "bounce-sidebar");
    gtk_widget_set_size_request(g_bounce.sidebar_box, 290, -1);

    // Narrow-mode banner slot at the top of the thread list (empty while wide)
    g_bounce.sidebar_banner_slot = gtk_box_new(GTK_ORIENTATION_VERTICAL, 0);
    gtk_box_append(GTK_BOX(g_bounce.sidebar_box), g_bounce.sidebar_banner_slot);

    // Thread list scroll + empty state
    GtkWidget *list_stack = gtk_stack_new();
    gtk_widget_set_vexpand(list_stack, TRUE);
    g_object_set_data(G_OBJECT(g_bounce.sidebar_box), "list-stack", list_stack);

    g_bounce.thread_scroll = gtk_scrolled_window_new();
    gtk_scrolled_window_set_policy(GTK_SCROLLED_WINDOW(g_bounce.thread_scroll),
                                   GTK_POLICY_NEVER, GTK_POLICY_AUTOMATIC);
    g_bounce.thread_list_box = gtk_list_box_new();
    gtk_widget_add_css_class(g_bounce.thread_list_box, "bounce-thread-list");
    gtk_list_box_set_selection_mode(GTK_LIST_BOX(g_bounce.thread_list_box), GTK_SELECTION_SINGLE);
    gtk_scrolled_window_set_child(GTK_SCROLLED_WINDOW(g_bounce.thread_scroll), g_bounce.thread_list_box);
    gtk_stack_add_named(GTK_STACK(list_stack), g_bounce.thread_scroll, "list");

    g_bounce.thread_empty_box = gtk_box_new(GTK_ORIENTATION_VERTICAL, 8);
    gtk_widget_set_valign(g_bounce.thread_empty_box, GTK_ALIGN_CENTER);
    gtk_widget_set_halign(g_bounce.thread_empty_box, GTK_ALIGN_CENTER);
    gtk_widget_set_margin_start(g_bounce.thread_empty_box, 20);
    gtk_widget_set_margin_end(g_bounce.thread_empty_box, 20);
    g_bounce.thread_empty_title = gtk_label_new("");
    gtk_widget_add_css_class(g_bounce.thread_empty_title, "heading");
    gtk_label_set_wrap(GTK_LABEL(g_bounce.thread_empty_title), TRUE);
    gtk_label_set_justify(GTK_LABEL(g_bounce.thread_empty_title), GTK_JUSTIFY_CENTER);
    g_bounce.thread_empty_body = gtk_label_new("");
    gtk_widget_add_css_class(g_bounce.thread_empty_body, "dim-label");
    gtk_label_set_wrap(GTK_LABEL(g_bounce.thread_empty_body), TRUE);
    gtk_label_set_justify(GTK_LABEL(g_bounce.thread_empty_body), GTK_JUSTIFY_CENTER);
    gtk_box_append(GTK_BOX(g_bounce.thread_empty_box), g_bounce.thread_empty_title);
    gtk_box_append(GTK_BOX(g_bounce.thread_empty_box), g_bounce.thread_empty_body);
    gtk_stack_add_named(GTK_STACK(list_stack), g_bounce.thread_empty_box, "empty");

    gtk_box_append(GTK_BOX(g_bounce.sidebar_box), list_stack);

    // Bottom bar: Bounce icon on the far left (swapped out for the expanding search entry
    // while searching or non-empty), borderless search and menu icons on the far right.
    g_bounce.sidebar_footer = gtk_box_new(GTK_ORIENTATION_HORIZONTAL, 4);
    gtk_widget_add_css_class(g_bounce.sidebar_footer, "bounce-sidebar-footer");

    g_bounce.footer_icon = bounce_app_icon_widget(24);
    gtk_widget_set_hexpand(g_bounce.footer_icon, TRUE);
    gtk_widget_set_halign(g_bounce.footer_icon, GTK_ALIGN_START);
    gtk_widget_set_valign(g_bounce.footer_icon, GTK_ALIGN_CENTER);
    gtk_widget_set_margin_start(g_bounce.footer_icon, 4);
    gtk_box_append(GTK_BOX(g_bounce.sidebar_footer), g_bounce.footer_icon);

    g_bounce.search_entry = gtk_search_entry_new();
    gtk_widget_set_hexpand(g_bounce.search_entry, TRUE);
    gtk_widget_set_valign(g_bounce.search_entry, GTK_ALIGN_CENTER);
    gtk_widget_set_visible(g_bounce.search_entry, FALSE);
    g_signal_connect(g_bounce.search_entry, "search-changed", G_CALLBACK(on_search_changed), NULL);
    g_signal_connect(g_bounce.search_entry, "stop-search", G_CALLBACK(on_search_stopped), NULL);
    GtkEventController *search_focus = gtk_event_controller_focus_new();
    g_signal_connect(search_focus, "leave", G_CALLBACK(on_search_focus_leave), NULL);
    gtk_widget_add_controller(g_bounce.search_entry, search_focus);
    GtkGesture *search_click = gtk_gesture_click_new();
    gtk_gesture_single_set_button(GTK_GESTURE_SINGLE(search_click), GDK_BUTTON_PRIMARY);
    gtk_event_controller_set_propagation_phase(GTK_EVENT_CONTROLLER(search_click), GTK_PHASE_CAPTURE);
    g_signal_connect(search_click, "pressed", G_CALLBACK(on_search_entry_pressed), NULL);
    gtk_widget_add_controller(g_bounce.search_entry, GTK_EVENT_CONTROLLER(search_click));
    gtk_box_append(GTK_BOX(g_bounce.sidebar_footer), g_bounce.search_entry);

    g_bounce.search_btn = gtk_button_new_from_icon_name("system-search-symbolic");
    gtk_button_set_has_frame(GTK_BUTTON(g_bounce.search_btn), FALSE);
    gtk_widget_add_css_class(g_bounce.search_btn, "flat");
    gtk_widget_set_focus_on_click(g_bounce.search_btn, FALSE);
    gtk_widget_set_valign(g_bounce.search_btn, GTK_ALIGN_CENTER);
    g_signal_connect(g_bounce.search_btn, "clicked", G_CALLBACK(on_search_btn_clicked), NULL);
    gtk_box_append(GTK_BOX(g_bounce.sidebar_footer), g_bounce.search_btn);

    g_bounce.menu_btn = gtk_menu_button_new();
    gtk_menu_button_set_direction(GTK_MENU_BUTTON(g_bounce.menu_btn), GTK_ARROW_UP);
    gtk_menu_button_set_icon_name(GTK_MENU_BUTTON(g_bounce.menu_btn), "open-menu-symbolic");
    gtk_menu_button_set_has_frame(GTK_MENU_BUTTON(g_bounce.menu_btn), FALSE);
    gtk_widget_add_css_class(g_bounce.menu_btn, "flat");
    gtk_widget_set_valign(g_bounce.menu_btn, GTK_ALIGN_CENTER);
    gtk_box_append(GTK_BOX(g_bounce.sidebar_footer), g_bounce.menu_btn);

    gtk_box_append(GTK_BOX(g_bounce.sidebar_box), g_bounce.sidebar_footer);

    // Detail pane
    g_bounce.detail_box = gtk_box_new(GTK_ORIENTATION_VERTICAL, 0);
    gtk_widget_set_hexpand(g_bounce.detail_box, TRUE);
    gtk_widget_set_vexpand(g_bounce.detail_box, TRUE);

    // Adaptive containers: wide_box (wide: full-width banners above split_paned) and narrow_stack (narrow)
    g_bounce.wide_box = gtk_box_new(GTK_ORIENTATION_VERTICAL, 0);
    gtk_widget_set_hexpand(g_bounce.wide_box, TRUE);
    gtk_widget_set_vexpand(g_bounce.wide_box, TRUE);

    g_bounce.wide_banner_slot = gtk_box_new(GTK_ORIENTATION_VERTICAL, 0);
    gtk_widget_set_hexpand(g_bounce.wide_banner_slot, TRUE);
    gtk_box_append(GTK_BOX(g_bounce.wide_box), g_bounce.wide_banner_slot);

    g_bounce.banner_box = gtk_box_new(GTK_ORIENTATION_VERTICAL, 0);
    gtk_widget_set_hexpand(g_bounce.banner_box, TRUE);
    gtk_widget_set_visible(g_bounce.banner_box, FALSE);

    g_bounce.split_paned = gtk_paned_new(GTK_ORIENTATION_HORIZONTAL);
    gtk_widget_set_hexpand(g_bounce.split_paned, TRUE);
    gtk_widget_set_vexpand(g_bounce.split_paned, TRUE);
    gtk_paned_set_position(GTK_PANED(g_bounce.split_paned), 320);
    gtk_paned_set_resize_start_child(GTK_PANED(g_bounce.split_paned), FALSE);
    gtk_paned_set_shrink_start_child(GTK_PANED(g_bounce.split_paned), FALSE);
    gtk_paned_set_resize_end_child(GTK_PANED(g_bounce.split_paned), TRUE);
    gtk_paned_set_shrink_end_child(GTK_PANED(g_bounce.split_paned), FALSE);
    gtk_box_append(GTK_BOX(g_bounce.wide_box), g_bounce.split_paned);

    g_bounce.narrow_stack = gtk_stack_new();
    gtk_stack_set_transition_type(GTK_STACK(g_bounce.narrow_stack), GTK_STACK_TRANSITION_TYPE_SLIDE_LEFT_RIGHT);
    gtk_stack_set_transition_duration(GTK_STACK(g_bounce.narrow_stack), 140);

    // Default to wide mode: banners span the full window width above sidebar + detail
    g_bounce.is_narrow = FALSE;
    gtk_box_append(GTK_BOX(g_bounce.wide_banner_slot), g_bounce.banner_box);
    gtk_paned_set_start_child(GTK_PANED(g_bounce.split_paned), g_bounce.sidebar_box);
    gtk_paned_set_end_child(GTK_PANED(g_bounce.split_paned), g_bounce.detail_box);

    g_bounce.subview_slot = gtk_box_new(GTK_ORIENTATION_VERTICAL, 0);
    gtk_widget_set_hexpand(g_bounce.subview_slot, TRUE);
    gtk_widget_set_vexpand(g_bounce.subview_slot, TRUE);

    gtk_stack_add_named(GTK_STACK(g_bounce.shell_stack), g_bounce.wide_box, "split");
    gtk_stack_add_named(GTK_STACK(g_bounce.shell_stack), g_bounce.narrow_stack, "narrow");
    gtk_stack_add_named(GTK_STACK(g_bounce.shell_stack), g_bounce.subview_slot, "subview");
    gtk_stack_set_visible_child_name(GTK_STACK(g_bounce.shell_stack), "split");

    gtk_box_append(GTK_BOX(g_bounce.main_container), g_bounce.shell_stack);

    // Register navigation actions on window
    GSimpleActionGroup *nav = g_simple_action_group_new();
    const char *dests[] = { "add_contact", "contacts", "new_group", "devices", "settings" };
    for (int i = 0; i < 5; i++) {
        GSimpleAction *a = g_simple_action_new(dests[i], NULL);
        g_signal_connect(a, "activate", G_CALLBACK(on_nav_action), (gpointer)dests[i]);
        g_action_map_add_action(G_ACTION_MAP(nav), G_ACTION(a));
        g_object_unref(a);
    }
    gtk_widget_insert_action_group(g_bounce.window, "nav", G_ACTION_GROUP(nav));
    g_object_set_data_full(G_OBJECT(g_bounce.window), "nav-group", nav, g_object_unref);
}

void bounce_shell_check_narrow(int width) {
    gboolean want_narrow = (width < 720);
    if (want_narrow == g_bounce.is_narrow) return;
    g_bounce.is_narrow = want_narrow;

    g_object_ref(g_bounce.sidebar_box);
    g_object_ref(g_bounce.detail_box);
    g_object_ref(g_bounce.banner_box);
    if (want_narrow) {
        gtk_box_remove(GTK_BOX(g_bounce.wide_banner_slot), g_bounce.banner_box);
        gtk_box_append(GTK_BOX(g_bounce.sidebar_banner_slot), g_bounce.banner_box);
        gtk_paned_set_start_child(GTK_PANED(g_bounce.split_paned), NULL);
        gtk_paned_set_end_child(GTK_PANED(g_bounce.split_paned), NULL);
        gtk_stack_add_named(GTK_STACK(g_bounce.narrow_stack), g_bounce.sidebar_box, "sidebar");
        gtk_stack_add_named(GTK_STACK(g_bounce.narrow_stack), g_bounce.detail_box, "detail");
        gtk_stack_set_visible_child_name(GTK_STACK(g_bounce.narrow_stack),
                                         g_bounce.detail_active ? "detail" : "sidebar");
    } else {
        gtk_box_remove(GTK_BOX(g_bounce.sidebar_banner_slot), g_bounce.banner_box);
        gtk_box_append(GTK_BOX(g_bounce.wide_banner_slot), g_bounce.banner_box);
        gtk_stack_remove(GTK_STACK(g_bounce.narrow_stack), g_bounce.sidebar_box);
        gtk_stack_remove(GTK_STACK(g_bounce.narrow_stack), g_bounce.detail_box);
        gtk_paned_set_start_child(GTK_PANED(g_bounce.split_paned), g_bounce.sidebar_box);
        gtk_paned_set_end_child(GTK_PANED(g_bounce.split_paned), g_bounce.detail_box);
    }
    g_object_unref(g_bounce.banner_box);
    g_object_unref(g_bounce.sidebar_box);
    g_object_unref(g_bounce.detail_box);

    if (g_bounce.conv_back_btn) {
        gtk_widget_set_visible(g_bounce.conv_back_btn, g_bounce.is_narrow);
    }

    if (!g_bounce.current_subview) {
        gtk_stack_set_visible_child_name(GTK_STACK(g_bounce.shell_stack),
                                         g_bounce.is_narrow ? "narrow" : "split");
    }
}

void bounce_shell_update_chrome(const char *search_hint, const char *more_label,
                                const char *m_add_contact, const char *m_contacts,
                                const char *m_new_group, const char *m_devices,
                                const char *m_settings, gboolean device_revoked) {
    g_bounce.device_revoked = device_revoked;

    gtk_widget_set_tooltip_text(g_bounce.search_btn, search_hint);
    bounce_a11y_set_label(g_bounce.search_btn, search_hint);

    gtk_widget_set_tooltip_text(g_bounce.menu_btn, more_label);
    bounce_a11y_set_label(g_bounce.menu_btn, more_label);

    g_object_set(g_bounce.search_entry, "placeholder-text", search_hint ? search_hint : "", NULL);
    bounce_a11y_set_label(g_bounce.search_entry, search_hint ? search_hint : "");

    // Build the exact 5 canonical top-level destinations menu
    g_autoptr(GMenu) menu = g_menu_new();
    g_menu_append(menu, m_add_contact, "nav.add_contact");
    g_menu_append(menu, m_contacts, "nav.contacts");
    g_menu_append(menu, m_new_group, "nav.new_group");
    g_menu_append(menu, m_devices, "nav.devices");
    g_menu_append(menu, m_settings, "nav.settings");
    gtk_menu_button_set_menu_model(GTK_MENU_BUTTON(g_bounce.menu_btn), G_MENU_MODEL(menu));

    // Disable Add Contact and My Devices when revoked
    GSimpleActionGroup *nav = g_object_get_data(G_OBJECT(g_bounce.window), "nav-group");
    if (nav) {
        GAction *a1 = g_action_map_lookup_action(G_ACTION_MAP(nav), "add_contact");
        GAction *a2 = g_action_map_lookup_action(G_ACTION_MAP(nav), "devices");
        if (a1) g_simple_action_set_enabled(G_SIMPLE_ACTION(a1), !device_revoked);
        if (a2) g_simple_action_set_enabled(G_SIMPLE_ACTION(a2), !device_revoked);
    }

    // If currently on Add Contact or My Devices when revocation arrives, return to thread list
    if (device_revoked && g_bounce.current_subview &&
        (strcmp(g_bounce.current_subview, "add_contact") == 0 ||
         strcmp(g_bounce.current_subview, "devices") == 0 ||
         strcmp(g_bounce.current_subview, "link_device") == 0)) {
        bounce_shell_show_split();
    }
}

static gboolean on_shell_sync_bar_pulse(gpointer data) {
    gtk_progress_bar_pulse(GTK_PROGRESS_BAR(data));
    return G_SOURCE_CONTINUE;
}

static void on_shell_sync_bar_destroy(GtkWidget *w, gpointer data) {
    (void)w;
    guint id = GPOINTER_TO_UINT(data);
    if (id != 0) {
        g_source_remove(id);
    }
}

void bounce_shell_update_banners(gboolean revoked, const char *revoked_text,
                                 gboolean show_network, const char *network_text,
                                 gboolean syncing, const char *sync_text, const char *sync_detail, double sync_prog,
                                 gboolean show_recovery, const char *recovery_text,
                                 const char *recovery_btn, const char *dismiss_label) {
    (void)dismiss_label;
    bounce_clear_box(g_bounce.banner_box);

    if (revoked && revoked_text && revoked_text[0]) {
        GtkWidget *b = bounce_banner_new(BOUNCE_BANNER_ERROR, revoked_text, NULL, NULL, NULL, FALSE, NULL, NULL);
        gtk_box_append(GTK_BOX(g_bounce.banner_box), b);
    } else if (show_network && network_text && network_text[0]) {
        GtkWidget *b = bounce_banner_new(BOUNCE_BANNER_WARNING, network_text, NULL, NULL, NULL, FALSE, NULL, NULL);
        gtk_box_append(GTK_BOX(g_bounce.banner_box), b);
    }

    if (syncing && sync_text && sync_text[0]) {
        GtkWidget *sb = gtk_box_new(GTK_ORIENTATION_VERTICAL, 4);
        gtk_widget_add_css_class(sb, "bounce-banner");
        gtk_widget_add_css_class(sb, "bounce-banner-info");
        GtkWidget *row = gtk_box_new(GTK_ORIENTATION_HORIZONTAL, 8);
        GtkWidget *lbl = gtk_label_new(sync_text);
        gtk_label_set_xalign(GTK_LABEL(lbl), 0.0f);
        gtk_widget_set_hexpand(lbl, TRUE);
        gtk_box_append(GTK_BOX(row), lbl);
        if (sync_detail && sync_detail[0]) {
            GtkWidget *dlbl = gtk_label_new(sync_detail);
            gtk_widget_add_css_class(dlbl, "dim-label");
            gtk_label_set_xalign(GTK_LABEL(dlbl), 1.0f);
            gtk_box_append(GTK_BOX(row), dlbl);
        }
        GtkWidget *bar = gtk_progress_bar_new();
        if (sync_prog < 0) {
            gtk_progress_bar_pulse(GTK_PROGRESS_BAR(bar));
            guint tid = g_timeout_add(120, on_shell_sync_bar_pulse, bar);
            g_signal_connect(bar, "destroy", G_CALLBACK(on_shell_sync_bar_destroy), GUINT_TO_POINTER(tid));
        } else {
            gtk_progress_bar_set_fraction(GTK_PROGRESS_BAR(bar), sync_prog > 1 ? 1 : sync_prog);
        }
        gtk_box_append(GTK_BOX(sb), row);
        gtk_box_append(GTK_BOX(sb), bar);
        gtk_box_append(GTK_BOX(g_bounce.banner_box), sb);
    }

    if (show_recovery && recovery_text && recovery_text[0]) {
        GtkWidget *rb = bounce_banner_new(BOUNCE_BANNER_INFO, recovery_text,
                                          recovery_btn, G_CALLBACK(on_recovery_banner_clicked), NULL,
                                          TRUE, G_CALLBACK(on_recovery_banner_dismiss), NULL);
        gtk_box_append(GTK_BOX(g_bounce.banner_box), rb);
    }
    gtk_widget_set_visible(g_bounce.banner_box,
                           gtk_widget_get_first_child(g_bounce.banner_box) != NULL);
}

typedef struct {
    BounceThreadKind kind;
    char *id;
    gboolean is_note_to_self;
    gboolean is_pending_invite;
    gboolean muted;
    gboolean blocked;
} ThreadRowCtx;

static void thread_row_ctx_free(gpointer p) {
    ThreadRowCtx *c = (ThreadRowCtx *)p;
    if (!c) return;
    g_free(c->id);
    g_free(c);
}

static void on_thread_row_activated(GtkListBox *lb, GtkListBoxRow *row, gpointer data) {
    (void)lb; (void)data;
    if (!row) return;
    ThreadRowCtx *c = g_object_get_data(G_OBJECT(row), "thread-ctx");
    if (!c) return;
    goBounceOpenThread((int)c->kind, c->id);
}

static void on_thread_ctx_action(GtkButton *btn, gpointer data) {
    GtkWidget *pop = g_object_get_data(G_OBJECT(btn), "popover");
    if (pop) gtk_popover_popdown(GTK_POPOVER(pop));
    const char *act = g_object_get_data(G_OBJECT(btn), "action-name");
    ThreadRowCtx *c = (ThreadRowCtx *)data;
    if (act && c) {
        goBounceThreadContextAction((int)c->kind, c->id, (char *)act);
    }
}

static void on_thread_right_click(GtkGestureClick *gesture, int n_press, double x, double y, gpointer data) {
    (void)gesture; (void)n_press;
    GtkWidget *row = GTK_WIDGET(data);
    ThreadRowCtx *c = g_object_get_data(G_OBJECT(row), "thread-ctx");
    if (!c || c->is_pending_invite) return;

    GtkWidget *pop = gtk_popover_new();
    gtk_widget_set_parent(pop, row);
    GdkRectangle rect = { (int)x, (int)y, 1, 1 };
    gtk_popover_set_pointing_to(GTK_POPOVER(pop), &rect);

    GtkWidget *vbox = gtk_box_new(GTK_ORIENTATION_VERTICAL, 2);

    const char *keys[4];
    const char *acts[4];
    int n = 0;

    if (c->is_note_to_self) {
        keys[n] = "thread_action_clear_history"; acts[n++] = "clear";
        keys[n] = "thread_action_hide";          acts[n++] = "hide";
    } else if (c->kind == BOUNCE_THREAD_DM) {
        keys[n] = c->muted ? "thread_action_unmute" : "thread_action_mute";
        acts[n++] = c->muted ? "unmute" : "mute";
        keys[n] = "thread_action_clear_history"; acts[n++] = "clear";
        keys[n] = "thread_action_hide";          acts[n++] = "hide";
        keys[n] = c->blocked ? "thread_action_unblock_user" : "thread_action_block_user";
        acts[n++] = c->blocked ? "unblock" : "block";
    } else {
        keys[n] = c->muted ? "thread_action_unmute" : "thread_action_mute";
        acts[n++] = c->muted ? "unmute" : "mute";
        keys[n] = "thread_action_clear_history"; acts[n++] = "clear";
        keys[n] = "thread_action_leave";         acts[n++] = "leave";
        keys[n] = "thread_action_block_group";   acts[n++] = "block";
    }

    for (int i = 0; i < n; i++) {
        g_autofree char *lbl = bounce_tr(keys[i]);
        GtkWidget *b = gtk_button_new_with_label(lbl);
        gtk_widget_add_css_class(b, "flat");
        gtk_widget_set_halign(b, GTK_ALIGN_FILL);
        g_object_set_data(G_OBJECT(b), "popover", pop);
        g_object_set_data(G_OBJECT(b), "action-name", (gpointer)acts[i]);
        g_signal_connect(b, "clicked", G_CALLBACK(on_thread_ctx_action), c);
        gtk_box_append(GTK_BOX(vbox), b);
    }

    gtk_popover_set_child(GTK_POPOVER(pop), vbox);
    g_signal_connect(pop, "closed", G_CALLBACK(gtk_widget_unparent), NULL);
    gtk_popover_popup(GTK_POPOVER(pop));
}

static int g_thread_build_count = 0;
static gboolean g_thread_signal_wired = FALSE;

void bounce_shell_threads_begin(const char *empty_title, const char *empty_body,
                                const char *select_prompt) {
    (void)select_prompt;
    if (!g_thread_signal_wired) {
        g_signal_connect(g_bounce.thread_list_box, "row-activated", G_CALLBACK(on_thread_row_activated), NULL);
        g_thread_signal_wired = TRUE;
    }
    bounce_clear_box(g_bounce.thread_list_box);
    g_thread_build_count = 0;
    gtk_label_set_text(GTK_LABEL(g_bounce.thread_empty_title), empty_title ? empty_title : "");
    gtk_label_set_text(GTK_LABEL(g_bounce.thread_empty_body), empty_body ? empty_body : "");
}

void bounce_shell_threads_add(const BounceThreadRowData *r) {
    GtkWidget *row = gtk_list_box_row_new();
    gtk_widget_add_css_class(row, "bounce-thread-row");

    GtkWidget *hbox = gtk_box_new(GTK_ORIENTATION_HORIZONTAL, 10);

    GtkWidget *avatar = bounce_avatar_new(42, r->avatar_initial, r->avatar_r, r->avatar_g, r->avatar_b,
                                          r->avatar_bytes, r->avatar_len,
                                          r->online, r->is_note_to_self, r->title);
    gtk_box_append(GTK_BOX(hbox), avatar);

    GtkWidget *mid = gtk_box_new(GTK_ORIENTATION_VERTICAL, 2);
    gtk_widget_set_hexpand(mid, TRUE);
    gtk_widget_set_valign(mid, GTK_ALIGN_CENTER);

    GtkWidget *top = gtk_box_new(GTK_ORIENTATION_HORIZONTAL, 6);
    GtkWidget *title_lbl = gtk_label_new(r->title ? r->title : "");
    gtk_label_set_xalign(GTK_LABEL(title_lbl), 0.0f);
    gtk_label_set_ellipsize(GTK_LABEL(title_lbl), PANGO_ELLIPSIZE_END);
    gtk_widget_set_hexpand(title_lbl, TRUE);
    gtk_widget_add_css_class(title_lbl, "bounce-row-title");
    gtk_box_append(GTK_BOX(top), title_lbl);

    if (r->muted) {
        GtkWidget *mute_ic = gtk_image_new_from_icon_name("audio-volume-muted-symbolic");
        gtk_image_set_pixel_size(GTK_IMAGE(mute_ic), 14);
        g_autofree char *ml = bounce_tr("thread_muted");
        bounce_a11y_set_label(mute_ic, ml);
        gtk_box_append(GTK_BOX(top), mute_ic);
    }

    if (r->time_str && r->time_str[0]) {
        GtkWidget *tl = gtk_label_new(r->time_str);
        gtk_widget_add_css_class(tl, "bounce-meta");
        gtk_box_append(GTK_BOX(top), tl);
    }
    gtk_box_append(GTK_BOX(mid), top);

    GtkWidget *bot = gtk_box_new(GTK_ORIENTATION_HORIZONTAL, 6);
    GtkWidget *prev_lbl = gtk_label_new(r->preview ? r->preview : "");
    gtk_label_set_xalign(GTK_LABEL(prev_lbl), 0.0f);
    gtk_label_set_ellipsize(GTK_LABEL(prev_lbl), PANGO_ELLIPSIZE_END);
    gtk_widget_set_hexpand(prev_lbl, TRUE);
    gtk_widget_add_css_class(prev_lbl, "dim-label");
    gtk_widget_add_css_class(prev_lbl, "caption");
    gtk_box_append(GTK_BOX(bot), prev_lbl);

    if (r->unread_count > 0 && r->unread_badge && r->unread_badge[0]) {
        GtkWidget *badge = gtk_label_new(r->unread_badge);
        gtk_widget_add_css_class(badge, "bounce-badge");
        gtk_box_append(GTK_BOX(bot), badge);
    } else if (r->delivery != BOUNCE_DELIVERY_NONE) {
        GtkWidget *dl = bounce_delivery_icon_new(r->delivery, 14, r->delivery_label);
        if (dl) gtk_box_append(GTK_BOX(bot), dl);
    }
    gtk_box_append(GTK_BOX(mid), bot);
    gtk_box_append(GTK_BOX(hbox), mid);

    bounce_a11y_link_label_desc(row, title_lbl, prev_lbl);
    gtk_list_box_row_set_child(GTK_LIST_BOX_ROW(row), hbox);

    ThreadRowCtx *ctx = g_new0(ThreadRowCtx, 1);
    ctx->kind = r->kind;
    ctx->id = g_strdup(r->id);
    ctx->is_note_to_self = r->is_note_to_self;
    ctx->is_pending_invite = r->is_pending_invite;
    ctx->muted = r->muted;
    ctx->blocked = r->blocked;
    g_object_set_data_full(G_OBJECT(row), "thread-ctx", ctx, thread_row_ctx_free);

    GtkGesture *rclick = gtk_gesture_click_new();
    gtk_gesture_single_set_button(GTK_GESTURE_SINGLE(rclick), GDK_BUTTON_SECONDARY);
    g_signal_connect(rclick, "pressed", G_CALLBACK(on_thread_right_click), row);
    gtk_widget_add_controller(row, GTK_EVENT_CONTROLLER(rclick));

    gtk_list_box_append(GTK_LIST_BOX(g_bounce.thread_list_box), row);
    if (g_bounce.active_thread_id && r->id &&
        g_bounce.active_kind == r->kind && strcmp(g_bounce.active_thread_id, r->id) == 0) {
        gtk_list_box_select_row(GTK_LIST_BOX(g_bounce.thread_list_box), GTK_LIST_BOX_ROW(row));
    }
    g_thread_build_count++;
}

void bounce_shell_threads_commit(gboolean scroll_to_top) {
    GtkWidget *list_stack = g_object_get_data(G_OBJECT(g_bounce.sidebar_box), "list-stack");
    if (list_stack) {
        gtk_stack_set_visible_child_name(GTK_STACK(list_stack),
                                         g_thread_build_count > 0 ? "list" : "empty");
    }
    if (scroll_to_top && g_bounce.thread_scroll) {
        GtkAdjustment *adj = gtk_scrolled_window_get_vadjustment(GTK_SCROLLED_WINDOW(g_bounce.thread_scroll));
        if (adj) gtk_adjustment_set_value(adj, 0.0);
    }
}

void bounce_shell_show_split(void) {
    bounce_camera_stop();
    g_clear_pointer(&g_bounce.current_subview, g_free);
    g_clear_pointer(&g_bounce.subview_target_id, g_free);
    bounce_clear_box(g_bounce.subview_slot);
    gtk_stack_set_visible_child_name(GTK_STACK(g_bounce.shell_stack),
                                     g_bounce.is_narrow ? "narrow" : "split");
    if (g_bounce.is_narrow) {
        gtk_stack_set_visible_child_name(GTK_STACK(g_bounce.narrow_stack),
                                         g_bounce.detail_active ? "detail" : "sidebar");
    }
}

typedef struct {
    char *key;
    GtkWidget *widget;
    gulong changed_handler_id;
} SubviewEditableEntry;

static void subview_editable_free(gpointer p) {
    SubviewEditableEntry *e = (SubviewEditableEntry *)p;
    if (!e) return;
    g_free(e->key);
    g_free(e);
}

void bounce_subview_register_scroll(GtkWidget *root, GtkWidget *scroll) {
    if (!root || !scroll) return;
    g_object_set_data(G_OBJECT(root), "subview-scroll", scroll);
}

void bounce_subview_register_editable(GtkWidget *root, const char *key, GtkWidget *widget, gulong changed_handler_id) {
    if (!root || !key || !widget) return;
    GPtrArray *arr = g_object_get_data(G_OBJECT(root), "subview-editables");
    if (!arr) {
        arr = g_ptr_array_new_with_free_func(subview_editable_free);
        g_object_set_data_full(G_OBJECT(root), "subview-editables", arr, (GDestroyNotify)g_ptr_array_unref);
    }
    SubviewEditableEntry *e = g_new0(SubviewEditableEntry, 1);
    e->key = g_strdup(key);
    e->widget = widget;
    e->changed_handler_id = changed_handler_id;
    g_ptr_array_add(arr, e);
}

typedef struct {
    char *key;
    char *text;
    gboolean had_focus;
    gboolean was_dirty;
    gboolean is_textview;
    int cursor_pos;
    int sel_start;
    int sel_end;
    gboolean has_sel;
} CapturedEditableState;

static void captured_editable_free(gpointer p) {
    CapturedEditableState *s = (CapturedEditableState *)p;
    if (!s) return;
    g_free(s->key);
    g_free(s->text);
    g_free(s);
}

static gboolean widget_or_descendant_has_focus(GtkWidget *w) {
    if (!w || !g_bounce.window) return FALSE;
    GtkWidget *fw = gtk_window_get_focus(GTK_WINDOW(g_bounce.window));
    return fw != NULL && (fw == w || gtk_widget_is_ancestor(fw, w));
}

typedef struct {
    GtkWidget *scroll;
    double value;
} RestoreScrollCtx;

static gboolean restore_scroll_idle_cb(gpointer data) {
    RestoreScrollCtx *ctx = (RestoreScrollCtx *)data;
    if (ctx->scroll) {
        g_object_remove_weak_pointer(G_OBJECT(ctx->scroll), (gpointer *)&ctx->scroll);
        GtkAdjustment *vadj = gtk_scrolled_window_get_vadjustment(GTK_SCROLLED_WINDOW(ctx->scroll));
        if (vadj) {
            double max_v = gtk_adjustment_get_upper(vadj) - gtk_adjustment_get_page_size(vadj);
            if (max_v < 0) max_v = 0;
            gtk_adjustment_set_value(vadj, ctx->value > max_v ? max_v : ctx->value);
        }
    }
    g_free(ctx);
    return G_SOURCE_REMOVE;
}

void bounce_shell_show_subview(const char *name, const char *target_id, GtkWidget *content) {
    gboolean same_subview = (g_bounce.current_subview != NULL &&
                             name != NULL &&
                             strcmp(g_bounce.current_subview, name) == 0 &&
                             g_strcmp0(g_bounce.subview_target_id, target_id) == 0);

    double saved_scroll_v = 0.0;
    gboolean have_saved_scroll = FALSE;
    GPtrArray *captured = NULL;

    if (same_subview) {
        GtkWidget *old_root = gtk_widget_get_first_child(g_bounce.subview_slot);
        if (old_root) {
            GtkWidget *old_scroll = g_object_get_data(G_OBJECT(old_root), "subview-scroll");
            if (old_scroll && GTK_IS_SCROLLED_WINDOW(old_scroll)) {
                GtkAdjustment *vadj = gtk_scrolled_window_get_vadjustment(GTK_SCROLLED_WINDOW(old_scroll));
                if (vadj) {
                    saved_scroll_v = gtk_adjustment_get_value(vadj);
                    have_saved_scroll = (saved_scroll_v > 0.0);
                }
            }
            GPtrArray *old_eds = g_object_get_data(G_OBJECT(old_root), "subview-editables");
            if (old_eds && old_eds->len > 0) {
                captured = g_ptr_array_new_with_free_func(captured_editable_free);
                for (guint i = 0; i < old_eds->len; i++) {
                    SubviewEditableEntry *e = g_ptr_array_index(old_eds, i);
                    if (!e || !e->widget) continue;
                    gboolean focused = widget_or_descendant_has_focus(e->widget);
                    const char *orig = g_object_get_data(G_OBJECT(e->widget), "orig-text");
                    if (GTK_IS_EDITABLE(e->widget)) {
                        const char *cur = gtk_editable_get_text(GTK_EDITABLE(e->widget));
                        gboolean dirty = (orig != NULL && g_strcmp0(cur, orig) != 0);
                        if (focused || dirty) {
                            CapturedEditableState *st = g_new0(CapturedEditableState, 1);
                            st->key = g_strdup(e->key);
                            st->text = g_strdup(cur ? cur : "");
                            st->had_focus = focused;
                            st->was_dirty = dirty;
                            st->is_textview = FALSE;
                            st->cursor_pos = gtk_editable_get_position(GTK_EDITABLE(e->widget));
                            st->has_sel = gtk_editable_get_selection_bounds(GTK_EDITABLE(e->widget),
                                                                            &st->sel_start, &st->sel_end);
                            g_ptr_array_add(captured, st);
                        }
                    } else if (GTK_IS_TEXT_VIEW(e->widget)) {
                        GtkTextBuffer *buf = gtk_text_view_get_buffer(GTK_TEXT_VIEW(e->widget));
                        GtkTextIter s_it, e_it;
                        gtk_text_buffer_get_bounds(buf, &s_it, &e_it);
                        g_autofree char *cur = gtk_text_buffer_get_text(buf, &s_it, &e_it, FALSE);
                        gboolean dirty = (orig != NULL && g_strcmp0(cur, orig) != 0);
                        if (focused || dirty) {
                            CapturedEditableState *st = g_new0(CapturedEditableState, 1);
                            st->key = g_strdup(e->key);
                            st->text = g_strdup(cur ? cur : "");
                            st->had_focus = focused;
                            st->was_dirty = dirty;
                            st->is_textview = TRUE;
                            GtkTextIter ins_it, bnd_it;
                            gtk_text_buffer_get_iter_at_mark(buf, &ins_it, gtk_text_buffer_get_insert(buf));
                            gtk_text_buffer_get_iter_at_mark(buf, &bnd_it, gtk_text_buffer_get_selection_bound(buf));
                            st->sel_start = gtk_text_iter_get_offset(&ins_it);
                            st->sel_end = gtk_text_iter_get_offset(&bnd_it);
                            g_ptr_array_add(captured, st);
                        }
                    }
                }
            }
        }
    }

    if (!same_subview) {
        bounce_camera_stop();
    }
    g_free(g_bounce.current_subview);
    g_bounce.current_subview = g_strdup(name);
    g_free(g_bounce.subview_target_id);
    g_bounce.subview_target_id = target_id ? g_strdup(target_id) : NULL;

    bounce_clear_box(g_bounce.subview_slot);
    gtk_box_append(GTK_BOX(g_bounce.subview_slot), content);
    gtk_stack_set_visible_child_name(GTK_STACK(g_bounce.shell_stack), "subview");

    if (captured && captured->len > 0) {
        GPtrArray *new_eds = g_object_get_data(G_OBJECT(content), "subview-editables");
        if (new_eds) {
            for (guint i = 0; i < captured->len; i++) {
                CapturedEditableState *st = g_ptr_array_index(captured, i);
                for (guint j = 0; j < new_eds->len; j++) {
                    SubviewEditableEntry *e = g_ptr_array_index(new_eds, j);
                    if (!e || !e->widget || strcmp(e->key, st->key) != 0) continue;
                    if (!st->is_textview && GTK_IS_EDITABLE(e->widget)) {
                        if (e->changed_handler_id) {
                            g_signal_handler_block(e->widget, e->changed_handler_id);
                        }
                        gtk_editable_set_text(GTK_EDITABLE(e->widget), st->text);
                        if (e->changed_handler_id) {
                            g_signal_handler_unblock(e->widget, e->changed_handler_id);
                        }
                        if (st->had_focus) {
                            gtk_widget_grab_focus(e->widget);
                        }
                        if (st->has_sel) {
                            gtk_editable_select_region(GTK_EDITABLE(e->widget), st->sel_start, st->sel_end);
                        } else {
                            gtk_editable_set_position(GTK_EDITABLE(e->widget), st->cursor_pos);
                        }
                    } else if (st->is_textview && GTK_IS_TEXT_VIEW(e->widget)) {
                        GtkTextBuffer *buf = gtk_text_view_get_buffer(GTK_TEXT_VIEW(e->widget));
                        if (!st->was_dirty && e->changed_handler_id) {
                            g_signal_handler_block(buf, e->changed_handler_id);
                        }
                        gtk_text_buffer_set_text(buf, st->text, -1);
                        if (!st->was_dirty && e->changed_handler_id) {
                            g_signal_handler_unblock(buf, e->changed_handler_id);
                        }
                        GtkTextIter ins_it, bnd_it;
                        gtk_text_buffer_get_iter_at_offset(buf, &ins_it, st->sel_start);
                        gtk_text_buffer_get_iter_at_offset(buf, &bnd_it, st->sel_end);
                        gtk_text_buffer_select_range(buf, &ins_it, &bnd_it);
                        if (st->had_focus) {
                            gtk_widget_grab_focus(e->widget);
                        }
                    }
                    break;
                }
            }
        }
    }
    if (captured) {
        g_ptr_array_unref(captured);
    }

    if (have_saved_scroll) {
        GtkWidget *new_scroll = g_object_get_data(G_OBJECT(content), "subview-scroll");
        if (new_scroll && GTK_IS_SCROLLED_WINDOW(new_scroll)) {
            RestoreScrollCtx *sctx = g_new0(RestoreScrollCtx, 1);
            sctx->scroll = new_scroll;
            sctx->value = saved_scroll_v;
            g_object_add_weak_pointer(G_OBJECT(new_scroll), (gpointer *)&sctx->scroll);
            g_idle_add(restore_scroll_idle_cb, sctx);
        }
    }
}

void bounce_smoke_subview_set_editable(const char *key, const char *text) {
    if (!g_bounce.subview_slot || !key) return;
    GtkWidget *root = gtk_widget_get_first_child(g_bounce.subview_slot);
    if (!root) return;
    GPtrArray *eds = g_object_get_data(G_OBJECT(root), "subview-editables");
    if (!eds) return;
    for (guint i = 0; i < eds->len; i++) {
        SubviewEditableEntry *e = g_ptr_array_index(eds, i);
        if (!e || !e->widget || strcmp(e->key, key) != 0) continue;
        if (GTK_IS_EDITABLE(e->widget)) {
            gtk_editable_set_text(GTK_EDITABLE(e->widget), text ? text : "");
        } else if (GTK_IS_TEXT_VIEW(e->widget)) {
            GtkTextBuffer *buf = gtk_text_view_get_buffer(GTK_TEXT_VIEW(e->widget));
            gtk_text_buffer_set_text(buf, text ? text : "", -1);
        }
        return;
    }
}

char *bounce_smoke_subview_get_editable(const char *key) {
    if (!g_bounce.subview_slot || !key) return NULL;
    GtkWidget *root = gtk_widget_get_first_child(g_bounce.subview_slot);
    if (!root) return NULL;
    GPtrArray *eds = g_object_get_data(G_OBJECT(root), "subview-editables");
    if (!eds) return NULL;
    for (guint i = 0; i < eds->len; i++) {
        SubviewEditableEntry *e = g_ptr_array_index(eds, i);
        if (!e || !e->widget || strcmp(e->key, key) != 0) continue;
        if (GTK_IS_EDITABLE(e->widget)) {
            return g_strdup(gtk_editable_get_text(GTK_EDITABLE(e->widget)));
        } else if (GTK_IS_TEXT_VIEW(e->widget)) {
            GtkTextBuffer *buf = gtk_text_view_get_buffer(GTK_TEXT_VIEW(e->widget));
            GtkTextIter s, end;
            gtk_text_buffer_get_bounds(buf, &s, &end);
            return gtk_text_buffer_get_text(buf, &s, &end, FALSE);
        }
    }
    return NULL;
}
