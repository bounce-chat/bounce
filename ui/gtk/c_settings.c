//go:build (linux && !android) || freebsd || openbsd

#include "c_ui.h"
#include "_cgo_export.h"
#include <string.h>

static void on_set_subview_back(GtkButton *b, gpointer data) {
    (void)b; (void)data;
    goBounceCloseSubview();
}

static void on_profile_name_cancel(GtkButton *b, gpointer data) {
    (void)b;
    GtkWidget *entry = GTK_WIDGET(data);
    const char *orig = g_object_get_data(G_OBJECT(entry), "orig-text");
    gtk_editable_set_text(GTK_EDITABLE(entry), orig ? orig : "");
}

static void on_profile_name_save(GtkWidget *w, gpointer data) {
    (void)w;
    const char *name = gtk_editable_get_text(GTK_EDITABLE(data));
    g_object_set_data_full(G_OBJECT(data), "orig-text", g_strdup(name ? name : ""), g_free);
    goBounceUpdateProfileName((char *)name);
}

static void on_profile_photo_picked(GObject *src, GAsyncResult *res, gpointer data) {
    (void)data;
    g_autoptr(GError) err = NULL;
    g_autoptr(GFile) f = gtk_file_dialog_open_finish(GTK_FILE_DIALOG(src), res, &err);
    if (!err && f) {
        g_autofree char *path = g_file_get_path(f);
        if (path) goBounceUpdateProfileImage(path);
    }
}

static void on_profile_change_photo(GtkButton *b, gpointer data) {
    (void)b; (void)data;
    GtkFileDialog *dlg = gtk_file_dialog_new();
    GtkFileFilter *flt = gtk_file_filter_new();
    gtk_file_filter_add_pixbuf_formats(flt);
    GListStore *filters = g_list_store_new(GTK_TYPE_FILE_FILTER);
    g_list_store_append(filters, flt);
    gtk_file_dialog_set_filters(dlg, G_LIST_MODEL(filters));
    gtk_file_dialog_open(dlg, GTK_WINDOW(g_bounce.window), NULL, on_profile_photo_picked, NULL);
    g_object_unref(flt);
    g_object_unref(filters);
    g_object_unref(dlg);
}

static void on_dm_ret_changed(GObject *dd, GParamSpec *pspec, gpointer data) {
    (void)pspec; (void)data;
    goBounceSetDefaultRetention(0, (int)gtk_drop_down_get_selected(GTK_DROP_DOWN(dd)));
}

static void on_grp_ret_changed(GObject *dd, GParamSpec *pspec, gpointer data) {
    (void)pspec; (void)data;
    goBounceSetDefaultRetention(1, (int)gtk_drop_down_get_selected(GTK_DROP_DOWN(dd)));
}

static gboolean on_rr_switch(GtkSwitch *sw, gboolean state, gpointer data) {
    (void)sw; (void)data;
    goBounceSetGlobalBoolSetting(0, state ? 1 : 0);
    return FALSE;
}

static gboolean on_ti_switch(GtkSwitch *sw, gboolean state, gpointer data) {
    (void)sw; (void)data;
    goBounceSetGlobalBoolSetting(1, state ? 1 : 0);
    return FALSE;
}

static void on_auto_join_changed(GObject *dd, GParamSpec *pspec, gpointer data) {
    (void)pspec; (void)data;
    goBounceSetAutoJoinGroups((int)gtk_drop_down_get_selected(GTK_DROP_DOWN(dd)));
}

static gboolean on_ng_ru_switch(GtkSwitch *sw, gboolean state, gpointer data) {
    (void)sw; (void)data;
    goBounceSetGlobalBoolSetting(2, state ? 1 : 0);
    return FALSE;
}

static gboolean on_ng_re_switch(GtkSwitch *sw, gboolean state, gpointer data) {
    (void)sw; (void)data;
    goBounceSetGlobalBoolSetting(3, state ? 1 : 0);
    return FALSE;
}

static gboolean on_ng_rp_switch(GtkSwitch *sw, gboolean state, gpointer data) {
    (void)sw; (void)data;
    goBounceSetGlobalBoolSetting(4, state ? 1 : 0);
    return FALSE;
}

static void on_theme_changed(GObject *dd, GParamSpec *pspec, gpointer data) {
    (void)pspec; (void)data;
    goBounceSetThemeMode((int)gtk_drop_down_get_selected(GTK_DROP_DOWN(dd)));
}

typedef struct {
    char **tags;
    int count;
} SettingsLangData;

static void set_lang_free(gpointer p) {
    SettingsLangData *d = (SettingsLangData *)p;
    if (!d) return;
    for (int i = 0; i < d->count; i++) g_free(d->tags[i]);
    g_free(d->tags);
    g_free(d);
}

static void on_settings_lang_changed(GObject *dd, GParamSpec *pspec, gpointer data) {
    (void)pspec;
    SettingsLangData *d = (SettingsLangData *)data;
    guint idx = gtk_drop_down_get_selected(GTK_DROP_DOWN(dd));
    if (d && (int)idx < d->count && d->tags[idx]) {
        goBounceSetLanguage(d->tags[idx]);
    }
}

static gboolean on_tray_switch(GtkSwitch *sw, gboolean state, gpointer data) {
    (void)sw; (void)data;
    goBounceSetSystemTray(state ? 1 : 0);
    return FALSE;
}

// --- Security Dialogs ---

typedef struct {
    GtkWidget *win;
    GtkWidget *cur_pw;
    GtkWidget *new_pw;
    GtkWidget *cfm_pw;
    GtkWidget *err_lbl;
    gboolean is_change;
} PasswordDlgCtx;

static void on_pw_dlg_cancel(GtkButton *b, gpointer data) {
    (void)b;
    bounce_modal_close(GTK_WIDGET(data));
}

static void on_pw_dlg_submit(GtkWidget *w, gpointer data) {
    (void)w;
    PasswordDlgCtx *c = (PasswordDlgCtx *)data;
    const char *cur = c->cur_pw ? gtk_editable_get_text(GTK_EDITABLE(c->cur_pw)) : "";
    const char *np1 = gtk_editable_get_text(GTK_EDITABLE(c->new_pw));
    const char *np2 = gtk_editable_get_text(GTK_EDITABLE(c->cfm_pw));
    if (!np1 || !np1[0]) {
        g_autofree char *e = bounce_tr("security_enter_new_password");
        gtk_label_set_text(GTK_LABEL(c->err_lbl), e);
        gtk_widget_set_visible(c->err_lbl, TRUE);
        bounce_a11y_announce(c->win, e, TRUE);
        return;
    }
    if (strcmp(np1, np2) != 0) {
        g_autofree char *e = bounce_tr("security_passwords_differ");
        gtk_label_set_text(GTK_LABEL(c->err_lbl), e);
        gtk_widget_set_visible(c->err_lbl, TRUE);
        bounce_a11y_announce(c->win, e, TRUE);
        return;
    }
    char *cur_c = g_strdup(cur);
    char *np_c = g_strdup(np1);
    bounce_modal_close(c->win);
    goBounceSetPassword(cur_c, np_c);
    g_free(cur_c);
    g_free(np_c);
}

static void open_set_password_dialog(gboolean password_set) {
    g_autofree char *title = bounce_tr(password_set ? "security_change_password" : "security_set_password");
    GtkWidget *win = bounce_modal_new(title, 420, 320, FALSE);
    GtkWidget *vbox = gtk_box_new(GTK_ORIENTATION_VERTICAL, 10);
    gtk_widget_set_margin_start(vbox, 16); gtk_widget_set_margin_end(vbox, 16);
    gtk_widget_set_margin_top(vbox, 16); gtk_widget_set_margin_bottom(vbox, 16);

    g_autofree char *cons = bounce_tr("security_password_consequences_desktop");
    GtkWidget *cl = gtk_label_new(cons);
    gtk_label_set_wrap(GTK_LABEL(cl), TRUE);
    gtk_label_set_xalign(GTK_LABEL(cl), 0.0f);
    gtk_widget_add_css_class(cl, "dim-label");
    gtk_box_append(GTK_BOX(vbox), cl);

    GtkWidget *err = gtk_label_new("");
    gtk_widget_add_css_class(err, "bounce-error-text");
    gtk_widget_set_visible(err, FALSE);
    gtk_box_append(GTK_BOX(vbox), err);

    PasswordDlgCtx *ctx = g_new0(PasswordDlgCtx, 1);
    ctx->win = win;
    ctx->err_lbl = err;
    ctx->is_change = password_set;
    g_object_set_data_full(G_OBJECT(win), "pw-ctx", ctx, g_free);

    if (password_set) {
        g_autofree char *cp = bounce_tr("security_current_password");
        ctx->cur_pw = gtk_password_entry_new();
        gtk_password_entry_set_show_peek_icon(GTK_PASSWORD_ENTRY(ctx->cur_pw), TRUE);
        g_object_set(ctx->cur_pw, "placeholder-text", cp, NULL);
        bounce_a11y_set_label(ctx->cur_pw, cp);
        gtk_box_append(GTK_BOX(vbox), ctx->cur_pw);
    }

    g_autofree char *np = bounce_tr("security_new_password");
    ctx->new_pw = gtk_password_entry_new();
    gtk_password_entry_set_show_peek_icon(GTK_PASSWORD_ENTRY(ctx->new_pw), TRUE);
    g_object_set(ctx->new_pw, "placeholder-text", np, NULL);
    bounce_a11y_set_label(ctx->new_pw, np);
    gtk_box_append(GTK_BOX(vbox), ctx->new_pw);

    g_autofree char *cf = bounce_tr("security_confirm_password");
    ctx->cfm_pw = gtk_password_entry_new();
    gtk_password_entry_set_show_peek_icon(GTK_PASSWORD_ENTRY(ctx->cfm_pw), TRUE);
    g_object_set(ctx->cfm_pw, "placeholder-text", cf, NULL);
    bounce_a11y_set_label(ctx->cfm_pw, cf);
    g_signal_connect(ctx->cfm_pw, "activate", G_CALLBACK(on_pw_dlg_submit), ctx);
    gtk_box_append(GTK_BOX(vbox), ctx->cfm_pw);

    GtkWidget *btns = gtk_box_new(GTK_ORIENTATION_HORIZONTAL, 8);
    gtk_widget_set_halign(btns, GTK_ALIGN_END);
    g_autofree char *can = bounce_tr("action_cancel");
    g_autofree char *sv = bounce_tr("action_save");
    GtkWidget *cbtn = gtk_button_new_with_label(can);
    g_signal_connect(cbtn, "clicked", G_CALLBACK(on_pw_dlg_cancel), win);
    GtkWidget *sbtn = gtk_button_new_with_label(sv);
    gtk_widget_add_css_class(sbtn, "suggested-action");
    g_signal_connect(sbtn, "clicked", G_CALLBACK(on_pw_dlg_submit), ctx);
    gtk_box_append(GTK_BOX(btns), cbtn);
    gtk_box_append(GTK_BOX(btns), sbtn);
    gtk_box_append(GTK_BOX(vbox), btns);

    bounce_modal_set_child(win, vbox);
    bounce_modal_present(win);
}

static void on_set_pw_btn(GtkButton *b, gpointer data) {
    (void)b;
    open_set_password_dialog(GPOINTER_TO_INT(data) != 0);
}

static void on_remove_pw_submit(GtkWidget *w, gpointer data) {
    (void)w;
    GtkWidget *win = GTK_WIDGET(data);
    GtkWidget *entry = g_object_get_data(G_OBJECT(win), "cur-entry");
    char *pw = g_strdup(gtk_editable_get_text(GTK_EDITABLE(entry)));
    bounce_modal_close(win);
    goBounceSetPassword(pw, (char *)"");
    g_free(pw);
}

static void on_remove_pw_btn(GtkButton *b, gpointer data) {
    (void)b; (void)data;
    g_autofree char *title = bounce_tr("security_remove_password");
    g_autofree char *cur = bounce_tr("security_current_password");
    g_autofree char *can = bounce_tr("action_cancel");
    GtkWidget *win = bounce_modal_new(title, 400, 220, FALSE);
    GtkWidget *vbox = gtk_box_new(GTK_ORIENTATION_VERTICAL, 12);
    gtk_widget_set_margin_start(vbox, 16); gtk_widget_set_margin_end(vbox, 16);
    gtk_widget_set_margin_top(vbox, 16); gtk_widget_set_margin_bottom(vbox, 16);

    GtkWidget *entry = gtk_password_entry_new();
    gtk_password_entry_set_show_peek_icon(GTK_PASSWORD_ENTRY(entry), TRUE);
    g_object_set(entry, "placeholder-text", cur, NULL);
    bounce_a11y_set_label(entry, cur);
    g_object_set_data(G_OBJECT(win), "cur-entry", entry);
    g_signal_connect(entry, "activate", G_CALLBACK(on_remove_pw_submit), win);
    gtk_box_append(GTK_BOX(vbox), entry);

    GtkWidget *btns = gtk_box_new(GTK_ORIENTATION_HORIZONTAL, 8);
    gtk_widget_set_halign(btns, GTK_ALIGN_END);
    GtkWidget *cbtn = gtk_button_new_with_label(can);
    g_signal_connect(cbtn, "clicked", G_CALLBACK(on_pw_dlg_cancel), win);
    GtkWidget *rbtn = gtk_button_new_with_label(title);
    gtk_widget_add_css_class(rbtn, "destructive-action");
    g_signal_connect(rbtn, "clicked", G_CALLBACK(on_remove_pw_submit), win);
    gtk_box_append(GTK_BOX(btns), cbtn);
    gtk_box_append(GTK_BOX(btns), rbtn);
    gtk_box_append(GTK_BOX(vbox), btns);

    bounce_modal_set_child(win, vbox);
    bounce_modal_present(win);
}

static void on_create_rc_submit(GtkWidget *w, gpointer data) {
    (void)w;
    GtkWidget *win = GTK_WIDGET(data);
    GtkWidget *entry = g_object_get_data(G_OBJECT(win), "rc-pw");
    char *pw = g_strdup(entry ? gtk_editable_get_text(GTK_EDITABLE(entry)) : "");
    bounce_modal_close(win);
    goBounceCreateRecoveryCode(pw);
    g_free(pw);
}

static void open_create_recovery_dialog(gboolean password_set, gboolean has_recovery) {
    g_autofree char *title = bounce_tr("security_code_dialog_title");
    g_autofree char *expl = bounce_tr("security_code_explanation");
    g_autofree char *can = bounce_tr("action_cancel");
    g_autofree char *go_l = bounce_tr(has_recovery ? "security_create_new_code" : "security_create_code");

    GtkWidget *win = bounce_modal_new(title, 420, 260, FALSE);
    GtkWidget *vbox = gtk_box_new(GTK_ORIENTATION_VERTICAL, 12);
    gtk_widget_set_margin_start(vbox, 16); gtk_widget_set_margin_end(vbox, 16);
    gtk_widget_set_margin_top(vbox, 16); gtk_widget_set_margin_bottom(vbox, 16);

    GtkWidget *el = gtk_label_new(expl);
    gtk_label_set_wrap(GTK_LABEL(el), TRUE);
    gtk_label_set_xalign(GTK_LABEL(el), 0.0f);
    gtk_box_append(GTK_BOX(vbox), el);

    if (has_recovery) {
        g_autofree char *rep = bounce_tr("security_code_replaces");
        GtkWidget *rl = gtk_label_new(rep);
        gtk_label_set_wrap(GTK_LABEL(rl), TRUE);
        gtk_widget_add_css_class(rl, "dim-label");
        gtk_box_append(GTK_BOX(vbox), rl);
    }

    if (password_set) {
        g_autofree char *pl = bounce_tr("security_password");
        GtkWidget *pe = gtk_password_entry_new();
        gtk_password_entry_set_show_peek_icon(GTK_PASSWORD_ENTRY(pe), TRUE);
        g_object_set(pe, "placeholder-text", pl, NULL);
        bounce_a11y_set_label(pe, pl);
        g_object_set_data(G_OBJECT(win), "rc-pw", pe);
        g_signal_connect(pe, "activate", G_CALLBACK(on_create_rc_submit), win);
        gtk_box_append(GTK_BOX(vbox), pe);
    }

    GtkWidget *btns = gtk_box_new(GTK_ORIENTATION_HORIZONTAL, 8);
    gtk_widget_set_halign(btns, GTK_ALIGN_END);
    GtkWidget *cbtn = gtk_button_new_with_label(can);
    g_signal_connect(cbtn, "clicked", G_CALLBACK(on_pw_dlg_cancel), win);
    GtkWidget *gbtn = gtk_button_new_with_label(go_l);
    gtk_widget_add_css_class(gbtn, "suggested-action");
    g_signal_connect(gbtn, "clicked", G_CALLBACK(on_create_rc_submit), win);
    gtk_box_append(GTK_BOX(btns), cbtn);
    gtk_box_append(GTK_BOX(btns), gbtn);
    gtk_box_append(GTK_BOX(vbox), btns);

    bounce_modal_set_child(win, vbox);
    bounce_modal_present(win);
}

static void on_create_rc_btn(GtkButton *b, gpointer data) {
    int flags = GPOINTER_TO_INT(data);
    (void)b;
    open_create_recovery_dialog((flags & 1) != 0, (flags & 2) != 0);
}

static void on_pw_set_create_code(GtkButton *b, gpointer data) {
    (void)b;
    bounce_modal_close(GTK_WIDGET(data));
    open_create_recovery_dialog(TRUE, FALSE);
}

void bounce_security_show_password_set_dialog(gboolean changed, gboolean needs_restart, gboolean offer_recovery) {
    g_autofree char *title = bounce_tr(changed ? "security_password_changed_title" : "security_password_set_title");
    g_autofree char *body = bounce_tr(changed ? "security_password_changed"
                                              : (needs_restart ? "security_password_set_restart" : "security_password_set"));
    GtkWidget *win = bounce_modal_new(title, 420, 220, FALSE);
    GtkWidget *vbox = gtk_box_new(GTK_ORIENTATION_VERTICAL, 14);
    gtk_widget_set_margin_start(vbox, 18); gtk_widget_set_margin_end(vbox, 18);
    gtk_widget_set_margin_top(vbox, 18); gtk_widget_set_margin_bottom(vbox, 18);

    GtkWidget *bl = gtk_label_new(body);
    gtk_label_set_wrap(GTK_LABEL(bl), TRUE);
    gtk_label_set_xalign(GTK_LABEL(bl), 0.0f);
    gtk_box_append(GTK_BOX(vbox), bl);

    GtkWidget *btns = gtk_box_new(GTK_ORIENTATION_HORIZONTAL, 8);
    gtk_widget_set_halign(btns, GTK_ALIGN_END);
    if (offer_recovery) {
        g_autofree char *nn = bounce_tr("security_not_now");
        g_autofree char *cc = bounce_tr("security_create_code");
        GtkWidget *nbtn = gtk_button_new_with_label(nn);
        g_signal_connect(nbtn, "clicked", G_CALLBACK(on_pw_dlg_cancel), win);
        GtkWidget *cbtn = gtk_button_new_with_label(cc);
        gtk_widget_add_css_class(cbtn, "suggested-action");
        g_signal_connect(cbtn, "clicked", G_CALLBACK(on_pw_set_create_code), win);
        gtk_box_append(GTK_BOX(btns), nbtn);
        gtk_box_append(GTK_BOX(btns), cbtn);
    } else {
        g_autofree char *ok = bounce_tr("action_ok");
        GtkWidget *obtn = gtk_button_new_with_label(ok);
        gtk_widget_add_css_class(obtn, "suggested-action");
        g_signal_connect(obtn, "clicked", G_CALLBACK(on_pw_dlg_cancel), win);
        gtk_box_append(GTK_BOX(btns), obtn);
    }
    gtk_box_append(GTK_BOX(vbox), btns);
    bounce_modal_set_child(win, vbox);
    bounce_modal_present(win);
}

static void on_rc_copy_btn(GtkButton *b, gpointer data) {
    (void)b;
    bounce_gtk_copy_to_clipboard((const char *)data, TRUE);
}

static void on_rc_done_btn(GtkButton *b, gpointer data) {
    (void)b;
    bounce_modal_close(GTK_WIDGET(data));
}

void bounce_security_show_recovery_code_dialog(const char *code) {
    g_autofree char *title = bounce_tr("security_code_title");
    g_autofree char *inst = bounce_tr("security_code_instructions");
    g_autofree char *cp = bounce_tr("action_copy");
    g_autofree char *done = bounce_tr("security_code_done");

    // Non-dismissible until user explicitly clicks "I have written it down"
    GtkWidget *win = bounce_modal_new(title, 460, 290, TRUE);
    char *code_copy = g_strdup(code ? code : "");
    g_object_set_data_full(G_OBJECT(win), "rc-code", code_copy, g_free);

    GtkWidget *vbox = gtk_box_new(GTK_ORIENTATION_VERTICAL, 14);
    gtk_widget_set_margin_start(vbox, 18); gtk_widget_set_margin_end(vbox, 18);
    gtk_widget_set_margin_top(vbox, 18); gtk_widget_set_margin_bottom(vbox, 18);

    GtkWidget *il = gtk_label_new(inst);
    gtk_label_set_wrap(GTK_LABEL(il), TRUE);
    gtk_label_set_xalign(GTK_LABEL(il), 0.0f);
    gtk_box_append(GTK_BOX(vbox), il);

    GtkWidget *cl = gtk_label_new(code_copy);
    gtk_widget_add_css_class(cl, "bounce-recovery-code");
    gtk_label_set_selectable(GTK_LABEL(cl), TRUE);
    gtk_label_set_wrap(GTK_LABEL(cl), TRUE);
    gtk_label_set_justify(GTK_LABEL(cl), GTK_JUSTIFY_CENTER);
    gtk_box_append(GTK_BOX(vbox), cl);

    GtkWidget *btns = gtk_box_new(GTK_ORIENTATION_HORIZONTAL, 8);
    gtk_widget_set_halign(btns, GTK_ALIGN_END);
    GtkWidget *cp_btn = gtk_button_new_with_label(cp);
    g_signal_connect(cp_btn, "clicked", G_CALLBACK(on_rc_copy_btn), code_copy);
    GtkWidget *d_btn = gtk_button_new_with_label(done);
    gtk_widget_add_css_class(d_btn, "suggested-action");
    g_signal_connect(d_btn, "clicked", G_CALLBACK(on_rc_done_btn), win);
    gtk_box_append(GTK_BOX(btns), cp_btn);
    gtk_box_append(GTK_BOX(btns), d_btn);
    gtk_box_append(GTK_BOX(vbox), btns);

    bounce_modal_set_child(win, vbox);
    bounce_modal_present(win);
}

void bounce_security_show_action_error(const char *message) {
    g_autofree char *title = bounce_tr("security_title");
    g_autofree char *ok = bounce_tr("action_ok");
    bounce_show_info_dialog(title, message, ok);
}

// --- Settings Screen (Exact 8 Canonical Sections) ---

void bounce_settings_show(const char *profile_name, const char *avatar_initial,
                          uint8_t r, uint8_t g, uint8_t b,
                          const uint8_t *avatar_bytes, int avatar_len,
                          int dm_ret_idx, int grp_ret_idx,
                          gboolean read_receipts, gboolean typing_indicators, int auto_join_idx,
                          gboolean ng_restrict_users, gboolean ng_restrict_edits, gboolean ng_restrict_posting,
                          const char *sec_status, const char *sec_help,
                          gboolean password_set, gboolean can_create_recovery,
                          const char *recovery_status, gboolean has_recovery,
                          int theme_idx,
                          const char **lang_labels, const char **lang_tags, int lang_count, int selected_lang,
                          gboolean tray_enabled, gboolean tray_available,
                          const char *version_str) {
    GtkWidget *root = gtk_box_new(GTK_ORIENTATION_VERTICAL, 0);
    g_autofree char *title = bounce_tr("settings_title");
    g_autofree char *back = bounce_tr("action_back");
    gtk_box_append(GTK_BOX(root), bounce_subview_header(title, back, G_CALLBACK(on_set_subview_back), NULL, NULL));

    GtkWidget *col = gtk_box_new(GTK_ORIENTATION_VERTICAL, 14);

    // 1. Profile edit section (top of screen, no section heading)
    GtkWidget *prof_box = gtk_box_new(GTK_ORIENTATION_VERTICAL, 10);
    GtkWidget *av = bounce_avatar_new(76, avatar_initial, r, g, b, avatar_bytes, avatar_len, FALSE, FALSE, profile_name);
    gtk_box_append(GTK_BOX(prof_box), av);

    g_autofree char *cp_lbl = bounce_tr("settings_change_photo");
    GtkWidget *cp_btn = gtk_button_new_with_label(cp_lbl);
    gtk_widget_set_halign(cp_btn, GTK_ALIGN_CENTER);
    g_signal_connect(cp_btn, "clicked", G_CALLBACK(on_profile_change_photo), NULL);
    gtk_box_append(GTK_BOX(prof_box), cp_btn);

    GtkWidget *nrow = gtk_box_new(GTK_ORIENTATION_HORIZONTAL, 8);
    g_autofree char *yn = bounce_tr("settings_your_name");
    GtkWidget *ne = gtk_entry_new();
    gtk_entry_set_max_length(GTK_ENTRY(ne), 128);
    gtk_widget_set_hexpand(ne, TRUE);
    if (profile_name) gtk_editable_set_text(GTK_EDITABLE(ne), profile_name);
    g_object_set_data_full(G_OBJECT(ne), "orig-text", g_strdup(profile_name ? profile_name : ""), g_free);
    bounce_subview_register_editable(root, "settings-name", ne, 0);
    bounce_a11y_set_label(ne, yn);
    g_signal_connect(ne, "activate", G_CALLBACK(on_profile_name_save), ne);
    g_autofree char *cn = bounce_tr("action_cancel");
    GtkWidget *cbtn = gtk_button_new_with_label(cn);
    g_signal_connect(cbtn, "clicked", G_CALLBACK(on_profile_name_cancel), ne);
    g_autofree char *sv = bounce_tr("action_save");
    GtkWidget *sbtn = gtk_button_new_with_label(sv);
    g_signal_connect(sbtn, "clicked", G_CALLBACK(on_profile_name_save), ne);
    gtk_box_append(GTK_BOX(nrow), ne);
    gtk_box_append(GTK_BOX(nrow), cbtn);
    gtk_box_append(GTK_BOX(nrow), sbtn);
    gtk_box_append(GTK_BOX(prof_box), nrow);
    gtk_box_append(GTK_BOX(col), prof_box);
    gtk_box_append(GTK_BOX(col), gtk_separator_new(GTK_ORIENTATION_HORIZONTAL));

    // 2. Disappearing Messages
    g_autofree char *d_hdr = bounce_tr("settings_disappearing");
    g_autofree char *d_dm = bounce_tr("settings_default_dm_retention");
    g_autofree char *d_gr = bounce_tr("settings_default_group_retention");
    g_autofree char *r_off = bounce_tr("retention_off");
    g_autofree char *r_1h  = bounce_tr("retention_1_hour");
    g_autofree char *r_1d  = bounce_tr("retention_1_day");
    g_autofree char *r_1w  = bounce_tr("retention_1_week");
    g_autofree char *r_4w  = bounce_tr("retention_4_weeks");
    const char *r_items[5] = { r_off, r_1h, r_1d, r_1w, r_4w };

    GtkWidget *dsec = bounce_section_new(d_hdr);
    GtkWidget *dlb = bounce_listbox_new();
    GtkWidget *dm_dd = NULL, *gr_dd = NULL;
    gtk_list_box_append(GTK_LIST_BOX(dlb), bounce_combo_row_new(d_dm, NULL, r_items, 5, dm_ret_idx, &dm_dd));
    gtk_list_box_append(GTK_LIST_BOX(dlb), bounce_combo_row_new(d_gr, NULL, r_items, 5, grp_ret_idx, &gr_dd));
    g_signal_connect(dm_dd, "notify::selected", G_CALLBACK(on_dm_ret_changed), NULL);
    g_signal_connect(gr_dd, "notify::selected", G_CALLBACK(on_grp_ret_changed), NULL);
    gtk_box_append(GTK_BOX(dsec), dlb);
    gtk_box_append(GTK_BOX(col), dsec);
    gtk_box_append(GTK_BOX(col), gtk_separator_new(GTK_ORIENTATION_HORIZONTAL));

    // 3. Privacy
    g_autofree char *p_hdr = bounce_tr("settings_privacy");
    g_autofree char *p_rr  = bounce_tr("settings_read_receipts");
    g_autofree char *p_rrh = bounce_tr("settings_read_receipts_help");
    g_autofree char *p_ti  = bounce_tr("settings_typing_indicators");
    g_autofree char *p_tih = bounce_tr("settings_typing_indicators_help");
    g_autofree char *p_aj  = bounce_tr("settings_auto_join");
    g_autofree char *aj_0  = bounce_tr("settings_auto_join_known");
    g_autofree char *aj_1  = bounce_tr("settings_auto_join_never");
    g_autofree char *aj_2  = bounce_tr("settings_auto_join_always");
    const char *aj_items[3] = { aj_0, aj_1, aj_2 };

    GtkWidget *psec = bounce_section_new(p_hdr);
    GtkWidget *plb = bounce_listbox_new();
    GtkWidget *sw_rr = NULL, *sw_ti = NULL, *aj_dd = NULL;
    gtk_list_box_append(GTK_LIST_BOX(plb), bounce_switch_row_new(p_rr, p_rrh, read_receipts, &sw_rr));
    gtk_list_box_append(GTK_LIST_BOX(plb), bounce_switch_row_new(p_ti, p_tih, typing_indicators, &sw_ti));
    gtk_list_box_append(GTK_LIST_BOX(plb), bounce_combo_row_new(p_aj, NULL, aj_items, 3, auto_join_idx, &aj_dd));
    g_signal_connect(sw_rr, "state-set", G_CALLBACK(on_rr_switch), NULL);
    g_signal_connect(sw_ti, "state-set", G_CALLBACK(on_ti_switch), NULL);
    g_signal_connect(aj_dd, "notify::selected", G_CALLBACK(on_auto_join_changed), NULL);
    gtk_box_append(GTK_BOX(psec), plb);
    gtk_box_append(GTK_BOX(col), psec);
    gtk_box_append(GTK_BOX(col), gtk_separator_new(GTK_ORIENTATION_HORIZONTAL));

    // 4. New Group Defaults
    g_autofree char *ng_hdr = bounce_tr("settings_new_group_defaults");
    g_autofree char *ng_ru  = bounce_tr("new_group_restrict_user_management");
    g_autofree char *ng_re  = bounce_tr("new_group_restrict_group_edits");
    g_autofree char *ng_rp  = bounce_tr("new_group_restrict_posting");
    GtkWidget *ngsec = bounce_section_new(ng_hdr);
    GtkWidget *nglb = bounce_listbox_new();
    GtkWidget *s_ru = NULL, *s_re = NULL, *s_rp = NULL;
    gtk_list_box_append(GTK_LIST_BOX(nglb), bounce_switch_row_new(ng_ru, NULL, ng_restrict_users, &s_ru));
    gtk_list_box_append(GTK_LIST_BOX(nglb), bounce_switch_row_new(ng_re, NULL, ng_restrict_edits, &s_re));
    gtk_list_box_append(GTK_LIST_BOX(nglb), bounce_switch_row_new(ng_rp, NULL, ng_restrict_posting, &s_rp));
    g_signal_connect(s_ru, "state-set", G_CALLBACK(on_ng_ru_switch), NULL);
    g_signal_connect(s_re, "state-set", G_CALLBACK(on_ng_re_switch), NULL);
    g_signal_connect(s_rp, "state-set", G_CALLBACK(on_ng_rp_switch), NULL);
    gtk_box_append(GTK_BOX(ngsec), nglb);
    gtk_box_append(GTK_BOX(col), ngsec);
    gtk_box_append(GTK_BOX(col), gtk_separator_new(GTK_ORIENTATION_HORIZONTAL));

    // 5. Security
    g_autofree char *s_hdr = bounce_tr("security_title");
    GtkWidget *ssec = bounce_section_new(s_hdr);
    GtkWidget *slb = bounce_listbox_new();
    gtk_list_box_append(GTK_LIST_BOX(slb), bounce_action_row_new(sec_status, sec_help, NULL, FALSE));
    gtk_list_box_append(GTK_LIST_BOX(slb), bounce_action_row_new(recovery_status, NULL, NULL, FALSE));
    gtk_box_append(GTK_BOX(ssec), slb);

    GtkWidget *sbtns = gtk_box_new(GTK_ORIENTATION_HORIZONTAL, 8);
    g_autofree char *pw_lbl = bounce_tr(password_set ? "security_change_password" : "security_set_password");
    GtkWidget *pw_btn = gtk_button_new_with_label(pw_lbl);
    g_signal_connect(pw_btn, "clicked", G_CALLBACK(on_set_pw_btn), GINT_TO_POINTER(password_set ? 1 : 0));
    gtk_box_append(GTK_BOX(sbtns), pw_btn);

    if (password_set) {
        g_autofree char *rm_lbl = bounce_tr("security_remove_password");
        GtkWidget *rm_btn = gtk_button_new_with_label(rm_lbl);
        gtk_widget_add_css_class(rm_btn, "destructive-action");
        g_signal_connect(rm_btn, "clicked", G_CALLBACK(on_remove_pw_btn), NULL);
        gtk_box_append(GTK_BOX(sbtns), rm_btn);
    }

    if (can_create_recovery) {
        g_autofree char *rc_lbl = bounce_tr(has_recovery ? "security_create_new_code" : "security_create_code");
        GtkWidget *rc_btn = gtk_button_new_with_label(rc_lbl);
        int flags = (password_set ? 1 : 0) | (has_recovery ? 2 : 0);
        g_signal_connect(rc_btn, "clicked", G_CALLBACK(on_create_rc_btn), GINT_TO_POINTER(flags));
        gtk_box_append(GTK_BOX(sbtns), rc_btn);
    }
    gtk_box_append(GTK_BOX(ssec), sbtns);
    gtk_box_append(GTK_BOX(col), ssec);
    gtk_box_append(GTK_BOX(col), gtk_separator_new(GTK_ORIENTATION_HORIZONTAL));

    // 6. Appearance (3-way Theme + Language)
    g_autofree char *a_hdr = bounce_tr("settings_appearance");
    g_autofree char *a_th  = bounce_tr("settings_theme");
    g_autofree char *th_s  = bounce_tr("settings_theme_system");
    g_autofree char *th_l  = bounce_tr("settings_theme_light");
    g_autofree char *th_d  = bounce_tr("settings_theme_dark");
    const char *th_items[3] = { th_s, th_l, th_d };

    GtkWidget *asec = bounce_section_new(a_hdr);
    GtkWidget *alb = bounce_listbox_new();
    GtkWidget *th_dd = NULL;
    gtk_list_box_append(GTK_LIST_BOX(alb), bounce_combo_row_new(a_th, NULL, th_items, 3, theme_idx, &th_dd));
    g_signal_connect(th_dd, "notify::selected", G_CALLBACK(on_theme_changed), NULL);

    if (lang_count > 0) {
        g_autofree char *a_ln = bounce_tr("settings_language");
        GtkWidget *ln_dd = NULL;
        gtk_list_box_append(GTK_LIST_BOX(alb), bounce_combo_row_new(a_ln, NULL, lang_labels, lang_count, selected_lang, &ln_dd));
        SettingsLangData *ld = g_new0(SettingsLangData, 1);
        ld->count = lang_count;
        ld->tags = g_new0(char *, lang_count);
        for (int i = 0; i < lang_count; i++) ld->tags[i] = g_strdup(lang_tags[i]);
        g_object_set_data_full(G_OBJECT(ln_dd), "lang-data", ld, set_lang_free);
        g_signal_connect(ln_dd, "notify::selected", G_CALLBACK(on_settings_lang_changed), ld);
    }
    gtk_box_append(GTK_BOX(asec), alb);
    gtk_box_append(GTK_BOX(col), asec);
    gtk_box_append(GTK_BOX(col), gtk_separator_new(GTK_ORIENTATION_HORIZONTAL));

    // 7. Platform Settings (Desktop System Tray)
    g_autofree char *ds_hdr = bounce_tr("settings_desktop");
    g_autofree char *ds_tr  = bounce_tr("settings_system_tray");
    GtkWidget *dssec = bounce_section_new(ds_hdr);
    GtkWidget *dslb = bounce_listbox_new();
    GtkWidget *sw_tr = NULL;
    gtk_list_box_append(GTK_LIST_BOX(dslb), bounce_switch_row_new(ds_tr, NULL, tray_enabled, &sw_tr));
    gtk_widget_set_sensitive(sw_tr, tray_available);
    g_signal_connect(sw_tr, "state-set", G_CALLBACK(on_tray_switch), NULL);
    gtk_box_append(GTK_BOX(dssec), dslb);
    gtk_box_append(GTK_BOX(col), dssec);
    gtk_box_append(GTK_BOX(col), gtk_separator_new(GTK_ORIENTATION_HORIZONTAL));

    // 8. About
    g_autofree char *ab_hdr = bounce_tr("settings_about");
    GtkWidget *absec = bounce_section_new(ab_hdr);
    GtkWidget *ablb = bounce_listbox_new();
    gtk_list_box_append(GTK_LIST_BOX(ablb), bounce_action_row_new(ab_hdr, version_str, NULL, FALSE));
    gtk_box_append(GTK_BOX(absec), ablb);
    gtk_box_append(GTK_BOX(col), absec);

    GtkWidget *scroll = bounce_clamped_scroll(col, 620);
    bounce_subview_register_scroll(root, scroll);
    gtk_box_append(GTK_BOX(root), scroll);
    bounce_shell_show_subview("settings", NULL, root);
}
