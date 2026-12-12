//go:build (linux && !android) || freebsd || openbsd

#include "c_ui.h"
#include "_cgo_export.h"
#include <string.h>

static void on_grp_subview_back(GtkButton *b, gpointer data) {
    (void)b; (void)data;
    goBounceCloseSubview();
}

// --- New Group Screen ---

typedef struct {
    GtkWidget *avatar;
    GtkWidget *name_entry;
    GtkWidget *count_lbl;
    GtkWidget *selected_wrap;
    GtkWidget *selected_lb;
    GtkWidget *ret_dd;
    GtkWidget *sw_users;
    GtkWidget *sw_edits;
    GtkWidget *sw_post;
    char *avatar_path;
    GPtrArray *uids;          // char*
    GPtrArray *names;         // char*
    GPtrArray *avail_rows;    // GtkWidget*
    GHashTable *selected_ids; // char* (borrowed from uids) -> GtkWidget* (row in selected_lb)
} NewGroupCtx;

static void ng_ctx_free(gpointer p) {
    NewGroupCtx *c = (NewGroupCtx *)p;
    if (!c) return;
    g_free(c->avatar_path);
    if (c->selected_ids) g_hash_table_destroy(c->selected_ids);
    if (c->avail_rows) g_ptr_array_free(c->avail_rows, TRUE);
    if (c->names) g_ptr_array_free(c->names, TRUE);
    if (c->uids) g_ptr_array_free(c->uids, TRUE);
    g_free(c);
}

static void ng_update_selected_ui(NewGroupCtx *c) {
    if (!c) return;
    int sel = (int)g_hash_table_size(c->selected_ids);
    char *txt = goBounceFormatNewGroupSelected(sel);
    gtk_label_set_text(GTK_LABEL(c->count_lbl), txt);
    free(txt);
    if (c->selected_wrap) {
        gtk_widget_set_visible(c->selected_wrap, sel > 0);
    }
}

static void on_ng_remove_member(GtkButton *b, gpointer data) {
    NewGroupCtx *c = (NewGroupCtx *)data;
    guint idx = GPOINTER_TO_UINT(g_object_get_data(G_OBJECT(b), "ng-idx"));
    if (!c || idx >= c->uids->len) return;
    const char *uid = (const char *)g_ptr_array_index(c->uids, idx);
    GtkWidget *sel_row = (GtkWidget *)g_hash_table_lookup(c->selected_ids, uid);
    if (!sel_row) return;
    g_hash_table_remove(c->selected_ids, uid);
    gtk_list_box_remove(GTK_LIST_BOX(c->selected_lb), sel_row);
    GtkWidget *avail_row = GTK_WIDGET(g_ptr_array_index(c->avail_rows, idx));
    if (avail_row) gtk_widget_set_visible(avail_row, TRUE);
    ng_update_selected_ui(c);
}

static void on_ng_add_member(GtkButton *b, gpointer data) {
    NewGroupCtx *c = (NewGroupCtx *)data;
    guint idx = GPOINTER_TO_UINT(g_object_get_data(G_OBJECT(b), "ng-idx"));
    if (!c || idx >= c->uids->len) return;
    char *uid = (char *)g_ptr_array_index(c->uids, idx);
    if (g_hash_table_contains(c->selected_ids, uid)) return;
    const char *name = (const char *)g_ptr_array_index(c->names, idx);
    GtkWidget *avail_row = GTK_WIDGET(g_ptr_array_index(c->avail_rows, idx));
    if (avail_row) gtk_widget_set_visible(avail_row, FALSE);

    GtkWidget *rm_btn = gtk_button_new_from_icon_name("list-remove-symbolic");
    gtk_widget_add_css_class(rm_btn, "flat");
    g_autofree char *rm_lbl = bounce_tr("group_info_remove_member");
    bounce_a11y_set_label(rm_btn, rm_lbl);
    gtk_widget_set_tooltip_text(rm_btn, rm_lbl);
    g_object_set_data(G_OBJECT(rm_btn), "ng-idx", GUINT_TO_POINTER(idx));
    g_signal_connect(rm_btn, "clicked", G_CALLBACK(on_ng_remove_member), c);

    GtkWidget *sel_row = bounce_action_row_new(name, NULL, rm_btn, FALSE);
    bounce_row_ellipsize_title(sel_row);
    gtk_list_box_append(GTK_LIST_BOX(c->selected_lb), sel_row);
    g_hash_table_insert(c->selected_ids, uid, sel_row);
    ng_update_selected_ui(c);
}

static void on_ng_name_changed(GtkEditable *editable, gpointer data) {
    NewGroupCtx *c = (NewGroupCtx *)data;
    if (!c || !c->avatar) return;
    const char *text = gtk_editable_get_text(editable);
    char initial[8] = {0};
    if (text && g_utf8_validate(text, -1, NULL)) {
        const char *p = text;
        while (*p) {
            gunichar ch = g_utf8_get_char(p);
            if (!g_unichar_isspace(ch)) {
                gunichar up = g_unichar_toupper(ch);
                int n = g_unichar_to_utf8(up, initial);
                initial[n] = '\0';
                break;
            }
            p = g_utf8_next_char(p);
        }
    }
    bounce_avatar_set_initial(c->avatar, initial);
}

static void on_ng_avatar_picked(GObject *src, GAsyncResult *res, gpointer data) {
    NewGroupCtx *c = (NewGroupCtx *)data;
    g_autoptr(GError) err = NULL;
    g_autoptr(GFile) f = gtk_file_dialog_open_finish(GTK_FILE_DIALOG(src), res, &err);
    if (err || !f) return;
    g_autofree char *path = g_file_get_path(f);
    if (!path) return;
    char *verr = goBounceValidateAvatarFile(path);
    if (verr && verr[0]) {
        bounce_gtk_show_toast(verr, TRUE);
        free(verr);
        return;
    }
    free(verr);
    g_free(c->avatar_path);
    c->avatar_path = g_strdup(path);
    if (c->avatar) {
        g_autofree gchar *raw = NULL;
        gsize len = 0;
        if (g_file_get_contents(path, &raw, &len, NULL) && len > 0 && len <= G_MAXINT) {
            bounce_avatar_set_image(c->avatar, (const uint8_t *)raw, (int)len);
        }
    }
}

static void on_ng_pick_avatar(GtkButton *b, gpointer data) {
    (void)b;
    GtkFileDialog *dlg = gtk_file_dialog_new();
    GtkFileFilter *flt = gtk_file_filter_new();
    gtk_file_filter_add_pixbuf_formats(flt);
    GListStore *filters = g_list_store_new(GTK_TYPE_FILE_FILTER);
    g_list_store_append(filters, flt);
    gtk_file_dialog_set_filters(dlg, G_LIST_MODEL(filters));
    gtk_file_dialog_open(dlg, GTK_WINDOW(g_bounce.window), NULL, on_ng_avatar_picked, data);
    g_object_unref(flt);
    g_object_unref(filters);
    g_object_unref(dlg);
}

static void on_ng_create(GtkButton *b, gpointer data) {
    (void)b;
    NewGroupCtx *c = (NewGroupCtx *)data;
    const char *name = gtk_editable_get_text(GTK_EDITABLE(c->name_entry));
    GString *ids = g_string_new("");
    for (guint i = 0; i < c->uids->len; i++) {
        const char *uid = (const char *)g_ptr_array_index(c->uids, i);
        if (g_hash_table_contains(c->selected_ids, uid)) {
            if (ids->len > 0) g_string_append_c(ids, ',');
            g_string_append(ids, uid);
        }
    }
    int ret_idx = (int)gtk_drop_down_get_selected(GTK_DROP_DOWN(c->ret_dd));
    gboolean ru = gtk_switch_get_active(GTK_SWITCH(c->sw_users));
    gboolean re = gtk_switch_get_active(GTK_SWITCH(c->sw_edits));
    gboolean rp = gtk_switch_get_active(GTK_SWITCH(c->sw_post));
    goBounceCreateGroup((char *)name, (char *)(c->avatar_path ? c->avatar_path : ""),
                        ids->str, ret_idx, ru ? 1 : 0, re ? 1 : 0, rp ? 1 : 0);
    g_string_free(ids, TRUE);
}

void bounce_new_group_show(const BounceContactRowData *contacts, int count,
                           uint8_t avatar_r, uint8_t avatar_g, uint8_t avatar_b,
                           int default_retention_idx,
                           gboolean restrict_users, gboolean restrict_edits, gboolean restrict_posting) {
    GtkWidget *root = gtk_box_new(GTK_ORIENTATION_VERTICAL, 0);
    g_autofree char *title = bounce_tr("new_group");
    g_autofree char *back = bounce_tr("action_back");
    g_autofree char *create_lbl = bounce_tr("new_group_create");

    NewGroupCtx *ctx = g_new0(NewGroupCtx, 1);
    ctx->uids = g_ptr_array_new_with_free_func(g_free);
    ctx->names = g_ptr_array_new_with_free_func(g_free);
    ctx->avail_rows = g_ptr_array_new();
    ctx->selected_ids = g_hash_table_new(g_str_hash, g_str_equal);
    g_object_set_data_full(G_OBJECT(root), "ng-ctx", ctx, ng_ctx_free);

    GtkWidget *cbtn = gtk_button_new_with_label(create_lbl);
    gtk_widget_add_css_class(cbtn, "suggested-action");
    g_signal_connect(cbtn, "clicked", G_CALLBACK(on_ng_create), ctx);
    gtk_box_append(GTK_BOX(root), bounce_subview_header(title, back, G_CALLBACK(on_grp_subview_back), NULL, cbtn));

    GtkWidget *col = gtk_box_new(GTK_ORIENTATION_VERTICAL, 14);

    g_autofree char *ap_lbl = bounce_tr("onboarding_add_photo");
    ctx->avatar = bounce_avatar_new(180, "", avatar_r, avatar_g, avatar_b, NULL, 0, FALSE, FALSE, title);
    GtkWidget *av_btn = bounce_editable_avatar_button_new(ctx->avatar, ap_lbl, G_CALLBACK(on_ng_pick_avatar), ctx);
    gtk_box_append(GTK_BOX(col), av_btn);

    g_autofree char *gn_lbl = bounce_tr("group_info_name");
    GtkWidget *gnl = gtk_label_new(gn_lbl);
    gtk_label_set_xalign(GTK_LABEL(gnl), 0.0f);
    ctx->name_entry = gtk_entry_new();
    gtk_entry_set_max_length(GTK_ENTRY(ctx->name_entry), 128);
    bounce_a11y_link_label_desc(ctx->name_entry, gnl, NULL);
    g_signal_connect(ctx->name_entry, "changed", G_CALLBACK(on_ng_name_changed), ctx);
    gtk_box_append(GTK_BOX(col), gnl);
    gtk_box_append(GTK_BOX(col), ctx->name_entry);

    // Members selection
    g_autofree char *mh = bounce_tr("new_group_members");
    GtkWidget *msec = bounce_section_new(mh);
    char *sel0 = goBounceFormatNewGroupSelected(0);
    ctx->count_lbl = gtk_label_new(sel0);
    free(sel0);
    gtk_label_set_xalign(GTK_LABEL(ctx->count_lbl), 0.0f);
    gtk_widget_add_css_class(ctx->count_lbl, "dim-label");
    gtk_box_append(GTK_BOX(msec), ctx->count_lbl);

    if (count == 0) {
        g_autofree char *nc = bounce_tr("new_group_no_contacts");
        GtkWidget *ncl = gtk_label_new(nc);
        gtk_widget_add_css_class(ncl, "dim-label");
        gtk_box_append(GTK_BOX(msec), ncl);
    } else {
        // Selected members list above the search box (grows up to 7 rows, then scrolls)
        ctx->selected_lb = bounce_listbox_new();
        GtkWidget *sel_sw = gtk_scrolled_window_new();
        gtk_scrolled_window_set_policy(GTK_SCROLLED_WINDOW(sel_sw), GTK_POLICY_NEVER, GTK_POLICY_AUTOMATIC);
        gtk_scrolled_window_set_propagate_natural_height(GTK_SCROLLED_WINDOW(sel_sw), TRUE);
        gtk_scrolled_window_set_max_content_height(GTK_SCROLLED_WINDOW(sel_sw), 294);
        gtk_widget_add_css_class(sel_sw, "bounce-user-scroll-box");
        gtk_widget_set_overflow(sel_sw, GTK_OVERFLOW_HIDDEN);
        gtk_scrolled_window_set_child(GTK_SCROLLED_WINDOW(sel_sw), ctx->selected_lb);
        gtk_widget_set_visible(sel_sw, FALSE);
        ctx->selected_wrap = sel_sw;
        gtk_box_append(GTK_BOX(msec), sel_sw);

        GtkWidget *lb = bounce_listbox_new();
        g_autofree char *add_lbl = bounce_tr("group_info_invite_people");
        for (int i = 0; i < count; i++) {
            g_ptr_array_add(ctx->uids, g_strdup(contacts[i].id));
            g_ptr_array_add(ctx->names, g_strdup(contacts[i].display_name ? contacts[i].display_name : ""));

            GtkWidget *add_btn = gtk_button_new_from_icon_name("list-add-symbolic");
            gtk_widget_add_css_class(add_btn, "flat");
            bounce_a11y_set_label(add_btn, add_lbl);
            gtk_widget_set_tooltip_text(add_btn, add_lbl);
            g_object_set_data(G_OBJECT(add_btn), "ng-idx", GUINT_TO_POINTER((guint)i));
            g_signal_connect(add_btn, "clicked", G_CALLBACK(on_ng_add_member), ctx);

            GtkWidget *row = bounce_action_row_new(contacts[i].display_name, NULL, add_btn, FALSE);
            bounce_row_ellipsize_title(row);
            if (contacts[i].self_name && contacts[i].self_name[0] &&
                g_strcmp0(contacts[i].self_name, contacts[i].display_name) != 0) {
                g_object_set_data_full(G_OBJECT(row), "filter-text",
                                       g_strdup_printf("%s\n%s",
                                                       contacts[i].display_name ? contacts[i].display_name : "",
                                                       contacts[i].self_name),
                                       g_free);
            }
            g_ptr_array_add(ctx->avail_rows, row);
            gtk_list_box_append(GTK_LIST_BOX(lb), row);
        }
        g_autofree char *sh = bounce_tr("contacts_search_hint");
        gtk_box_append(GTK_BOX(msec), bounce_user_list_wrap(lb, count, 294, sh, NULL, NULL, NULL));
    }
    gtk_box_append(GTK_BOX(col), msec);

    // Advanced section seeded from global settings
    g_autofree char *adv = bounce_tr("new_group_advanced");
    GtkWidget *exp = gtk_expander_new(adv);
    GtkWidget *alb = bounce_listbox_new();
    g_autofree char *r_off = bounce_tr("retention_off");
    g_autofree char *r_1h  = bounce_tr("retention_1_hour");
    g_autofree char *r_1d  = bounce_tr("retention_1_day");
    g_autofree char *r_1w  = bounce_tr("retention_1_week");
    g_autofree char *r_4w  = bounce_tr("retention_4_weeks");
    const char *r_items[5] = { r_off, r_1h, r_1d, r_1w, r_4w };
    g_autofree char *rl = bounce_tr("contact_retention_label");
    gtk_list_box_append(GTK_LIST_BOX(alb), bounce_combo_row_new(rl, NULL, r_items, 5, default_retention_idx, &ctx->ret_dd));

    g_autofree char *ru_l = bounce_tr("new_group_restrict_user_management");
    g_autofree char *re_l = bounce_tr("new_group_restrict_group_edits");
    g_autofree char *rp_l = bounce_tr("new_group_restrict_posting");
    gtk_list_box_append(GTK_LIST_BOX(alb), bounce_switch_row_new(ru_l, NULL, restrict_users, &ctx->sw_users));
    gtk_list_box_append(GTK_LIST_BOX(alb), bounce_switch_row_new(re_l, NULL, restrict_edits, &ctx->sw_edits));
    gtk_list_box_append(GTK_LIST_BOX(alb), bounce_switch_row_new(rp_l, NULL, restrict_posting, &ctx->sw_post));
    gtk_expander_set_child(GTK_EXPANDER(exp), alb);
    gtk_box_append(GTK_BOX(col), exp);

    gtk_box_append(GTK_BOX(root), bounce_clamped_scroll(col, 600));
    bounce_shell_show_subview("new_group", NULL, root);
    gtk_widget_grab_focus(ctx->name_entry);
}

// --- Group Info Screen ---

typedef struct {
    char *group_id;
    GtkWidget *name_entry;
} GroupInfoCtx;

static void gi_ctx_free(gpointer p) {
    GroupInfoCtx *c = (GroupInfoCtx *)p;
    if (!c) return;
    g_free(c->group_id);
    g_free(c);
}

static void on_gi_cancel_name(GtkButton *b, gpointer data) {
    (void)b;
    GtkWidget *entry = GTK_WIDGET(data);
    const char *orig = g_object_get_data(G_OBJECT(entry), "orig-text");
    gtk_editable_set_text(GTK_EDITABLE(entry), orig ? orig : "");
}

static void on_gi_save_name(GtkWidget *w, gpointer data) {
    (void)w;
    GroupInfoCtx *c = (GroupInfoCtx *)data;
    const char *nm = gtk_editable_get_text(GTK_EDITABLE(c->name_entry));
    g_object_set_data_full(G_OBJECT(c->name_entry), "orig-text", g_strdup(nm ? nm : ""), g_free);
    goBounceRenameGroup(c->group_id, (char *)nm);
}

static void on_gi_avatar_picked(GObject *src, GAsyncResult *res, gpointer data) {
    char *gid = (char *)data;
    g_autoptr(GError) err = NULL;
    g_autoptr(GFile) f = gtk_file_dialog_open_finish(GTK_FILE_DIALOG(src), res, &err);
    if (!err && f) {
        g_autofree char *path = g_file_get_path(f);
        if (path) goBounceSetGroupImage(gid, path);
    }
    g_free(gid);
}

static void on_gi_change_photo(GtkButton *b, gpointer data) {
    (void)b;
    GroupInfoCtx *c = (GroupInfoCtx *)data;
    GtkFileDialog *dlg = gtk_file_dialog_new();
    GtkFileFilter *flt = gtk_file_filter_new();
    gtk_file_filter_add_pixbuf_formats(flt);
    GListStore *filters = g_list_store_new(GTK_TYPE_FILE_FILTER);
    g_list_store_append(filters, flt);
    gtk_file_dialog_set_filters(dlg, G_LIST_MODEL(filters));
    gtk_file_dialog_open(dlg, GTK_WINDOW(g_bounce.window), NULL, on_gi_avatar_picked, g_strdup(c->group_id));
    g_object_unref(flt);
    g_object_unref(filters);
    g_object_unref(dlg);
}

static void on_gi_mute_row(GtkListBox *lb, GtkListBoxRow *row, gpointer data) {
    (void)lb; (void)row;
    GroupInfoCtx *c = (GroupInfoCtx *)data;
    goBounceToggleOrPickMute((int)BOUNCE_THREAD_GROUP, c->group_id);
}

static void on_gi_retention(GObject *dd, GParamSpec *pspec, gpointer data) {
    (void)pspec;
    GroupInfoCtx *c = (GroupInfoCtx *)data;
    goBounceSetGroupRetention(c->group_id, (int)gtk_drop_down_get_selected(GTK_DROP_DOWN(dd)));
}

static void on_gi_rr_override(GObject *dd, GParamSpec *pspec, gpointer data) {
    (void)pspec;
    GroupInfoCtx *c = (GroupInfoCtx *)data;
    goBounceSetGroupPrivacyOverride(c->group_id, 0, (int)gtk_drop_down_get_selected(GTK_DROP_DOWN(dd)));
}

static void on_gi_ti_override(GObject *dd, GParamSpec *pspec, gpointer data) {
    (void)pspec;
    GroupInfoCtx *c = (GroupInfoCtx *)data;
    goBounceSetGroupPrivacyOverride(c->group_id, 1, (int)gtk_drop_down_get_selected(GTK_DROP_DOWN(dd)));
}

static void on_gi_invite_clicked(GtkButton *b, gpointer data) {
    (void)b;
    GroupInfoCtx *c = (GroupInfoCtx *)data;
    goBounceGroupInviteClicked(c->group_id);
}

static void on_gi_member_row(GtkListBox *lb, GtkListBoxRow *row, gpointer data) {
    (void)lb; (void)data;
    const char *uid = g_object_get_data(G_OBJECT(row), "member-uid");
    if (uid && uid[0]) goBounceOpenContactProfile((char *)uid);
}

typedef struct {
    char *group_id;
    char *user_id;
    char *action;
    GtkWidget *popover;
} MemberActionCtx;

static void ma_ctx_free(gpointer p) {
    MemberActionCtx *c = (MemberActionCtx *)p;
    if (!c) return;
    g_free(c->group_id);
    g_free(c->user_id);
    g_free(c->action);
    g_free(c);
}

static void on_gi_member_action(GtkButton *b, gpointer data) {
    (void)b;
    MemberActionCtx *c = (MemberActionCtx *)data;
    if (c->popover) gtk_popover_popdown(GTK_POPOVER(c->popover));
    goBounceGroupMemberAction(c->group_id, c->user_id, c->action);
}

static void on_gi_revoke_invite(GtkButton *b, gpointer data) {
    const char *uid = g_object_get_data(G_OBJECT(b), "invite-uid");
    GroupInfoCtx *c = (GroupInfoCtx *)data;
    if (uid && c) goBounceGroupMemberAction(c->group_id, (char *)uid, (char *)"revoke");
}

static gboolean on_gi_perm_switch(GtkSwitch *sw, gboolean state, gpointer data) {
    int perm = GPOINTER_TO_INT(g_object_get_data(G_OBJECT(sw), "perm-kind"));
    GroupInfoCtx *c = (GroupInfoCtx *)data;
    goBounceSetGroupPermission(c->group_id, perm, state ? 1 : 0);
    return FALSE;
}

static void on_gi_copy_gid(GtkButton *b, gpointer data) {
    (void)b;
    bounce_gtk_copy_to_clipboard((const char *)data, TRUE);
}

static void on_gi_danger_btn(GtkButton *b, gpointer data) {
    const char *act = g_object_get_data(G_OBJECT(b), "danger-act");
    GroupInfoCtx *c = (GroupInfoCtx *)data;
    if (act && c) goBounceGroupDangerAction(c->group_id, (char *)act);
}

void bounce_group_info_show(const char *group_id, const char *name, const char *member_count_str,
                            const char *created_text, gboolean can_edit, gboolean can_manage_users,
                            gboolean is_admin, gboolean muted, const char *mute_subtitle,
                            int retention_idx, const char *custom_retention,
                            int rr_override_idx, const char *rr_default_label,
                            int ti_override_idx, const char *ti_default_label,
                            gboolean restrict_users, gboolean restrict_edits, gboolean restrict_posting,
                            const BounceGroupMemberData *members, int member_count,
                            const char **invite_ids, const char **invite_names, int invite_count,
                            const char *initial, uint8_t r, uint8_t g, uint8_t b,
                            const uint8_t *avatar_bytes, int avatar_len, gboolean has_photo) {
    (void)has_photo;
    GtkWidget *root = gtk_box_new(GTK_ORIENTATION_VERTICAL, 0);
    g_autofree char *title = bounce_tr("group_info_title");
    g_autofree char *back = bounce_tr("action_back");
    gtk_box_append(GTK_BOX(root), bounce_subview_header(title, back, G_CALLBACK(on_grp_subview_back), NULL, NULL));

    GroupInfoCtx *ctx = g_new0(GroupInfoCtx, 1);
    ctx->group_id = g_strdup(group_id);
    g_object_set_data_full(G_OBJECT(root), "gi-ctx", ctx, gi_ctx_free);

    GtkWidget *col = gtk_box_new(GTK_ORIENTATION_VERTICAL, 14);

    GtkWidget *av = bounce_avatar_new(180, initial, r, g, b, avatar_bytes, avatar_len, FALSE, FALSE, name);

    if (can_edit) {
        g_autofree char *cp = bounce_tr("group_info_change_photo");
        GtkWidget *av_btn = bounce_editable_avatar_button_new(av, cp, G_CALLBACK(on_gi_change_photo), ctx);
        gtk_box_append(GTK_BOX(col), av_btn);

        GtkWidget *nrow = gtk_box_new(GTK_ORIENTATION_HORIZONTAL, 8);
        ctx->name_entry = gtk_entry_new();
        gtk_entry_set_max_length(GTK_ENTRY(ctx->name_entry), 128);
        gtk_widget_set_hexpand(ctx->name_entry, TRUE);
        if (name) gtk_editable_set_text(GTK_EDITABLE(ctx->name_entry), name);
        g_object_set_data_full(G_OBJECT(ctx->name_entry), "orig-text", g_strdup(name ? name : ""), g_free);
        bounce_subview_register_editable(root, "gi-name", ctx->name_entry, 0);
        g_signal_connect(ctx->name_entry, "activate", G_CALLBACK(on_gi_save_name), ctx);
        g_autofree char *sv = bounce_tr("action_save");
        g_autofree char *cn = bounce_tr("action_cancel");
        gtk_box_append(GTK_BOX(nrow), ctx->name_entry);
        bounce_append_save_cancel_buttons(nrow, sv, G_CALLBACK(on_gi_save_name), ctx,
                                          cn, G_CALLBACK(on_gi_cancel_name), ctx->name_entry);
        gtk_box_append(GTK_BOX(col), nrow);
    } else {
        gtk_box_append(GTK_BOX(col), av);
        GtkWidget *nl = gtk_label_new(name ? name : "");
        gtk_label_set_xalign(GTK_LABEL(nl), 0.5f);
        gtk_label_set_ellipsize(GTK_LABEL(nl), PANGO_ELLIPSIZE_END);
        gtk_widget_set_hexpand(nl, TRUE);
        if (name && name[0]) gtk_widget_set_tooltip_text(nl, name);
        gtk_widget_add_css_class(nl, "bounce-locked-title");
        gtk_box_append(GTK_BOX(col), nl);
        g_autofree char *er = bounce_tr("group_info_edits_restricted");
        GtkWidget *erl = gtk_label_new(er);
        gtk_widget_add_css_class(erl, "dim-label");
        gtk_label_set_wrap(GTK_LABEL(erl), TRUE);
        gtk_box_append(GTK_BOX(col), erl);
    }

    if (member_count_str && member_count_str[0]) {
        GtkWidget *mc = gtk_label_new(member_count_str);
        gtk_widget_add_css_class(mc, "dim-label");
        gtk_box_append(GTK_BOX(col), mc);
    }
    if (created_text && created_text[0]) {
        GtkWidget *ct = gtk_label_new(created_text);
        gtk_widget_add_css_class(ct, "dim-label");
        gtk_widget_add_css_class(ct, "caption");
        gtk_box_append(GTK_BOX(col), ct);
    }

    // Notifications mute row
    g_autofree char *nh = bounce_tr("group_info_notifications");
    GtkWidget *nsec = bounce_section_new(nh);
    GtkWidget *nlb = bounce_listbox_new();
    g_signal_connect(nlb, "row-activated", G_CALLBACK(on_gi_mute_row), ctx);
    g_autofree char *mt = bounce_tr(muted ? "conv_unmute" : "conv_mute");
    gtk_list_box_append(GTK_LIST_BOX(nlb), bounce_action_row_new(mt, mute_subtitle, NULL, TRUE));
    gtk_box_append(GTK_BOX(nsec), nlb);
    gtk_box_append(GTK_BOX(col), nsec);

    // Retention & Privacy
    GtkWidget *plb = bounce_listbox_new();
    g_autofree char *r_off = bounce_tr("retention_off");
    g_autofree char *r_1h  = bounce_tr("retention_1_hour");
    g_autofree char *r_1d  = bounce_tr("retention_1_day");
    g_autofree char *r_1w  = bounce_tr("retention_1_week");
    g_autofree char *r_4w  = bounce_tr("retention_4_weeks");
    const char *r_items[6] = { r_off, r_1h, r_1d, r_1w, r_4w, custom_retention };
    int r_count = (custom_retention && custom_retention[0]) ? 6 : 5;
    g_autofree char *rl = bounce_tr("contact_retention_label");
    GtkWidget *rdd = NULL;
    gtk_list_box_append(GTK_LIST_BOX(plb), bounce_combo_row_new(rl, NULL, r_items, r_count, retention_idx, &rdd));
    gtk_widget_set_sensitive(rdd, can_edit);
    g_signal_connect(rdd, "notify::selected", G_CALLBACK(on_gi_retention), ctx);

    g_autofree char *o_on  = bounce_tr("override_on");
    g_autofree char *o_off = bounce_tr("override_off");
    const char *rr_items[3] = { rr_default_label, o_on, o_off };
    const char *ti_items[3] = { ti_default_label, o_on, o_off };
    g_autofree char *s_rr = bounce_tr("settings_read_receipts");
    g_autofree char *s_ti = bounce_tr("settings_typing_indicators");
    GtkWidget *rr_dd = NULL, *ti_dd = NULL;
    gtk_list_box_append(GTK_LIST_BOX(plb), bounce_combo_row_new(s_rr, NULL, rr_items, 3, rr_override_idx, &rr_dd));
    gtk_list_box_append(GTK_LIST_BOX(plb), bounce_combo_row_new(s_ti, NULL, ti_items, 3, ti_override_idx, &ti_dd));
    g_signal_connect(rr_dd, "notify::selected", G_CALLBACK(on_gi_rr_override), ctx);
    g_signal_connect(ti_dd, "notify::selected", G_CALLBACK(on_gi_ti_override), ctx);
    gtk_box_append(GTK_BOX(col), plb);

    // Members
    g_autofree char *mh = bounce_tr("group_info_members");
    GtkWidget *msec = bounce_section_new(NULL);
    GtkWidget *mhdr = gtk_box_new(GTK_ORIENTATION_HORIZONTAL, 8);
    GtkWidget *mlbl = gtk_label_new(mh);
    gtk_label_set_xalign(GTK_LABEL(mlbl), 0.0f);
    gtk_widget_set_hexpand(mlbl, TRUE);
    gtk_widget_set_valign(mlbl, GTK_ALIGN_CENTER);
    gtk_widget_add_css_class(mlbl, "heading");
    gtk_widget_add_css_class(mlbl, "bounce-section-heading");
    gtk_box_append(GTK_BOX(mhdr), mlbl);
    if (can_manage_users) {
        g_autofree char *ip = bounce_tr("group_info_invite_people");
        GtkWidget *ib = gtk_button_new_with_label(ip);
        gtk_widget_set_valign(ib, GTK_ALIGN_CENTER);
        g_signal_connect(ib, "clicked", G_CALLBACK(on_gi_invite_clicked), ctx);
        gtk_box_append(GTK_BOX(mhdr), ib);
    }
    gtk_box_append(GTK_BOX(msec), mhdr);

    GtkWidget *mlb = bounce_listbox_new();
    g_signal_connect(mlb, "row-activated", G_CALLBACK(on_gi_member_row), NULL);
    g_autofree char *adm_lbl = bounce_tr("group_info_admin");
    g_autofree char *you_lbl = bounce_tr("conv_sys_you");
    for (int i = 0; i < member_count; i++) {
        const BounceGroupMemberData *m = &members[i];
        GtkWidget *row = gtk_list_box_row_new();
        gtk_list_box_row_set_activatable(GTK_LIST_BOX_ROW(row), !m->is_self);
        if (!m->is_self) {
            g_object_set_data_full(G_OBJECT(row), "member-uid", g_strdup(m->user_id), g_free);
        }

        GtkWidget *hb = gtk_box_new(GTK_ORIENTATION_HORIZONTAL, 10);
        gtk_widget_set_margin_start(hb, 12); gtk_widget_set_margin_end(hb, 12);
        gtk_widget_set_margin_top(hb, 8); gtk_widget_set_margin_bottom(hb, 8);

        GtkWidget *mav = bounce_avatar_new(34, m->initial, m->r, m->g, m->b,
                                           m->avatar_bytes, m->avatar_len, FALSE, FALSE, m->display_name);
        gtk_box_append(GTK_BOX(hb), mav);

        g_autofree char *disp = m->is_self
            ? g_strdup_printf("%s (%s)", m->display_name ? m->display_name : "", you_lbl)
            : g_strdup(m->display_name ? m->display_name : "");
        GtkWidget *ml = gtk_label_new(disp);
        gtk_label_set_xalign(GTK_LABEL(ml), 0.0f);
        gtk_label_set_ellipsize(GTK_LABEL(ml), PANGO_ELLIPSIZE_END);
        gtk_widget_set_hexpand(ml, TRUE);
        if (disp && disp[0]) gtk_widget_set_tooltip_text(ml, disp);
        gtk_box_append(GTK_BOX(hb), ml);

        if (m->is_admin) {
            GtkWidget *ab = gtk_label_new(adm_lbl);
            gtk_widget_add_css_class(ab, "bounce-badge-muted");
            gtk_box_append(GTK_BOX(hb), ab);
        }

        if (m->can_promote || m->can_demote || m->can_remove) {
            GtkWidget *mbtn = gtk_menu_button_new();
            gtk_menu_button_set_icon_name(GTK_MENU_BUTTON(mbtn), "view-more-symbolic");
            gtk_menu_button_set_has_frame(GTK_MENU_BUTTON(mbtn), FALSE);
            gtk_widget_set_valign(mbtn, GTK_ALIGN_CENTER);
            GtkWidget *pop = gtk_popover_new();
            GtkWidget *pv = gtk_box_new(GTK_ORIENTATION_VERTICAL, 2);

            if (m->can_promote) {
                g_autofree char *pl = bounce_tr("group_info_promote");
                GtkWidget *b1 = gtk_button_new_with_label(pl);
                gtk_widget_add_css_class(b1, "flat");
                MemberActionCtx *mc = g_new0(MemberActionCtx, 1);
                mc->group_id = g_strdup(group_id); mc->user_id = g_strdup(m->user_id);
                mc->action = g_strdup("promote"); mc->popover = pop;
                g_object_set_data_full(G_OBJECT(b1), "ma-ctx", mc, ma_ctx_free);
                g_signal_connect(b1, "clicked", G_CALLBACK(on_gi_member_action), mc);
                gtk_box_append(GTK_BOX(pv), b1);
            }
            if (m->can_demote) {
                g_autofree char *dl = bounce_tr("group_info_demote");
                GtkWidget *b2 = gtk_button_new_with_label(dl);
                gtk_widget_add_css_class(b2, "flat");
                MemberActionCtx *mc = g_new0(MemberActionCtx, 1);
                mc->group_id = g_strdup(group_id); mc->user_id = g_strdup(m->user_id);
                mc->action = g_strdup("demote"); mc->popover = pop;
                g_object_set_data_full(G_OBJECT(b2), "ma-ctx", mc, ma_ctx_free);
                g_signal_connect(b2, "clicked", G_CALLBACK(on_gi_member_action), mc);
                gtk_box_append(GTK_BOX(pv), b2);
            }
            if (m->can_remove) {
                g_autofree char *rl2 = bounce_tr("group_info_remove_member");
                GtkWidget *b3 = gtk_button_new_with_label(rl2);
                gtk_widget_add_css_class(b3, "flat");
                gtk_widget_add_css_class(b3, "bounce-danger-btn");
                MemberActionCtx *mc = g_new0(MemberActionCtx, 1);
                mc->group_id = g_strdup(group_id); mc->user_id = g_strdup(m->user_id);
                mc->action = g_strdup("remove"); mc->popover = pop;
                g_object_set_data_full(G_OBJECT(b3), "ma-ctx", mc, ma_ctx_free);
                g_signal_connect(b3, "clicked", G_CALLBACK(on_gi_member_action), mc);
                gtk_box_append(GTK_BOX(pv), b3);
            }
            gtk_popover_set_child(GTK_POPOVER(pop), pv);
            gtk_menu_button_set_popover(GTK_MENU_BUTTON(mbtn), pop);
            gtk_box_append(GTK_BOX(hb), mbtn);
        }

        bounce_a11y_link_label_desc(row, ml, NULL);
        g_object_set_data_full(G_OBJECT(row), "filter-text", g_strdup(disp ? disp : ""), g_free);
        gtk_list_box_row_set_child(GTK_LIST_BOX_ROW(row), hb);
        gtk_list_box_append(GTK_LIST_BOX(mlb), row);
    }
    g_autofree char *msh = bounce_tr("threads_search");
    gtk_box_append(GTK_BOX(msec), bounce_user_list_wrap(mlb, member_count, 357, msh, root, "gi-members-search", NULL));
    gtk_box_append(GTK_BOX(col), msec);

    // Pending Invites
    if (invite_count > 0) {
        g_autofree char *ih = bounce_tr("group_info_invites");
        g_autofree char *rv = bounce_tr("group_info_action_revoke");
        GtkWidget *isec = bounce_section_new(ih);
        GtkWidget *ilb = bounce_listbox_new();
        for (int i = 0; i < invite_count; i++) {
            GtkWidget *rbtn = NULL;
            if (can_manage_users) {
                rbtn = gtk_button_new_with_label(rv);
                g_object_set_data_full(G_OBJECT(rbtn), "invite-uid", g_strdup(invite_ids[i]), g_free);
                g_signal_connect(rbtn, "clicked", G_CALLBACK(on_gi_revoke_invite), ctx);
            }
            GtkWidget *irow = bounce_action_row_new(invite_names[i], NULL, rbtn, FALSE);
            bounce_row_ellipsize_title(irow);
            gtk_list_box_append(GTK_LIST_BOX(ilb), irow);
        }
        g_autofree char *ish = bounce_tr("threads_search");
        gtk_box_append(GTK_BOX(isec), bounce_user_list_wrap(ilb, invite_count, 322, ish, root, "gi-invites-search", NULL));
        gtk_box_append(GTK_BOX(col), isec);
    }

    // Permissions (admins only)
    if (is_admin) {
        g_autofree char *ph = bounce_tr("group_info_permissions");
        GtkWidget *psec = bounce_section_new(ph);
        GtkWidget *permlb = bounce_listbox_new();
        GtkWidget *sw1 = NULL, *sw2 = NULL, *sw3 = NULL;
        g_autofree char *ru_l = bounce_tr("new_group_restrict_user_management");
        g_autofree char *re_l = bounce_tr("new_group_restrict_group_edits");
        g_autofree char *rp_l = bounce_tr("new_group_restrict_posting");
        gtk_list_box_append(GTK_LIST_BOX(permlb), bounce_switch_row_new(ru_l, NULL, restrict_users, &sw1));
        gtk_list_box_append(GTK_LIST_BOX(permlb), bounce_switch_row_new(re_l, NULL, restrict_edits, &sw2));
        gtk_list_box_append(GTK_LIST_BOX(permlb), bounce_switch_row_new(rp_l, NULL, restrict_posting, &sw3));
        g_object_set_data(G_OBJECT(sw1), "perm-kind", GINT_TO_POINTER(0));
        g_object_set_data(G_OBJECT(sw2), "perm-kind", GINT_TO_POINTER(1));
        g_object_set_data(G_OBJECT(sw3), "perm-kind", GINT_TO_POINTER(2));
        g_signal_connect(sw1, "state-set", G_CALLBACK(on_gi_perm_switch), ctx);
        g_signal_connect(sw2, "state-set", G_CALLBACK(on_gi_perm_switch), ctx);
        g_signal_connect(sw3, "state-set", G_CALLBACK(on_gi_perm_switch), ctx);
        gtk_box_append(GTK_BOX(psec), permlb);
        gtk_box_append(GTK_BOX(col), psec);
    }

    // Collapsible Advanced (Group ID)
    g_autofree char *adv = bounce_tr("group_info_advanced");
    GtkWidget *exp = gtk_expander_new(adv);
    GtkWidget *grow = gtk_box_new(GTK_ORIENTATION_HORIZONTAL, 8);
    gtk_widget_set_margin_top(grow, 8);
    g_autofree char *gid_l = bounce_tr("group_info_group_id");
    g_autofree char *gid_prefix = g_strdup_printf("%s:", gid_l);
    GtkWidget *gp = gtk_label_new(gid_prefix);
    gtk_widget_add_css_class(gp, "dim-label");
    GtkWidget *gl = gtk_label_new(group_id);
    gtk_label_set_xalign(GTK_LABEL(gl), 0.0f);
    gtk_label_set_selectable(GTK_LABEL(gl), TRUE);
    gtk_label_set_ellipsize(GTK_LABEL(gl), PANGO_ELLIPSIZE_MIDDLE);
    gtk_widget_set_hexpand(gl, TRUE);
    bounce_a11y_link_label_desc(gl, gp, NULL);
    g_autofree char *cp = bounce_tr("action_copy");
    GtkWidget *cpb = gtk_button_new_with_label(cp);
    g_signal_connect(cpb, "clicked", G_CALLBACK(on_gi_copy_gid), ctx->group_id);
    gtk_box_append(GTK_BOX(grow), gp);
    gtk_box_append(GTK_BOX(grow), gl);
    gtk_box_append(GTK_BOX(grow), cpb);
    gtk_expander_set_child(GTK_EXPANDER(exp), grow);
    gtk_box_append(GTK_BOX(col), exp);

    // Danger Zone
    g_autofree char *dzh = bounce_tr("group_info_danger_zone");
    GtkWidget *dz = bounce_section_new(dzh);
    GtkWidget *dzb = gtk_box_new(GTK_ORIENTATION_VERTICAL, 8);
    if (can_edit) {
        g_autofree char *cl = bounce_tr("thread_action_clear_history");
        GtkWidget *b = gtk_button_new_with_label(cl);
        gtk_widget_add_css_class(b, "destructive-action");
        g_object_set_data(G_OBJECT(b), "danger-act", (gpointer)"clear");
        g_signal_connect(b, "clicked", G_CALLBACK(on_gi_danger_btn), ctx);
        gtk_box_append(GTK_BOX(dzb), b);
    }
    {
        g_autofree char *bl = bounce_tr("thread_action_block_group");
        GtkWidget *b = gtk_button_new_with_label(bl);
        gtk_widget_add_css_class(b, "destructive-action");
        g_object_set_data(G_OBJECT(b), "danger-act", (gpointer)"block");
        g_signal_connect(b, "clicked", G_CALLBACK(on_gi_danger_btn), ctx);
        gtk_box_append(GTK_BOX(dzb), b);
    }
    {
        g_autofree char *ll = bounce_tr("thread_action_leave");
        GtkWidget *b = gtk_button_new_with_label(ll);
        gtk_widget_add_css_class(b, "destructive-action");
        g_object_set_data(G_OBJECT(b), "danger-act", (gpointer)"leave");
        g_signal_connect(b, "clicked", G_CALLBACK(on_gi_danger_btn), ctx);
        gtk_box_append(GTK_BOX(dzb), b);
    }
    if (is_admin) {
        g_autofree char *dl = bounce_tr("group_info_delete");
        GtkWidget *b = gtk_button_new_with_label(dl);
        gtk_widget_add_css_class(b, "destructive-action");
        g_object_set_data(G_OBJECT(b), "danger-act", (gpointer)"delete");
        g_signal_connect(b, "clicked", G_CALLBACK(on_gi_danger_btn), ctx);
        gtk_box_append(GTK_BOX(dzb), b);
    }
    gtk_box_append(GTK_BOX(dz), dzb);
    gtk_box_append(GTK_BOX(col), dz);

    GtkWidget *scroll = bounce_clamped_scroll(col, 620);
    bounce_subview_register_scroll(root, scroll);
    gtk_box_append(GTK_BOX(root), scroll);
    bounce_shell_show_subview("group_info", group_id, root);
}

// --- Invite People Picker Modal ---

static void on_invite_pick_row(GtkListBox *lb, GtkListBoxRow *row, gpointer data) {
    (void)lb;
    GtkWidget *win = GTK_WIDGET(data);
    const char *gid = g_object_get_data(G_OBJECT(win), "inv-gid");
    const char *uid = g_object_get_data(G_OBJECT(row), "inv-uid");
    if (gid && uid) {
        char *gcopy = g_strdup(gid);
        char *ucopy = g_strdup(uid);
        bounce_modal_close(win);
        goBounceInviteUserToGroup(gcopy, ucopy);
        g_free(gcopy);
        g_free(ucopy);
    }
}

void bounce_group_show_invite_picker(const char *group_id, const BounceContactRowData *candidates, int count) {
    g_autofree char *title = bounce_tr("group_info_invite_people");
    GtkWidget *win = bounce_modal_new(title, 380, 440, FALSE);
    g_object_set_data_full(G_OBJECT(win), "inv-gid", g_strdup(group_id), g_free);

    GtkWidget *vbox = gtk_box_new(GTK_ORIENTATION_VERTICAL, 10);
    gtk_widget_set_margin_start(vbox, 14); gtk_widget_set_margin_end(vbox, 14);
    gtk_widget_set_margin_top(vbox, 14); gtk_widget_set_margin_bottom(vbox, 14);

    GtkWidget *search = NULL;
    if (count == 0) {
        g_autofree char *empty = bounce_tr("group_info_invite_empty");
        GtkWidget *el = gtk_label_new(empty);
        gtk_widget_add_css_class(el, "dim-label");
        gtk_widget_set_vexpand(el, TRUE);
        gtk_box_append(GTK_BOX(vbox), el);
    } else {
        GtkWidget *lb = bounce_listbox_new();
        g_signal_connect(lb, "row-activated", G_CALLBACK(on_invite_pick_row), win);
        for (int i = 0; i < count; i++) {
            GtkWidget *row = bounce_action_row_new(candidates[i].display_name, NULL, NULL, TRUE);
            bounce_row_ellipsize_title(row);
            g_object_set_data_full(G_OBJECT(row), "inv-uid", g_strdup(candidates[i].id), g_free);
            if (candidates[i].self_name && candidates[i].self_name[0] &&
                g_strcmp0(candidates[i].self_name, candidates[i].display_name) != 0) {
                g_object_set_data_full(G_OBJECT(row), "filter-text",
                                       g_strdup_printf("%s\n%s",
                                                       candidates[i].display_name ? candidates[i].display_name : "",
                                                       candidates[i].self_name),
                                       g_free);
            }
            gtk_list_box_append(GTK_LIST_BOX(lb), row);
        }
        g_autofree char *sh = bounce_tr("contacts_search_hint");
        gtk_box_append(GTK_BOX(vbox), bounce_user_list_wrap(lb, count, 0, sh, NULL, NULL, &search));
    }

    bounce_modal_set_child(win, vbox);
    bounce_modal_present(win);
    if (search) {
        gtk_widget_grab_focus(search);
    }
}
