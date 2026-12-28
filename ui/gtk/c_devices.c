//go:build (linux && !android) || freebsd || openbsd

#include "c_ui.h"
#include "_cgo_export.h"
#include <string.h>

static void on_dev_subview_back(GtkButton *b, gpointer data) {
    (void)b; (void)data;
    goBounceCloseSubview();
}

static void on_dev_link_clicked(GtkButton *b, gpointer data) {
    (void)b; (void)data;
    goBounceOpenDestination((char *)"link_device");
}

typedef struct {
    char *id;
    char *name;
    char *fallback_label;
    char **listener_labels;
    char **listener_addresses;
    int listener_count;
    char *last_seen;
    char *created;
    gboolean is_local;
} DeviceRowCtx;

static void dev_ctx_free(gpointer p) {
    DeviceRowCtx *c = (DeviceRowCtx *)p;
    if (!c) return;
    g_free(c->id);
    g_free(c->name);
    g_free(c->fallback_label);
    for (int i = 0; i < c->listener_count; i++) {
        g_free(c->listener_labels[i]);
        g_free(c->listener_addresses[i]);
    }
    g_free(c->listener_labels);
    g_free(c->listener_addresses);
    g_free(c->last_seen);
    g_free(c->created);
    g_free(c);
}

typedef struct {
    char *id;
    char *name;
    GtkWidget *entry;
    GtkWidget *win;
    GtkWidget *listeners_lb;
    GtkWidget *last_seen_row;
    GtkWidget *created_row;
} EditDevCtx;

static EditDevCtx *g_active_edit_dev = NULL;

static void edit_dev_ctx_free(gpointer p) {
    EditDevCtx *c = (EditDevCtx *)p;
    if (!c) return;
    if (g_active_edit_dev == c) {
        g_active_edit_dev = NULL;
    }
    g_free(c->id);
    g_free(c->name);
    g_free(c);
}

const char *bounce_devices_get_edit_id(void) {
    if (!g_active_edit_dev || !g_active_edit_dev->id) return NULL;
    return g_active_edit_dev->id;
}

static void populate_device_listeners_listbox(GtkWidget *lb, const char **labels, const char **addresses, int count) {
    if (!lb || !GTK_IS_LIST_BOX(lb)) return;
    GtkWidget *child = gtk_widget_get_first_child(lb);
    while (child) {
        GtkWidget *next = gtk_widget_get_next_sibling(child);
        gtk_list_box_remove(GTK_LIST_BOX(lb), child);
        child = next;
    }
    for (int i = 0; i < count; i++) {
        const char *lbl = (labels && labels[i]) ? labels[i] : "";
        const char *addr = (addresses && addresses[i]) ? addresses[i] : "";
        gtk_list_box_append(GTK_LIST_BOX(lb), bounce_action_row_new(lbl, addr, NULL, FALSE));
    }
}

void bounce_devices_update_edit_modal(gboolean exists, const char *name,
                                      const char **listener_labels, const char **listener_addresses, int listener_count,
                                      const char *last_seen, const char *created) {
    EditDevCtx *c = g_active_edit_dev;
    if (!c || !c->win) return;
    if (!exists) {
        GtkWidget *win = c->win;
        g_active_edit_dev = NULL;
        bounce_modal_close(win);
        return;
    }
    if (c->listeners_lb) {
        populate_device_listeners_listbox(c->listeners_lb, listener_labels, listener_addresses, listener_count);
    }
    if (c->last_seen_row && last_seen) {
        GtkWidget *sub = g_object_get_data(G_OBJECT(c->last_seen_row), "subtitle-label");
        if (sub && GTK_IS_LABEL(sub)) gtk_label_set_text(GTK_LABEL(sub), last_seen);
    }
    if (c->created_row && created) {
        GtkWidget *sub = g_object_get_data(G_OBJECT(c->created_row), "subtitle-label");
        if (sub && GTK_IS_LABEL(sub)) gtk_label_set_text(GTK_LABEL(sub), created);
    }
    if (c->entry && GTK_IS_EDITABLE(c->entry) && name) {
        const char *cur = gtk_editable_get_text(GTK_EDITABLE(c->entry));
        const char *orig = g_object_get_data(G_OBJECT(c->entry), "orig-text");
        GtkWidget *fw = g_bounce.window ? gtk_window_get_focus(GTK_WINDOW(g_bounce.window)) : NULL;
        gboolean focused = (fw != NULL && (fw == c->entry || gtk_widget_is_ancestor(fw, c->entry)));
        gboolean dirty = (orig != NULL && g_strcmp0(cur, orig) != 0);
        if (!focused && !dirty) {
            gtk_editable_set_text(GTK_EDITABLE(c->entry), name);
            g_object_set_data_full(G_OBJECT(c->entry), "orig-text", g_strdup(name), g_free);
        }
        g_free(c->name);
        c->name = g_strdup(name);
    }
}

static void on_edit_dev_cancel(GtkButton *b, gpointer data) {
    (void)b;
    GtkWidget *entry = GTK_WIDGET(data);
    const char *orig = g_object_get_data(G_OBJECT(entry), "orig-text");
    gtk_editable_set_text(GTK_EDITABLE(entry), orig ? orig : "");
}

static void on_edit_dev_save(GtkWidget *w, gpointer data) {
    (void)w;
    EditDevCtx *c = (EditDevCtx *)data;
    const char *name = gtk_editable_get_text(GTK_EDITABLE(c->entry));
    char *id = g_strdup(c->id);
    char *nm = g_strdup(name);
    bounce_modal_close(c->win);
    goBounceRenameDevice(id, nm);
    g_free(id);
    g_free(nm);
}

static void on_revoke_confirmed(gpointer data) {
    char *id = (char *)data;
    goBounceRevokeDevice(id);
    g_free(id);
}

static void on_edit_dev_revoke(GtkButton *b, gpointer data) {
    (void)b;
    EditDevCtx *c = (EditDevCtx *)data;
    char *id = g_strdup(c->id);
    char *title = goBounceFormatRevokeDeviceTitle(c->name ? c->name : (char *)"");
    g_autofree char *body = bounce_tr("devices_revoke_body");
    g_autofree char *rev = bounce_tr("devices_revoke");
    g_autofree char *can = bounce_tr("action_cancel");
    bounce_modal_close(c->win);
    bounce_show_confirm_dialog(title, body, rev, can, TRUE, on_revoke_confirmed, id);
    free(title);
}

static void on_device_row_activated(GtkListBox *lb, GtkListBoxRow *row, gpointer data) {
    (void)lb; (void)data;
    DeviceRowCtx *d = g_object_get_data(G_OBJECT(row), "dev-ctx");
    if (!d) return;

    g_autofree char *title = bounce_tr("devices_details_title");
    GtkWidget *win = bounce_modal_new(title, 420, 340, FALSE);
    GtkWidget *vbox = gtk_box_new(GTK_ORIENTATION_VERTICAL, 12);
    gtk_widget_set_margin_start(vbox, 16); gtk_widget_set_margin_end(vbox, 16);
    gtk_widget_set_margin_top(vbox, 16); gtk_widget_set_margin_bottom(vbox, 16);

    g_autofree char *nl = bounce_tr("devices_device_name");
    GtkWidget *lbl = gtk_label_new(nl);
    gtk_label_set_xalign(GTK_LABEL(lbl), 0.0f);
    gtk_box_append(GTK_BOX(vbox), lbl);

    GtkWidget *nrow = gtk_box_new(GTK_ORIENTATION_HORIZONTAL, 8);
    GtkWidget *entry = gtk_entry_new();
    gtk_entry_set_max_length(GTK_ENTRY(entry), 128);
    gtk_widget_set_hexpand(entry, TRUE);
    if (d->name) gtk_editable_set_text(GTK_EDITABLE(entry), d->name);
    g_object_set_data_full(G_OBJECT(entry), "orig-text", g_strdup(d->name ? d->name : ""), g_free);
    bounce_a11y_link_label_desc(entry, lbl, NULL);

    EditDevCtx *ec = g_new0(EditDevCtx, 1);
    ec->id = g_strdup(d->id);
    ec->name = g_strdup((d->name && d->name[0]) ? d->name : d->fallback_label);
    ec->entry = entry;
    ec->win = win;
    g_active_edit_dev = ec;
    g_object_set_data_full(G_OBJECT(win), "edit-dev", ec, edit_dev_ctx_free);

    g_signal_connect(entry, "activate", G_CALLBACK(on_edit_dev_save), ec);
    g_autofree char *sv = bounce_tr("action_save");
    g_autofree char *cn = bounce_tr("action_cancel");
    gtk_box_append(GTK_BOX(nrow), entry);
    bounce_append_save_cancel_buttons(nrow, sv, G_CALLBACK(on_edit_dev_save), ec,
                                      cn, G_CALLBACK(on_edit_dev_cancel), entry);
    gtk_box_append(GTK_BOX(vbox), nrow);

    if (d->listener_count > 0) {
        GtkWidget *llb = bounce_listbox_new();
        populate_device_listeners_listbox(llb, (const char **)d->listener_labels, (const char **)d->listener_addresses, d->listener_count);
        ec->listeners_lb = llb;
        gtk_box_append(GTK_BOX(vbox), llb);
    }

    GtkWidget *ilb = bounce_listbox_new();
    g_autofree char *lsl = bounce_tr("devices_last_seen_label");
    g_autofree char *crl = bounce_tr("devices_created_label");
    ec->last_seen_row = bounce_action_row_new(lsl, d->last_seen, NULL, FALSE);
    ec->created_row = bounce_action_row_new(crl, d->created, NULL, FALSE);
    gtk_list_box_append(GTK_LIST_BOX(ilb), ec->last_seen_row);
    gtk_list_box_append(GTK_LIST_BOX(ilb), ec->created_row);
    gtk_box_append(GTK_BOX(vbox), ilb);

    if (!d->is_local) {
        g_autofree char *rv = bounce_tr("devices_revoke");
        GtkWidget *rbtn = gtk_button_new_with_label(rv);
        gtk_widget_add_css_class(rbtn, "destructive-action");
        g_signal_connect(rbtn, "clicked", G_CALLBACK(on_edit_dev_revoke), ec);
        gtk_box_append(GTK_BOX(vbox), rbtn);
    }

    bounce_modal_set_child(win, vbox);
    bounce_modal_present(win);
}

void bounce_devices_show(const BounceDeviceRowData *devices, int count) {
    GtkWidget *root = gtk_box_new(GTK_ORIENTATION_VERTICAL, 0);
    g_autofree char *title = bounce_tr("devices_title");
    g_autofree char *back = bounce_tr("action_back");
    g_autofree char *link = bounce_tr("link_device");

    GtkWidget *lbtn = gtk_button_new_with_label(link);
    gtk_widget_add_css_class(lbtn, "suggested-action");
    g_signal_connect(lbtn, "clicked", G_CALLBACK(on_dev_link_clicked), NULL);
    gtk_box_append(GTK_BOX(root), bounce_subview_header(title, back, G_CALLBACK(on_dev_subview_back), NULL, lbtn));

    GtkWidget *col = gtk_box_new(GTK_ORIENTATION_VERTICAL, 12);
    if (count == 0) {
        g_autofree char *em = bounce_tr("devices_empty");
        GtkWidget *el = gtk_label_new(em);
        gtk_widget_add_css_class(el, "dim-label");
        gtk_box_append(GTK_BOX(col), el);
    } else {
        GtkWidget *lb = bounce_listbox_new();
        g_signal_connect(lb, "row-activated", G_CALLBACK(on_device_row_activated), NULL);
        g_autofree char *enc_lbl = bounce_tr("devices_encrypted");
        for (int i = 0; i < count; i++) {
            const BounceDeviceRowData *d = &devices[i];
            GtkWidget *trailing = NULL;
            if (d->encrypted) {
                trailing = gtk_label_new(enc_lbl);
                gtk_widget_add_css_class(trailing, "bounce-badge-muted");
            }
            const char *disp = (d->name && d->name[0]) ? d->name : d->fallback_label;
            GtkWidget *row = bounce_action_row_new(disp, d->subtitle, trailing, TRUE);
            DeviceRowCtx *ctx = g_new0(DeviceRowCtx, 1);
            ctx->id = g_strdup(d->id);
            ctx->name = g_strdup(d->name ? d->name : "");
            ctx->fallback_label = g_strdup(d->fallback_label ? d->fallback_label : "");
            if (d->listener_count > 0 && d->listener_labels && d->listener_addresses) {
                ctx->listener_count = d->listener_count;
                ctx->listener_labels = g_new0(char *, d->listener_count);
                ctx->listener_addresses = g_new0(char *, d->listener_count);
                for (int j = 0; j < d->listener_count; j++) {
                    ctx->listener_labels[j] = g_strdup(d->listener_labels[j] ? d->listener_labels[j] : "");
                    ctx->listener_addresses[j] = g_strdup(d->listener_addresses[j] ? d->listener_addresses[j] : "");
                }
            }
            ctx->last_seen = g_strdup(d->last_seen_str ? d->last_seen_str : "");
            ctx->created = g_strdup(d->created_str ? d->created_str : "");
            ctx->is_local = d->is_local;
            g_object_set_data_full(G_OBJECT(row), "dev-ctx", ctx, dev_ctx_free);
            gtk_list_box_append(GTK_LIST_BOX(lb), row);
        }
        gtk_box_append(GTK_BOX(col), lb);
    }

    GtkWidget *scroll = bounce_clamped_scroll(col, 600);
    bounce_subview_register_scroll(root, scroll);
    gtk_box_append(GTK_BOX(root), scroll);
    bounce_shell_show_subview("devices", NULL, root);
}

// --- Link a Device Screen (Standard + Encrypted Tabs) ---

static GtkWidget *g_ld_qr_pic = NULL;
static GtkWidget *g_ld_code_entry = NULL;
static GtkWidget *g_ld_enc_status = NULL;
static GtkWidget *g_ld_enc_spinner = NULL;
static GtkWidget *g_ld_cam_holder = NULL;

static void on_ld_back(GtkButton *b, gpointer data) {
    (void)b; (void)data;
    bounce_camera_stop();
    goBounceCloseSubview();
}

static void on_ld_copy_code(GtkButton *b, gpointer data) {
    (void)b;
    const char *txt = gtk_editable_get_text(GTK_EDITABLE(data));
    if (txt && txt[0]) bounce_gtk_copy_to_clipboard(txt, TRUE);
}

static void on_ld_paste_done(GObject *src, GAsyncResult *res, gpointer data) {
    g_autoptr(GError) err = NULL;
    g_autofree char *txt = gdk_clipboard_read_text_finish(GDK_CLIPBOARD(src), res, &err);
    if (!err && txt && GTK_IS_EDITABLE(data)) {
        gtk_editable_set_text(GTK_EDITABLE(data), txt);
    }
}

static void on_ld_paste(GtkButton *b, gpointer data) {
    (void)b;
    GdkDisplay *d = gdk_display_get_default();
    if (d) gdk_clipboard_read_text_async(gdk_display_get_clipboard(d), NULL, on_ld_paste_done, data);
}

static void on_ld_enc_submit(GtkWidget *w, gpointer data) {
    (void)w;
    const char *code = gtk_editable_get_text(GTK_EDITABLE(data));
    bounce_camera_stop();
    goBounceLinkEncryptedSubmit((char *)code);
}

static void on_ld_tab_changed(GObject *stack, GParamSpec *pspec, gpointer data) {
    (void)pspec; (void)data;
    const char *name = gtk_stack_get_visible_child_name(GTK_STACK(stack));
    if (name && strcmp(name, "encrypted") == 0) {
        if (g_ld_cam_holder) {
            bounce_clear_box(g_ld_cam_holder);
            g_autofree char *ph = bounce_tr("qr_point_at_code");
            g_autofree char *ua = bounce_tr("qr_camera_unavailable");
            gtk_box_append(GTK_BOX(g_ld_cam_holder),
                           bounce_camera_widget_new(BOUNCE_CAM_LINK_ENCRYPTED, ph, ua));
        }
    } else {
        bounce_camera_stop();
    }
}

void bounce_link_device_show(const char *sync_code, const uint8_t *qr_png, int qr_len,
                             const char *enc_status, gboolean enc_busy, gboolean enc_error) {
    GtkWidget *root = gtk_box_new(GTK_ORIENTATION_VERTICAL, 0);
    g_autofree char *title = bounce_tr("devices_link_title");
    g_autofree char *back = bounce_tr("action_back");
    gtk_box_append(GTK_BOX(root), bounce_subview_header(title, back, G_CALLBACK(on_ld_back), NULL, NULL));

    GtkWidget *stack = gtk_stack_new();
    GtkWidget *switcher = gtk_stack_switcher_new();
    gtk_stack_switcher_set_stack(GTK_STACK_SWITCHER(switcher), GTK_STACK(stack));
    gtk_widget_set_halign(switcher, GTK_ALIGN_CENTER);
    gtk_widget_set_margin_top(switcher, 10);
    gtk_box_append(GTK_BOX(root), switcher);

    // Tab 1: Standard
    GtkWidget *std_col = gtk_box_new(GTK_ORIENTATION_VERTICAL, 12);
    g_autofree char *li = bounce_tr("devices_link_instructions");
    GtkWidget *lil = gtk_label_new(li);
    gtk_label_set_wrap(GTK_LABEL(lil), TRUE);
    gtk_label_set_justify(GTK_LABEL(lil), GTK_JUSTIFY_CENTER);
    gtk_box_append(GTK_BOX(std_col), lil);

    g_ld_qr_pic = gtk_picture_new();
    gtk_widget_set_size_request(g_ld_qr_pic, 240, 240);
    gtk_widget_set_halign(g_ld_qr_pic, GTK_ALIGN_CENTER);
    if (qr_png && qr_len > 0) {
        g_autoptr(GdkTexture) tex = bounce_texture_from_bytes(qr_png, qr_len);
        if (tex) gtk_picture_set_paintable(GTK_PICTURE(g_ld_qr_pic), GDK_PAINTABLE(tex));
    }
    gtk_box_append(GTK_BOX(std_col), g_ld_qr_pic);

    GtkWidget *crow = gtk_box_new(GTK_ORIENTATION_HORIZONTAL, 8);
    g_ld_code_entry = gtk_entry_new();
    gtk_editable_set_editable(GTK_EDITABLE(g_ld_code_entry), FALSE);
    gtk_widget_set_hexpand(g_ld_code_entry, TRUE);
    if (sync_code) gtk_editable_set_text(GTK_EDITABLE(g_ld_code_entry), sync_code);
    g_autofree char *cp = bounce_tr("action_copy");
    GtkWidget *cbtn = gtk_button_new_with_label(cp);
    g_signal_connect(cbtn, "clicked", G_CALLBACK(on_ld_copy_code), g_ld_code_entry);
    gtk_box_append(GTK_BOX(crow), g_ld_code_entry);
    gtk_box_append(GTK_BOX(crow), cbtn);
    gtk_box_append(GTK_BOX(std_col), crow);

    // Tab 2: Encrypted
    GtkWidget *enc_col = gtk_box_new(GTK_ORIENTATION_VERTICAL, 12);
    g_autofree char *ex = bounce_tr("devices_encrypted_explainer");
    GtkWidget *exl = gtk_label_new(ex);
    gtk_label_set_wrap(GTK_LABEL(exl), TRUE);
    gtk_label_set_justify(GTK_LABEL(exl), GTK_JUSTIFY_CENTER);
    gtk_box_append(GTK_BOX(enc_col), exl);

    g_ld_cam_holder = gtk_box_new(GTK_ORIENTATION_VERTICAL, 4);
    gtk_box_append(GTK_BOX(enc_col), g_ld_cam_holder);

    g_autofree char *pl = bounce_tr("qr_paste_label");
    g_autofree char *pb = bounce_tr("qr_paste_from_clipboard");
    g_autofree char *sb = bounce_tr("qr_paste_submit");
    GtkWidget *plbl = gtk_label_new(pl);
    gtk_label_set_xalign(GTK_LABEL(plbl), 0.0f);
    gtk_box_append(GTK_BOX(enc_col), plbl);

    GtkWidget *prow = gtk_box_new(GTK_ORIENTATION_HORIZONTAL, 8);
    GtkWidget *pentry = gtk_entry_new();
    gtk_widget_set_hexpand(pentry, TRUE);
    g_signal_connect(pentry, "activate", G_CALLBACK(on_ld_enc_submit), pentry);
    GtkWidget *pbtn = gtk_button_new_with_label(pb);
    g_signal_connect(pbtn, "clicked", G_CALLBACK(on_ld_paste), pentry);
    gtk_box_append(GTK_BOX(prow), pentry);
    gtk_box_append(GTK_BOX(prow), pbtn);
    gtk_box_append(GTK_BOX(enc_col), prow);

    GtkWidget *sbtn = gtk_button_new_with_label(sb);
    gtk_widget_add_css_class(sbtn, "suggested-action");
    g_signal_connect(sbtn, "clicked", G_CALLBACK(on_ld_enc_submit), pentry);
    gtk_box_append(GTK_BOX(enc_col), sbtn);

    GtkWidget *srow = gtk_box_new(GTK_ORIENTATION_HORIZONTAL, 8);
    gtk_widget_set_halign(srow, GTK_ALIGN_CENTER);
    g_ld_enc_spinner = gtk_spinner_new();
    gtk_widget_set_visible(g_ld_enc_spinner, enc_busy);
    if (enc_busy) gtk_spinner_start(GTK_SPINNER(g_ld_enc_spinner));
    g_ld_enc_status = gtk_label_new(enc_status ? enc_status : "");
    gtk_label_set_wrap(GTK_LABEL(g_ld_enc_status), TRUE);
    if (enc_error) gtk_widget_add_css_class(g_ld_enc_status, "bounce-error-text");
    gtk_box_append(GTK_BOX(srow), g_ld_enc_spinner);
    gtk_box_append(GTK_BOX(srow), g_ld_enc_status);
    gtk_box_append(GTK_BOX(enc_col), srow);

    g_autofree char *t1 = bounce_tr("devices_link_tab_standard");
    g_autofree char *t2 = bounce_tr("devices_link_tab_encrypted");
    gtk_stack_add_titled(GTK_STACK(stack), bounce_clamped_scroll(std_col, 480), "standard", t1);
    gtk_stack_add_titled(GTK_STACK(stack), bounce_clamped_scroll(enc_col, 480), "encrypted", t2);
    g_signal_connect(stack, "notify::visible-child-name", G_CALLBACK(on_ld_tab_changed), NULL);

    gtk_box_append(GTK_BOX(root), stack);
    bounce_shell_show_subview("link_device", NULL, root);
}

void bounce_link_device_update_code(const char *sync_code, const uint8_t *qr_png, int qr_len) {
    if (!g_bounce.current_subview || strcmp(g_bounce.current_subview, "link_device") != 0) return;
    if (g_ld_code_entry && GTK_IS_EDITABLE(g_ld_code_entry) && sync_code) {
        gtk_editable_set_text(GTK_EDITABLE(g_ld_code_entry), sync_code);
    }
    if (g_ld_qr_pic && GTK_IS_PICTURE(g_ld_qr_pic) && qr_png && qr_len > 0) {
        g_autoptr(GdkTexture) tex = bounce_texture_from_bytes(qr_png, qr_len);
        if (tex) gtk_picture_set_paintable(GTK_PICTURE(g_ld_qr_pic), GDK_PAINTABLE(tex));
    }
}

void bounce_link_device_update_enc_status(const char *status, gboolean busy, gboolean is_error) {
    if (!g_bounce.current_subview || strcmp(g_bounce.current_subview, "link_device") != 0) return;
    if (g_ld_enc_spinner && GTK_IS_SPINNER(g_ld_enc_spinner)) {
        gtk_widget_set_visible(g_ld_enc_spinner, busy);
        if (busy) gtk_spinner_start(GTK_SPINNER(g_ld_enc_spinner));
        else gtk_spinner_stop(GTK_SPINNER(g_ld_enc_spinner));
    }
    if (g_ld_enc_status && GTK_IS_LABEL(g_ld_enc_status)) {
        gtk_label_set_text(GTK_LABEL(g_ld_enc_status), status ? status : "");
        if (is_error) gtk_widget_add_css_class(g_ld_enc_status, "bounce-error-text");
        else gtk_widget_remove_css_class(g_ld_enc_status, "bounce-error-text");
    }
}

// --- Unmanageable Encrypted Device Global Modal ---

static void unmanageable_modal_cleared(gpointer data) {
    if (g_bounce.unmanageable_dialog == GTK_WIDGET(data)) {
        g_bounce.unmanageable_dialog = NULL;
        g_clear_pointer(&g_bounce.unmanageable_device_id, g_free);
    }
}

static void on_unmanageable_remove(GtkButton *b, gpointer data) {
    (void)b;
    char *did = g_strdup((const char *)data);
    if (g_bounce.unmanageable_dialog) {
        bounce_modal_close(g_bounce.unmanageable_dialog);
    }
    goBounceRevokeDevice(did);
    g_free(did);
}

static void on_unmanageable_keep(GtkButton *b, gpointer data) {
    (void)b; (void)data;
    if (g_bounce.unmanageable_dialog) {
        bounce_modal_close(g_bounce.unmanageable_dialog);
    }
}

void bounce_show_unmanageable_device_modal(const char *device_id, const char *device_name) {
    if (g_bounce.unmanageable_dialog) {
        bounce_modal_close(g_bounce.unmanageable_dialog);
    }
    g_free(g_bounce.unmanageable_device_id);
    g_bounce.unmanageable_device_id = g_strdup(device_id);

    g_autofree char *title = bounce_tr("devices_unmanageable_title");
    char *body = goBounceFormatUnmanageableBody(device_name ? (char *)device_name : (char *)"");
    g_autofree char *rm = bounce_tr("devices_unmanageable_remove");
    g_autofree char *kp = bounce_tr("devices_unmanageable_keep");

    GtkWidget *win = bounce_modal_new(title, 420, 220, FALSE);
    g_bounce.unmanageable_dialog = win;
    g_object_set_data_full(G_OBJECT(win), "unmanageable-guard", win, unmanageable_modal_cleared);

    GtkWidget *vbox = gtk_box_new(GTK_ORIENTATION_VERTICAL, 14);
    gtk_widget_set_margin_start(vbox, 18); gtk_widget_set_margin_end(vbox, 18);
    gtk_widget_set_margin_top(vbox, 18); gtk_widget_set_margin_bottom(vbox, 18);

    GtkWidget *bl = gtk_label_new(body);
    free(body);
    gtk_label_set_wrap(GTK_LABEL(bl), TRUE);
    gtk_label_set_xalign(GTK_LABEL(bl), 0.0f);
    gtk_box_append(GTK_BOX(vbox), bl);
    bounce_a11y_announce(g_bounce.window, title, TRUE);

    GtkWidget *btns = gtk_box_new(GTK_ORIENTATION_HORIZONTAL, 8);
    gtk_widget_set_halign(btns, GTK_ALIGN_END);
    GtkWidget *kbtn = gtk_button_new_with_label(kp);
    g_signal_connect(kbtn, "clicked", G_CALLBACK(on_unmanageable_keep), NULL);
    GtkWidget *rbtn = gtk_button_new_with_label(rm);
    gtk_widget_add_css_class(rbtn, "destructive-action");
    g_signal_connect(rbtn, "clicked", G_CALLBACK(on_unmanageable_remove), g_bounce.unmanageable_device_id);
    gtk_box_append(GTK_BOX(btns), kbtn);
    gtk_box_append(GTK_BOX(btns), rbtn);
    gtk_box_append(GTK_BOX(vbox), btns);

    bounce_modal_set_child(win, vbox);
    bounce_modal_present(win);
}

void bounce_dismiss_unmanageable_device_modal(const char *device_id) {
    if (g_bounce.unmanageable_dialog && g_bounce.unmanageable_device_id &&
        device_id && strcmp(g_bounce.unmanageable_device_id, device_id) == 0) {
        bounce_modal_close(g_bounce.unmanageable_dialog);
    }
}
