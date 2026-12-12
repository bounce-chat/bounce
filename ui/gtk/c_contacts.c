//go:build (linux && !android) || freebsd || openbsd

#include "c_ui.h"
#include "_cgo_export.h"
#include <ctype.h>
#include <string.h>

static void on_subview_back(GtkButton *btn, gpointer data) {
    (void)btn; (void)data;
    goBounceCloseSubview();
}

// --- Contacts Screen ---

static void on_contacts_search(GtkSearchEntry *e, gpointer data) {
    (void)data;
    goBounceContactsSearch((char *)gtk_editable_get_text(GTK_EDITABLE(e)));
}

static void on_contacts_add(GtkButton *b, gpointer data) {
    (void)b; (void)data;
    goBounceOpenDestination((char *)"add_contact");
}

static void on_contact_row_dm(GtkListBox *lb, GtkListBoxRow *row, gpointer data) {
    (void)lb; (void)data;
    const char *uid = g_object_get_data(G_OBJECT(row), "user-id");
    if (uid) goBounceOpenThread((int)BOUNCE_THREAD_DM, (char *)uid);
}

static void on_contact_info_btn(GtkButton *b, gpointer data) {
    (void)b;
    const char *uid = (const char *)data;
    if (uid) goBounceOpenContactProfile((char *)uid);
}

static char section_letter_for(const char *name) {
    if (!name || !name[0]) return '#';
    unsigned char c = (unsigned char)name[0];
    if (isalpha(c)) return (char)toupper(c);
    return '#';
}

void bounce_contacts_show(const char *search_query, gboolean device_revoked,
                          gboolean has_self, const char *self_id,
                          const BounceContactRowData *active, int active_count,
                          const BounceContactRowData *blocked, int blocked_count) {
    GtkWidget *root = gtk_box_new(GTK_ORIENTATION_VERTICAL, 0);

    g_autofree char *title = bounce_tr("contacts_title");
    g_autofree char *back = bounce_tr("action_back");
    g_autofree char *add_lbl = bounce_tr("add_contact");
    GtkWidget *add_btn = gtk_button_new_with_label(add_lbl);
    gtk_widget_set_sensitive(add_btn, !device_revoked);
    g_signal_connect(add_btn, "clicked", G_CALLBACK(on_contacts_add), NULL);

    GtkWidget *hdr = bounce_subview_header(title, back, G_CALLBACK(on_subview_back), NULL, add_btn);
    gtk_box_append(GTK_BOX(root), hdr);

    GtkWidget *col = gtk_box_new(GTK_ORIENTATION_VERTICAL, 12);

    GtkWidget *search = gtk_search_entry_new();
    g_autofree char *shint = bounce_tr("contacts_search_hint");
    g_object_set(search, "placeholder-text", shint, NULL);
    bounce_a11y_set_label(search, shint);
    if (search_query && search_query[0]) {
        gtk_editable_set_text(GTK_EDITABLE(search), search_query);
    }
    gulong search_sig = g_signal_connect(search, "search-changed", G_CALLBACK(on_contacts_search), NULL);
    bounce_subview_register_editable(root, "contacts-search", search, search_sig);
    gtk_box_append(GTK_BOX(col), search);

    // Pinned Note to Self row (no online dot, no info button)
    if (has_self && self_id && self_id[0] && (!search_query || !search_query[0])) {
        GtkWidget *slb = bounce_listbox_new();
        g_signal_connect(slb, "row-activated", G_CALLBACK(on_contact_row_dm), NULL);
        g_autofree char *nts = bounce_tr("contacts_note_to_self");
        g_autofree char *nts_sub = bounce_tr("contacts_note_to_self_subtitle");
        GtkWidget *row = gtk_list_box_row_new();
        GtkWidget *hb = gtk_box_new(GTK_ORIENTATION_HORIZONTAL, 10);
        gtk_widget_set_margin_start(hb, 12); gtk_widget_set_margin_end(hb, 12);
        gtk_widget_set_margin_top(hb, 10); gtk_widget_set_margin_bottom(hb, 10);
        GtkWidget *av = bounce_avatar_new(36, "", 0, 0, 0, NULL, 0, FALSE, TRUE, nts);
        GtkWidget *tb = gtk_box_new(GTK_ORIENTATION_VERTICAL, 2);
        GtkWidget *tl = gtk_label_new(nts);
        gtk_label_set_xalign(GTK_LABEL(tl), 0.0f);
        gtk_widget_add_css_class(tl, "bounce-row-title");
        GtkWidget *sl = gtk_label_new(nts_sub);
        gtk_label_set_xalign(GTK_LABEL(sl), 0.0f);
        gtk_widget_add_css_class(sl, "dim-label");
        gtk_widget_add_css_class(sl, "caption");
        gtk_box_append(GTK_BOX(tb), tl);
        gtk_box_append(GTK_BOX(tb), sl);
        gtk_box_append(GTK_BOX(hb), av);
        gtk_box_append(GTK_BOX(hb), tb);
        bounce_a11y_link_label_desc(row, tl, sl);
        gtk_list_box_row_set_child(GTK_LIST_BOX_ROW(row), hb);
        g_object_set_data_full(G_OBJECT(row), "user-id", g_strdup(self_id), g_free);
        gtk_list_box_append(GTK_LIST_BOX(slb), row);
        gtk_box_append(GTK_BOX(col), slb);
    }

    if (active_count == 0 && blocked_count == 0) {
        g_autofree char *et = bounce_tr((search_query && search_query[0]) ? "contacts_no_results" : "contacts_empty_title");
        GtkWidget *el = gtk_label_new(et);
        gtk_widget_add_css_class(el, "heading");
        gtk_widget_set_margin_top(el, 24);
        gtk_box_append(GTK_BOX(col), el);
        if (!search_query || !search_query[0]) {
            g_autofree char *eb = bounce_tr("contacts_empty_body");
            GtkWidget *ebl = gtk_label_new(eb);
            gtk_widget_add_css_class(ebl, "dim-label");
            gtk_label_set_wrap(GTK_LABEL(ebl), TRUE);
            gtk_label_set_justify(GTK_LABEL(ebl), GTK_JUSTIFY_CENTER);
            gtk_box_append(GTK_BOX(col), ebl);
        }
    }

    // Alphabetically grouped active contacts
    char cur_letter = 0;
    GtkWidget *cur_lb = NULL;
    for (int i = 0; i < active_count; i++) {
        const BounceContactRowData *c = &active[i];
        char L = section_letter_for(c->display_name);
        if (L != cur_letter) {
            cur_letter = L;
            char hdr_s[2] = { L, 0 };
            GtkWidget *sec = bounce_section_new(hdr_s);
            cur_lb = bounce_listbox_new();
            g_signal_connect(cur_lb, "row-activated", G_CALLBACK(on_contact_row_dm), NULL);
            gtk_box_append(GTK_BOX(sec), cur_lb);
            gtk_box_append(GTK_BOX(col), sec);
        }
        GtkWidget *row = gtk_list_box_row_new();
        GtkWidget *hb = gtk_box_new(GTK_ORIENTATION_HORIZONTAL, 10);
        gtk_widget_set_margin_start(hb, 12); gtk_widget_set_margin_end(hb, 12);
        gtk_widget_set_margin_top(hb, 8); gtk_widget_set_margin_bottom(hb, 8);

        GtkWidget *av = bounce_avatar_new(36, c->initial, c->r, c->g, c->b,
                                          c->avatar_bytes, c->avatar_len, c->online, FALSE, c->display_name);
        gtk_box_append(GTK_BOX(hb), av);

        GtkWidget *tb = gtk_box_new(GTK_ORIENTATION_VERTICAL, 1);
        gtk_widget_set_hexpand(tb, TRUE);
        gtk_widget_set_valign(tb, GTK_ALIGN_CENTER);
        GtkWidget *tl = gtk_label_new(c->display_name ? c->display_name : "");
        gtk_label_set_xalign(GTK_LABEL(tl), 0.0f);
        gtk_label_set_ellipsize(GTK_LABEL(tl), PANGO_ELLIPSIZE_END);
        gtk_widget_set_hexpand(tl, TRUE);
        gtk_widget_add_css_class(tl, "bounce-row-title");
        gtk_box_append(GTK_BOX(tb), tl);

        GtkWidget *sl = NULL;
        if (c->self_name && c->self_name[0] && strcmp(c->self_name, c->display_name) != 0) {
            sl = gtk_label_new(c->self_name);
            gtk_label_set_xalign(GTK_LABEL(sl), 0.0f);
            gtk_label_set_ellipsize(GTK_LABEL(sl), PANGO_ELLIPSIZE_END);
            gtk_widget_set_hexpand(sl, TRUE);
            gtk_widget_add_css_class(sl, "dim-label");
            gtk_widget_add_css_class(sl, "caption");
            gtk_box_append(GTK_BOX(tb), sl);
        }
        gtk_box_append(GTK_BOX(hb), tb);

        if (c->muted) {
            GtkWidget *mi = gtk_image_new_from_icon_name("audio-volume-muted-symbolic");
            gtk_box_append(GTK_BOX(hb), mi);
        }

        char *uid_copy = g_strdup(c->id);
        g_object_set_data_full(G_OBJECT(row), "user-id", uid_copy, g_free);

        GtkWidget *ibtn = gtk_button_new_from_icon_name("dialog-information-symbolic");
        gtk_widget_add_css_class(ibtn, "flat");
        char *dlbl = goBounceFormatContactDetails(c->display_name ? (char *)c->display_name : (char *)"");
        bounce_a11y_set_label(ibtn, dlbl);
        gtk_widget_set_tooltip_text(ibtn, dlbl);
        free(dlbl);
        g_signal_connect(ibtn, "clicked", G_CALLBACK(on_contact_info_btn), uid_copy);
        gtk_box_append(GTK_BOX(hb), ibtn);

        bounce_a11y_link_label_desc(row, tl, sl);
        gtk_list_box_row_set_child(GTK_LIST_BOX_ROW(row), hb);
        gtk_list_box_append(GTK_LIST_BOX(cur_lb), row);
    }

    // Dimmed Blocked section at bottom
    if (blocked_count > 0) {
        g_autofree char *bh = bounce_tr("contacts_blocked_section");
        g_autofree char *bbadge = bounce_tr("contacts_blocked_badge");
        GtkWidget *sec = bounce_section_new(bh);
        GtkWidget *blb = bounce_listbox_new();
        g_signal_connect(blb, "row-activated", G_CALLBACK(on_contact_row_dm), NULL);
        for (int i = 0; i < blocked_count; i++) {
            const BounceContactRowData *c = &blocked[i];
            GtkWidget *row = gtk_list_box_row_new();
            gtk_widget_add_css_class(row, "bounce-dim-row");
            GtkWidget *hb = gtk_box_new(GTK_ORIENTATION_HORIZONTAL, 10);
            gtk_widget_set_margin_start(hb, 12); gtk_widget_set_margin_end(hb, 12);
            gtk_widget_set_margin_top(hb, 8); gtk_widget_set_margin_bottom(hb, 8);

            GtkWidget *av = bounce_avatar_new(36, c->initial, c->r, c->g, c->b,
                                              c->avatar_bytes, c->avatar_len, FALSE, FALSE, c->display_name);
            GtkWidget *tl = gtk_label_new(c->display_name ? c->display_name : "");
            gtk_label_set_xalign(GTK_LABEL(tl), 0.0f);
            gtk_label_set_ellipsize(GTK_LABEL(tl), PANGO_ELLIPSIZE_END);
            gtk_widget_set_hexpand(tl, TRUE);
            GtkWidget *bdg = gtk_label_new(bbadge);
            gtk_widget_add_css_class(bdg, "bounce-badge-danger");

            char *uid_copy = g_strdup(c->id);
            g_object_set_data_full(G_OBJECT(row), "user-id", uid_copy, g_free);

            GtkWidget *ibtn = gtk_button_new_from_icon_name("dialog-information-symbolic");
            gtk_widget_add_css_class(ibtn, "flat");
            g_signal_connect(ibtn, "clicked", G_CALLBACK(on_contact_info_btn), uid_copy);

            gtk_box_append(GTK_BOX(hb), av);
            gtk_box_append(GTK_BOX(hb), tl);
            gtk_box_append(GTK_BOX(hb), bdg);
            gtk_box_append(GTK_BOX(hb), ibtn);
            bounce_a11y_link_label_desc(row, tl, bdg);
            gtk_list_box_row_set_child(GTK_LIST_BOX_ROW(row), hb);
            gtk_list_box_append(GTK_LIST_BOX(blb), row);
        }
        gtk_box_append(GTK_BOX(sec), blb);
        gtk_box_append(GTK_BOX(col), sec);
    }

    GtkWidget *scroll = bounce_clamped_scroll(col, 620);
    bounce_subview_register_scroll(root, scroll);
    gtk_box_append(GTK_BOX(root), scroll);
    bounce_shell_show_subview("contacts", NULL, root);
}

// --- Add Contact Screen (My Code + Scan with Embedded Live Camera & Paste) ---

static GtkWidget *g_ac_qr_pic = NULL;
static GtkWidget *g_ac_code_entry = NULL;
static GtkWidget *g_ac_scan_status = NULL;
static GtkWidget *g_ac_scan_spinner = NULL;
static GtkWidget *g_ac_cam_holder = NULL;

static void on_ac_copy_code(GtkButton *b, gpointer data) {
    (void)b;
    const char *txt = gtk_editable_get_text(GTK_EDITABLE(data));
    if (txt && txt[0]) bounce_gtk_copy_to_clipboard(txt, TRUE);
}

static void on_ac_paste_done(GObject *src, GAsyncResult *res, gpointer data) {
    g_autoptr(GError) err = NULL;
    g_autofree char *txt = gdk_clipboard_read_text_finish(GDK_CLIPBOARD(src), res, &err);
    if (!err && txt && GTK_IS_EDITABLE(data)) {
        gtk_editable_set_text(GTK_EDITABLE(data), txt);
    }
}

static void on_ac_paste_btn(GtkButton *b, gpointer data) {
    (void)b;
    GdkDisplay *d = gdk_display_get_default();
    if (d) gdk_clipboard_read_text_async(gdk_display_get_clipboard(d), NULL, on_ac_paste_done, data);
}

static void on_ac_submit(GtkWidget *w, gpointer data) {
    (void)w;
    const char *code = gtk_editable_get_text(GTK_EDITABLE(data));
    bounce_camera_stop();
    goBounceAddContactSubmit((char *)code);
}

static void on_ac_tab_changed(GObject *stack, GParamSpec *pspec, gpointer data) {
    (void)pspec; (void)data;
    const char *name = gtk_stack_get_visible_child_name(GTK_STACK(stack));
    if (name && strcmp(name, "scan") == 0) {
        if (g_ac_cam_holder) {
            bounce_clear_box(g_ac_cam_holder);
            g_autofree char *ph = bounce_tr("qr_point_at_code");
            g_autofree char *ua = bounce_tr("qr_camera_unavailable");
            gtk_box_append(GTK_BOX(g_ac_cam_holder),
                           bounce_camera_widget_new(BOUNCE_CAM_ADD_CONTACT, ph, ua));
        }
    } else {
        bounce_camera_stop();
    }
}

void bounce_add_contact_show(const char *code_text, const uint8_t *qr_png, int qr_len,
                             const char *scan_status, gboolean scan_busy, gboolean scan_error) {
    GtkWidget *root = gtk_box_new(GTK_ORIENTATION_VERTICAL, 0);
    g_autofree char *title = bounce_tr("add_contact");
    g_autofree char *back = bounce_tr("action_back");
    GtkWidget *hdr = bounce_subview_header(title, back, G_CALLBACK(on_subview_back), NULL, NULL);
    gtk_box_append(GTK_BOX(root), hdr);

    GtkWidget *stack = gtk_stack_new();
    GtkWidget *switcher = gtk_stack_switcher_new();
    gtk_stack_switcher_set_stack(GTK_STACK_SWITCHER(switcher), GTK_STACK(stack));
    gtk_widget_set_halign(switcher, GTK_ALIGN_CENTER);
    gtk_widget_set_margin_top(switcher, 10);
    gtk_box_append(GTK_BOX(root), switcher);

    // Tab 1: My code
    GtkWidget *my_col = gtk_box_new(GTK_ORIENTATION_VERTICAL, 12);
    g_autofree char *si = bounce_tr("add_contact_share_instructions");
    GtkWidget *sil = gtk_label_new(si);
    gtk_label_set_wrap(GTK_LABEL(sil), TRUE);
    gtk_label_set_justify(GTK_LABEL(sil), GTK_JUSTIFY_CENTER);
    gtk_box_append(GTK_BOX(my_col), sil);

    g_ac_qr_pic = gtk_picture_new();
    gtk_widget_set_size_request(g_ac_qr_pic, 240, 240);
    gtk_widget_set_halign(g_ac_qr_pic, GTK_ALIGN_CENTER);
    g_autofree char *qrd = bounce_tr("qr_code_description");
    bounce_a11y_set_label(g_ac_qr_pic, qrd);
    if (qr_png && qr_len > 0) {
        g_autoptr(GdkTexture) tex = bounce_texture_from_bytes(qr_png, qr_len);
        if (tex) gtk_picture_set_paintable(GTK_PICTURE(g_ac_qr_pic), GDK_PAINTABLE(tex));
    }
    gtk_box_append(GTK_BOX(my_col), g_ac_qr_pic);

    GtkWidget *crow = gtk_box_new(GTK_ORIENTATION_HORIZONTAL, 8);
    g_ac_code_entry = gtk_entry_new();
    gtk_editable_set_editable(GTK_EDITABLE(g_ac_code_entry), FALSE);
    gtk_widget_set_hexpand(g_ac_code_entry, TRUE);
    if (code_text) gtk_editable_set_text(GTK_EDITABLE(g_ac_code_entry), code_text);
    g_autofree char *clbl = bounce_tr("add_contact_code_label");
    bounce_a11y_set_label(g_ac_code_entry, clbl);
    g_autofree char *copy_lbl = bounce_tr("action_copy");
    GtkWidget *cbtn = gtk_button_new_with_label(copy_lbl);
    g_signal_connect(cbtn, "clicked", G_CALLBACK(on_ac_copy_code), g_ac_code_entry);
    gtk_box_append(GTK_BOX(crow), g_ac_code_entry);
    gtk_box_append(GTK_BOX(crow), cbtn);
    gtk_box_append(GTK_BOX(my_col), crow);

    g_autofree char *bo = bounce_tr("add_contact_both_online");
    GtkWidget *bol = gtk_label_new(bo);
    gtk_widget_add_css_class(bol, "dim-label");
    gtk_label_set_wrap(GTK_LABEL(bol), TRUE);
    gtk_label_set_justify(GTK_LABEL(bol), GTK_JUSTIFY_CENTER);
    gtk_box_append(GTK_BOX(my_col), bol);

    // Tab 2: Scan (embedded camera + paste directly on tab)
    GtkWidget *scan_col = gtk_box_new(GTK_ORIENTATION_VERTICAL, 12);
    g_autofree char *sci = bounce_tr("add_contact_scan_instructions");
    GtkWidget *scil = gtk_label_new(sci);
    gtk_label_set_wrap(GTK_LABEL(scil), TRUE);
    gtk_label_set_justify(GTK_LABEL(scil), GTK_JUSTIFY_CENTER);
    gtk_box_append(GTK_BOX(scan_col), scil);

    g_ac_cam_holder = gtk_box_new(GTK_ORIENTATION_VERTICAL, 4);
    gtk_box_append(GTK_BOX(scan_col), g_ac_cam_holder);

    g_autofree char *pl = bounce_tr("qr_paste_label");
    g_autofree char *pb = bounce_tr("qr_paste_from_clipboard");
    g_autofree char *sb = bounce_tr("qr_paste_submit");
    GtkWidget *plbl = gtk_label_new(pl);
    gtk_label_set_xalign(GTK_LABEL(plbl), 0.0f);
    gtk_box_append(GTK_BOX(scan_col), plbl);

    GtkWidget *prow = gtk_box_new(GTK_ORIENTATION_HORIZONTAL, 8);
    GtkWidget *pentry = gtk_entry_new();
    gtk_widget_set_hexpand(pentry, TRUE);
    bounce_a11y_link_label_desc(pentry, plbl, NULL);
    g_signal_connect(pentry, "activate", G_CALLBACK(on_ac_submit), pentry);
    GtkWidget *pbtn = gtk_button_new_with_label(pb);
    g_signal_connect(pbtn, "clicked", G_CALLBACK(on_ac_paste_btn), pentry);
    gtk_box_append(GTK_BOX(prow), pentry);
    gtk_box_append(GTK_BOX(prow), pbtn);
    gtk_box_append(GTK_BOX(scan_col), prow);

    GtkWidget *sub_btn = gtk_button_new_with_label(sb);
    gtk_widget_add_css_class(sub_btn, "suggested-action");
    g_signal_connect(sub_btn, "clicked", G_CALLBACK(on_ac_submit), pentry);
    gtk_box_append(GTK_BOX(scan_col), sub_btn);

    GtkWidget *st_row = gtk_box_new(GTK_ORIENTATION_HORIZONTAL, 8);
    gtk_widget_set_halign(st_row, GTK_ALIGN_CENTER);
    g_ac_scan_spinner = gtk_spinner_new();
    gtk_widget_set_visible(g_ac_scan_spinner, scan_busy);
    if (scan_busy) gtk_spinner_start(GTK_SPINNER(g_ac_scan_spinner));
    g_ac_scan_status = gtk_label_new(scan_status ? scan_status : "");
    gtk_label_set_wrap(GTK_LABEL(g_ac_scan_status), TRUE);
    if (scan_error) gtk_widget_add_css_class(g_ac_scan_status, "bounce-error-text");
    gtk_box_append(GTK_BOX(st_row), g_ac_scan_spinner);
    gtk_box_append(GTK_BOX(st_row), g_ac_scan_status);
    gtk_box_append(GTK_BOX(scan_col), st_row);

    g_autofree char *t1 = bounce_tr("add_contact_tab_my_code");
    g_autofree char *t2 = bounce_tr("add_contact_tab_scan");
    gtk_stack_add_titled(GTK_STACK(stack), bounce_clamped_scroll(my_col, 480), "my_code", t1);
    gtk_stack_add_titled(GTK_STACK(stack), bounce_clamped_scroll(scan_col, 480), "scan", t2);
    g_signal_connect(stack, "notify::visible-child-name", G_CALLBACK(on_ac_tab_changed), NULL);

    gtk_box_append(GTK_BOX(root), stack);
    bounce_shell_show_subview("add_contact", NULL, root);
}

void bounce_add_contact_update_code(const char *code_text, const uint8_t *qr_png, int qr_len) {
    if (!g_bounce.current_subview || strcmp(g_bounce.current_subview, "add_contact") != 0) return;
    if (g_ac_code_entry && GTK_IS_EDITABLE(g_ac_code_entry) && code_text) {
        gtk_editable_set_text(GTK_EDITABLE(g_ac_code_entry), code_text);
    }
    if (g_ac_qr_pic && GTK_IS_PICTURE(g_ac_qr_pic) && qr_png && qr_len > 0) {
        g_autoptr(GdkTexture) tex = bounce_texture_from_bytes(qr_png, qr_len);
        if (tex) gtk_picture_set_paintable(GTK_PICTURE(g_ac_qr_pic), GDK_PAINTABLE(tex));
    }
}

void bounce_add_contact_update_scan_status(const char *status, gboolean busy, gboolean is_error) {
    if (!g_bounce.current_subview || strcmp(g_bounce.current_subview, "add_contact") != 0) return;
    if (g_ac_scan_spinner && GTK_IS_SPINNER(g_ac_scan_spinner)) {
        gtk_widget_set_visible(g_ac_scan_spinner, busy);
        if (busy) gtk_spinner_start(GTK_SPINNER(g_ac_scan_spinner));
        else gtk_spinner_stop(GTK_SPINNER(g_ac_scan_spinner));
    }
    if (g_ac_scan_status && GTK_IS_LABEL(g_ac_scan_status)) {
        gtk_label_set_text(GTK_LABEL(g_ac_scan_status), status ? status : "");
        if (is_error) gtk_widget_add_css_class(g_ac_scan_status, "bounce-error-text");
        else gtk_widget_remove_css_class(g_ac_scan_status, "bounce-error-text");
        if (status && status[0]) bounce_a11y_announce(g_bounce.window, status, is_error);
    }
}

// --- Contact Profile Screen ---

typedef struct {
    char *user_id;
    GtkWidget *alias_entry;
    GtkWidget *notes_view;
    GtkWidget *notes_save_btn;
    guint notes_timer;
} ContactProfileCtx;

static void cp_ctx_free(gpointer p) {
    ContactProfileCtx *c = (ContactProfileCtx *)p;
    if (!c) return;
    if (c->notes_timer) g_source_remove(c->notes_timer);
    g_free(c->user_id);
    g_free(c);
}

static void on_cp_message(GtkButton *b, gpointer data) {
    (void)b;
    ContactProfileCtx *c = (ContactProfileCtx *)data;
    goBounceOpenThread((int)BOUNCE_THREAD_DM, c->user_id);
}

static void on_cp_cancel_alias(GtkButton *b, gpointer data) {
    (void)b;
    GtkWidget *entry = GTK_WIDGET(data);
    const char *orig = g_object_get_data(G_OBJECT(entry), "orig-text");
    gtk_editable_set_text(GTK_EDITABLE(entry), orig ? orig : "");
}

static void on_cp_save_alias(GtkWidget *w, gpointer data) {
    (void)w;
    ContactProfileCtx *c = (ContactProfileCtx *)data;
    const char *a = gtk_editable_get_text(GTK_EDITABLE(c->alias_entry));
    g_object_set_data_full(G_OBJECT(c->alias_entry), "orig-text", g_strdup(a ? a : ""), g_free);
    goBounceAliasUser(c->user_id, (char *)a);
}

static void cp_notes_commit(ContactProfileCtx *c) {
    if (!c) return;
    if (c->notes_timer) {
        g_source_remove(c->notes_timer);
        c->notes_timer = 0;
    }
    if (!c->notes_view || !GTK_IS_TEXT_VIEW(c->notes_view)) return;
    GtkTextBuffer *buf = gtk_text_view_get_buffer(GTK_TEXT_VIEW(c->notes_view));
    GtkTextIter s, e;
    gtk_text_buffer_get_bounds(buf, &s, &e);
    g_autofree char *txt = gtk_text_buffer_get_text(buf, &s, &e, FALSE);
    g_object_set_data_full(G_OBJECT(c->notes_view), "orig-text", g_strdup(txt ? txt : ""), g_free);
    if (c->notes_save_btn) {
        gtk_widget_set_sensitive(c->notes_save_btn, FALSE);
    }
    goBounceSetUserNotes(c->user_id, txt);
}

static gboolean cp_notes_save_cb(gpointer data) {
    ContactProfileCtx *c = (ContactProfileCtx *)data;
    c->notes_timer = 0;
    cp_notes_commit(c);
    return G_SOURCE_REMOVE;
}

static void on_cp_save_notes(GtkButton *b, gpointer data) {
    (void)b;
    cp_notes_commit((ContactProfileCtx *)data);
}

static void on_cp_notes_changed(GtkTextBuffer *buf, gpointer data) {
    ContactProfileCtx *c = (ContactProfileCtx *)data;
    if (!c || !c->notes_view) return;
    GtkTextIter s, e;
    gtk_text_buffer_get_bounds(buf, &s, &e);
    g_autofree char *cur = gtk_text_buffer_get_text(buf, &s, &e, FALSE);
    const char *orig = g_object_get_data(G_OBJECT(c->notes_view), "orig-text");
    gboolean dirty = (g_strcmp0(cur ? cur : "", orig ? orig : "") != 0);
    if (c->notes_save_btn) {
        gtk_widget_set_sensitive(c->notes_save_btn, dirty);
    }
    if (c->notes_timer) {
        g_source_remove(c->notes_timer);
        c->notes_timer = 0;
    }
    if (dirty) {
        c->notes_timer = g_timeout_add(2000, cp_notes_save_cb, c);
    }
}

static void on_cp_retention(GObject *dd, GParamSpec *pspec, gpointer data) {
    (void)pspec;
    ContactProfileCtx *c = (ContactProfileCtx *)data;
    int idx = (int)gtk_drop_down_get_selected(GTK_DROP_DOWN(dd));
    goBounceSetDMRetention(c->user_id, idx);
}

static void on_cp_mute_row(GtkListBox *lb, GtkListBoxRow *row, gpointer data) {
    (void)lb; (void)row;
    ContactProfileCtx *c = (ContactProfileCtx *)data;
    goBounceToggleOrPickMute((int)BOUNCE_THREAD_DM, c->user_id);
}

static void on_cp_rr_override(GObject *dd, GParamSpec *pspec, gpointer data) {
    (void)pspec;
    ContactProfileCtx *c = (ContactProfileCtx *)data;
    goBounceSetDMPrivacyOverride(c->user_id, 0, (int)gtk_drop_down_get_selected(GTK_DROP_DOWN(dd)));
}

static void on_cp_ti_override(GObject *dd, GParamSpec *pspec, gpointer data) {
    (void)pspec;
    ContactProfileCtx *c = (ContactProfileCtx *)data;
    goBounceSetDMPrivacyOverride(c->user_id, 1, (int)gtk_drop_down_get_selected(GTK_DROP_DOWN(dd)));
}

static void on_cp_common_group(GtkListBox *lb, GtkListBoxRow *row, gpointer data) {
    (void)lb; (void)data;
    const char *gid = g_object_get_data(G_OBJECT(row), "group-id");
    if (gid) goBounceOpenGroupInfo((char *)gid);
}

static void on_cp_copy_uid(GtkButton *b, gpointer data) {
    (void)b;
    bounce_gtk_copy_to_clipboard((const char *)data, TRUE);
}

static void on_cp_danger_btn(GtkButton *b, gpointer data) {
    const char *act = g_object_get_data(G_OBJECT(b), "danger-act");
    ContactProfileCtx *c = (ContactProfileCtx *)data;
    if (act && c) goBounceContactDangerAction(c->user_id, (char *)act);
}

static void on_cp_avatar_click(GtkButton *b, gpointer data) {
    (void)b;
    ContactProfileCtx *c = (ContactProfileCtx *)data;
    goBounceOpenUserAvatarViewer(c->user_id);
}

void bounce_contact_profile_show(const char *user_id, const char *display_name,
                                 const char *self_name, const char *alias,
                                 const char *provenance, const char *status_text,
                                 gboolean online, gboolean blocked, gboolean open_in_list,
                                 const char *notes, int retention_idx, const char *custom_retention,
                                 gboolean muted, const char *mute_subtitle,
                                 int rr_override_idx, const char *rr_default_label,
                                 int ti_override_idx, const char *ti_default_label,
                                 const char **common_group_ids, const char **common_group_names, int common_count,
                                 const char *introduced_on,
                                 const char *initial, uint8_t r, uint8_t g, uint8_t b,
                                 const uint8_t *avatar_bytes, int avatar_len, gboolean has_photo) {
    (void)self_name;
    GtkWidget *root = gtk_box_new(GTK_ORIENTATION_VERTICAL, 0);
    g_autofree char *title = bounce_tr("contact_profile_title");
    g_autofree char *back = bounce_tr("action_back");
    gtk_box_append(GTK_BOX(root), bounce_subview_header(title, back, G_CALLBACK(on_subview_back), NULL, NULL));

    ContactProfileCtx *ctx = g_new0(ContactProfileCtx, 1);
    ctx->user_id = g_strdup(user_id);
    g_object_set_data_full(G_OBJECT(root), "cp-ctx", ctx, cp_ctx_free);

    GtkWidget *col = gtk_box_new(GTK_ORIENTATION_VERTICAL, 14);

    // Header block
    GtkWidget *av = bounce_avatar_new(180, initial, r, g, b, avatar_bytes, avatar_len, online, FALSE, display_name);
    if (has_photo) {
        GtkWidget *ab = gtk_button_new();
        gtk_widget_add_css_class(ab, "flat");
        gtk_widget_add_css_class(ab, "bounce-avatar-btn");
        gtk_widget_set_halign(ab, GTK_ALIGN_CENTER);
        gtk_button_set_child(GTK_BUTTON(ab), av);
        g_signal_connect(ab, "clicked", G_CALLBACK(on_cp_avatar_click), ctx);
        gtk_box_append(GTK_BOX(col), ab);
    } else {
        gtk_box_append(GTK_BOX(col), av);
    }

    GtkWidget *dn = gtk_label_new(display_name ? display_name : "");
    gtk_label_set_xalign(GTK_LABEL(dn), 0.5f);
    gtk_label_set_ellipsize(GTK_LABEL(dn), PANGO_ELLIPSIZE_END);
    gtk_widget_set_hexpand(dn, TRUE);
    if (display_name && display_name[0]) gtk_widget_set_tooltip_text(dn, display_name);
    gtk_widget_add_css_class(dn, "bounce-locked-title");
    gtk_box_append(GTK_BOX(col), dn);

    if (provenance && provenance[0]) {
        GtkWidget *pr = gtk_label_new(provenance);
        gtk_label_set_xalign(GTK_LABEL(pr), 0.5f);
        gtk_label_set_ellipsize(GTK_LABEL(pr), PANGO_ELLIPSIZE_END);
        gtk_widget_set_hexpand(pr, TRUE);
        gtk_widget_set_tooltip_text(pr, provenance);
        gtk_widget_add_css_class(pr, "dim-label");
        gtk_box_append(GTK_BOX(col), pr);
    }
    if (status_text && status_text[0]) {
        GtkWidget *st = gtk_label_new(status_text);
        gtk_widget_add_css_class(st, "caption");
        gtk_box_append(GTK_BOX(col), st);
    }
    if (blocked) {
        g_autofree char *bb = bounce_tr("contact_blocked_banner");
        gtk_box_append(GTK_BOX(col), bounce_banner_new(BOUNCE_BANNER_ERROR, bb, NULL, NULL, NULL, FALSE, NULL, NULL));
    }

    g_autofree char *msg_lbl = bounce_tr("contact_message");
    GtkWidget *mbtn = gtk_button_new_with_label(msg_lbl);
    gtk_widget_add_css_class(mbtn, "suggested-action");
    gtk_widget_set_halign(mbtn, GTK_ALIGN_CENTER);
    g_signal_connect(mbtn, "clicked", G_CALLBACK(on_cp_message), ctx);
    gtk_box_append(GTK_BOX(col), mbtn);

    // Nickname inline edit
    g_autofree char *al_lbl = bounce_tr("contact_alias_label");
    g_autofree char *al_help = bounce_tr("contact_alias_help");
    g_autofree char *al_save = bounce_tr("contact_alias_save");
    GtkWidget *al_sec = bounce_section_new(al_lbl);
    GtkWidget *al_row = gtk_box_new(GTK_ORIENTATION_HORIZONTAL, 8);
    ctx->alias_entry = gtk_entry_new();
    gtk_entry_set_max_length(GTK_ENTRY(ctx->alias_entry), 128);
    gtk_widget_set_hexpand(ctx->alias_entry, TRUE);
    if (alias) gtk_editable_set_text(GTK_EDITABLE(ctx->alias_entry), alias);
    g_object_set_data_full(G_OBJECT(ctx->alias_entry), "orig-text", g_strdup(alias ? alias : ""), g_free);
    bounce_subview_register_editable(root, "cp-alias", ctx->alias_entry, 0);
    bounce_a11y_set_label(ctx->alias_entry, al_lbl);
    g_signal_connect(ctx->alias_entry, "activate", G_CALLBACK(on_cp_save_alias), ctx);
    g_autofree char *al_can = bounce_tr("action_cancel");
    gtk_box_append(GTK_BOX(al_row), ctx->alias_entry);
    bounce_append_save_cancel_buttons(al_row, al_save, G_CALLBACK(on_cp_save_alias), ctx,
                                      al_can, G_CALLBACK(on_cp_cancel_alias), ctx->alias_entry);
    gtk_box_append(GTK_BOX(al_sec), al_row);
    GtkWidget *ah = gtk_label_new(al_help);
    gtk_label_set_xalign(GTK_LABEL(ah), 0.0f);
    gtk_label_set_wrap(GTK_LABEL(ah), TRUE);
    gtk_widget_add_css_class(ah, "dim-label");
    gtk_widget_add_css_class(ah, "caption");
    gtk_box_append(GTK_BOX(al_sec), ah);
    gtk_box_append(GTK_BOX(col), al_sec);

    // Private notes (auto-save after 2s debounce, plus explicit checkmark button)
    g_autofree char *n_hdr = bounce_tr("contact_notes");
    g_autofree char *n_help = bounce_tr("contact_notes_help");
    g_autofree char *n_save = bounce_tr("action_save");
    GtkWidget *n_sec = bounce_section_new(n_hdr);
    GtkWidget *n_scroll = gtk_scrolled_window_new();
    gtk_scrolled_window_set_policy(GTK_SCROLLED_WINDOW(n_scroll), GTK_POLICY_NEVER, GTK_POLICY_AUTOMATIC);
    gtk_widget_set_size_request(n_scroll, -1, 90);
    gtk_widget_add_css_class(n_scroll, "bounce-composer-text");
    ctx->notes_view = gtk_text_view_new();
    gtk_text_view_set_wrap_mode(GTK_TEXT_VIEW(ctx->notes_view), GTK_WRAP_WORD_CHAR);
    bounce_a11y_set_label(ctx->notes_view, n_hdr);
    GtkTextBuffer *nbuf = gtk_text_view_get_buffer(GTK_TEXT_VIEW(ctx->notes_view));
    if (notes && notes[0]) gtk_text_buffer_set_text(nbuf, notes, -1);
    g_object_set_data_full(G_OBJECT(ctx->notes_view), "orig-text", g_strdup(notes ? notes : ""), g_free);
    gulong notes_sig = g_signal_connect(nbuf, "changed", G_CALLBACK(on_cp_notes_changed), ctx);
    bounce_subview_register_editable(root, "cp-notes", ctx->notes_view, notes_sig);
    gtk_scrolled_window_set_child(GTK_SCROLLED_WINDOW(n_scroll), ctx->notes_view);
    gtk_box_append(GTK_BOX(n_sec), n_scroll);
    GtkWidget *n_footer = gtk_box_new(GTK_ORIENTATION_HORIZONTAL, 8);
    GtkWidget *nh = gtk_label_new(n_help);
    gtk_label_set_xalign(GTK_LABEL(nh), 0.0f);
    gtk_label_set_wrap(GTK_LABEL(nh), TRUE);
    gtk_widget_set_hexpand(nh, TRUE);
    gtk_widget_set_valign(nh, GTK_ALIGN_CENTER);
    gtk_widget_add_css_class(nh, "dim-label");
    gtk_widget_add_css_class(nh, "caption");
    gtk_box_append(GTK_BOX(n_footer), nh);
    ctx->notes_save_btn = gtk_button_new_from_icon_name("object-select-symbolic");
    if (n_save && n_save[0]) {
        gtk_widget_set_tooltip_text(ctx->notes_save_btn, n_save);
        bounce_a11y_set_label(ctx->notes_save_btn, n_save);
    }
    gtk_widget_set_valign(ctx->notes_save_btn, GTK_ALIGN_START);
    gtk_widget_set_sensitive(ctx->notes_save_btn, FALSE);
    g_signal_connect(ctx->notes_save_btn, "clicked", G_CALLBACK(on_cp_save_notes), ctx);
    gtk_box_append(GTK_BOX(n_footer), ctx->notes_save_btn);
    gtk_box_append(GTK_BOX(n_sec), n_footer);
    gtk_box_append(GTK_BOX(col), n_sec);

    // Disappearing messages + Notifications + Privacy
    GtkWidget *prefs_lb = bounce_listbox_new();
    g_autofree char *r_off = bounce_tr("retention_off");
    g_autofree char *r_1h  = bounce_tr("retention_1_hour");
    g_autofree char *r_1d  = bounce_tr("retention_1_day");
    g_autofree char *r_1w  = bounce_tr("retention_1_week");
    g_autofree char *r_4w  = bounce_tr("retention_4_weeks");
    const char *r_items[6] = { r_off, r_1h, r_1d, r_1w, r_4w, custom_retention };
    int r_count = (custom_retention && custom_retention[0]) ? 6 : 5;
    g_autofree char *rl = bounce_tr("contact_retention_label");
    g_autofree char *rh = bounce_tr("contact_retention_help");
    GtkWidget *rdd = NULL;
    gtk_list_box_append(GTK_LIST_BOX(prefs_lb), bounce_combo_row_new(rl, rh, r_items, r_count, retention_idx, &rdd));
    g_signal_connect(rdd, "notify::selected", G_CALLBACK(on_cp_retention), ctx);

    g_autofree char *o_on  = bounce_tr("override_on");
    g_autofree char *o_off = bounce_tr("override_off");
    const char *rr_items[3] = { rr_default_label, o_on, o_off };
    const char *ti_items[3] = { ti_default_label, o_on, o_off };
    g_autofree char *s_rr = bounce_tr("settings_read_receipts");
    g_autofree char *s_rrh = bounce_tr("contact_read_receipts_help");
    g_autofree char *s_ti = bounce_tr("settings_typing_indicators");
    g_autofree char *s_tih = bounce_tr("contact_typing_indicators_help");
    GtkWidget *rr_dd = NULL, *ti_dd = NULL;
    gtk_list_box_append(GTK_LIST_BOX(prefs_lb), bounce_combo_row_new(s_rr, s_rrh, rr_items, 3, rr_override_idx, &rr_dd));
    gtk_list_box_append(GTK_LIST_BOX(prefs_lb), bounce_combo_row_new(s_ti, s_tih, ti_items, 3, ti_override_idx, &ti_dd));
    g_signal_connect(rr_dd, "notify::selected", G_CALLBACK(on_cp_rr_override), ctx);
    g_signal_connect(ti_dd, "notify::selected", G_CALLBACK(on_cp_ti_override), ctx);
    gtk_box_append(GTK_BOX(col), prefs_lb);

    // Unified Mute/Unmute row
    g_autofree char *not_h = bounce_tr("contact_notifications");
    GtkWidget *nsec = bounce_section_new(not_h);
    GtkWidget *nlb = bounce_listbox_new();
    g_signal_connect(nlb, "row-activated", G_CALLBACK(on_cp_mute_row), ctx);
    g_autofree char *m_title = bounce_tr(muted ? "conv_unmute" : "conv_mute");
    gtk_list_box_append(GTK_LIST_BOX(nlb), bounce_action_row_new(m_title, mute_subtitle, NULL, TRUE));
    gtk_box_append(GTK_BOX(nsec), nlb);
    gtk_box_append(GTK_BOX(col), nsec);

    // Groups in common
    g_autofree char *gc_h = bounce_tr("contact_groups_in_common");
    GtkWidget *gc_sec = bounce_section_new(gc_h);
    if (common_count == 0) {
        g_autofree char *none = bounce_tr("contact_groups_none");
        GtkWidget *nl = gtk_label_new(none);
        gtk_label_set_xalign(GTK_LABEL(nl), 0.0f);
        gtk_widget_add_css_class(nl, "dim-label");
        gtk_box_append(GTK_BOX(gc_sec), nl);
    } else {
        GtkWidget *glb = bounce_listbox_new();
        g_signal_connect(glb, "row-activated", G_CALLBACK(on_cp_common_group), NULL);
        for (int i = 0; i < common_count; i++) {
            GtkWidget *row = bounce_action_row_new(common_group_names[i], NULL, NULL, TRUE);
            bounce_row_ellipsize_title(row);
            g_object_set_data_full(G_OBJECT(row), "group-id", g_strdup(common_group_ids[i]), g_free);
            gtk_list_box_append(GTK_LIST_BOX(glb), row);
        }
        gtk_box_append(GTK_BOX(gc_sec), glb);
    }
    gtk_box_append(GTK_BOX(col), gc_sec);

    // Collapsible Advanced section
    g_autofree char *adv_lbl = bounce_tr("contact_advanced");
    GtkWidget *exp = gtk_expander_new(adv_lbl);
    GtkWidget *adv_box = gtk_box_new(GTK_ORIENTATION_VERTICAL, 8);
    gtk_widget_set_margin_top(adv_box, 8);
    GtkWidget *uid_row = gtk_box_new(GTK_ORIENTATION_HORIZONTAL, 8);
    g_autofree char *uid_l = bounce_tr("contact_user_id");
    g_autofree char *uid_prefix = g_strdup_printf("%s:", uid_l);
    GtkWidget *up = gtk_label_new(uid_prefix);
    gtk_widget_add_css_class(up, "dim-label");
    GtkWidget *ul = gtk_label_new(user_id);
    gtk_label_set_xalign(GTK_LABEL(ul), 0.0f);
    gtk_label_set_selectable(GTK_LABEL(ul), TRUE);
    gtk_label_set_ellipsize(GTK_LABEL(ul), PANGO_ELLIPSIZE_MIDDLE);
    gtk_widget_set_hexpand(ul, TRUE);
    bounce_a11y_link_label_desc(ul, up, NULL);
    g_autofree char *cp_l = bounce_tr("action_copy");
    GtkWidget *cp_b = gtk_button_new_with_label(cp_l);
    g_signal_connect(cp_b, "clicked", G_CALLBACK(on_cp_copy_uid), ctx->user_id);
    gtk_box_append(GTK_BOX(uid_row), up);
    gtk_box_append(GTK_BOX(uid_row), ul);
    gtk_box_append(GTK_BOX(uid_row), cp_b);
    gtk_box_append(GTK_BOX(adv_box), uid_row);
    if (introduced_on && introduced_on[0]) {
        GtkWidget *il = gtk_label_new(introduced_on);
        gtk_label_set_xalign(GTK_LABEL(il), 0.0f);
        gtk_widget_add_css_class(il, "dim-label");
        gtk_box_append(GTK_BOX(adv_box), il);
    }
    gtk_expander_set_child(GTK_EXPANDER(exp), adv_box);
    gtk_box_append(GTK_BOX(col), exp);

    // Danger Zone
    g_autofree char *dz_h = bounce_tr("contact_danger_zone");
    GtkWidget *dz = bounce_section_new(dz_h);
    GtkWidget *dz_box = gtk_box_new(GTK_ORIENTATION_VERTICAL, 8);

    g_autofree char *hs_lbl = bounce_tr(open_in_list ? "thread_action_hide" : "contact_show_chat");
    GtkWidget *hs_btn = gtk_button_new_with_label(hs_lbl);
    g_object_set_data(G_OBJECT(hs_btn), "danger-act", (gpointer)(open_in_list ? "hide" : "show"));
    g_signal_connect(hs_btn, "clicked", G_CALLBACK(on_cp_danger_btn), ctx);
    gtk_box_append(GTK_BOX(dz_box), hs_btn);

    g_autofree char *clr_lbl = bounce_tr("thread_action_clear_history");
    GtkWidget *clr_btn = gtk_button_new_with_label(clr_lbl);
    gtk_widget_add_css_class(clr_btn, "destructive-action");
    g_object_set_data(G_OBJECT(clr_btn), "danger-act", (gpointer)"clear");
    g_signal_connect(clr_btn, "clicked", G_CALLBACK(on_cp_danger_btn), ctx);
    gtk_box_append(GTK_BOX(dz_box), clr_btn);

    g_autofree char *blk_lbl = bounce_tr(blocked ? "thread_action_unblock_user" : "thread_action_block_user");
    GtkWidget *blk_btn = gtk_button_new_with_label(blk_lbl);
    if (!blocked) gtk_widget_add_css_class(blk_btn, "destructive-action");
    g_object_set_data(G_OBJECT(blk_btn), "danger-act", (gpointer)(blocked ? "unblock" : "block"));
    g_signal_connect(blk_btn, "clicked", G_CALLBACK(on_cp_danger_btn), ctx);
    gtk_box_append(GTK_BOX(dz_box), blk_btn);

    gtk_box_append(GTK_BOX(dz), dz_box);
    gtk_box_append(GTK_BOX(col), dz);

    GtkWidget *scroll = bounce_clamped_scroll(col, 620);
    bounce_subview_register_scroll(root, scroll);
    gtk_box_append(GTK_BOX(root), scroll);
    bounce_shell_show_subview("contact_profile", user_id, root);
}
