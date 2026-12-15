//go:build (linux && !android) || freebsd || openbsd

#include "c_ui.h"
#include "_cgo_export.h"
#include <string.h>

typedef struct {
    char **tags;
    int count;
} WelcomeLangData;

static void welcome_lang_data_free(gpointer p) {
    WelcomeLangData *d = (WelcomeLangData *)p;
    if (!d) return;
    for (int i = 0; i < d->count; i++) g_free(d->tags[i]);
    g_free(d->tags);
    g_free(d);
}

static void on_welcome_create(GtkButton *btn, gpointer data) {
    (void)btn; (void)data;
    goBounceOnboardingStartCreate();
}

static void on_welcome_link(GtkButton *btn, gpointer data) {
    (void)btn; (void)data;
    goBounceOnboardingStartLink();
}

static void on_welcome_lang_changed(GObject *dd, GParamSpec *pspec, gpointer data) {
    (void)pspec;
    WelcomeLangData *d = (WelcomeLangData *)data;
    guint idx = gtk_drop_down_get_selected(GTK_DROP_DOWN(dd));
    if (d && (int)idx < d->count && d->tags[idx]) {
        goBounceSetLanguage(d->tags[idx]);
    }
}

void bounce_onboarding_show_welcome(const char *create_title, const char *create_sub,
                                    const char *link_title, const char *link_sub,
                                    const char *lang_label, const char **lang_labels,
                                    const char **lang_tags, int lang_count, int selected_lang) {
    bounce_camera_stop();
    bounce_clear_box(g_bounce.onboarding_container);
    bounce_gtk_set_root_view(BOUNCE_ROOT_ONBOARDING);

    GtkWidget *col = gtk_box_new(GTK_ORIENTATION_VERTICAL, 18);
    gtk_widget_set_valign(col, GTK_ALIGN_CENTER);
    gtk_widget_set_halign(col, GTK_ALIGN_CENTER);
    gtk_widget_set_size_request(col, 420, -1);

    GtkWidget *logo = bounce_logo_widget(228, 160);
    gtk_widget_set_halign(logo, GTK_ALIGN_CENTER);
    gtk_box_append(GTK_BOX(col), logo);

    // Create new profile button card
    GtkWidget *create_box = gtk_box_new(GTK_ORIENTATION_VERTICAL, 4);
    GtkWidget *c_title = gtk_label_new(create_title ? create_title : "");
    gtk_label_set_xalign(GTK_LABEL(c_title), 0.0f);
    gtk_widget_add_css_class(c_title, "heading");
    GtkWidget *c_sub = gtk_label_new(create_sub ? create_sub : "");
    gtk_label_set_xalign(GTK_LABEL(c_sub), 0.0f);
    gtk_label_set_wrap(GTK_LABEL(c_sub), TRUE);
    gtk_widget_add_css_class(c_sub, "dim-label");
    gtk_box_append(GTK_BOX(create_box), c_title);
    gtk_box_append(GTK_BOX(create_box), c_sub);

    GtkWidget *create_btn = gtk_button_new();
    gtk_button_set_child(GTK_BUTTON(create_btn), create_box);
    gtk_widget_add_css_class(create_btn, "suggested-action");
    bounce_a11y_link_label_desc(create_btn, c_title, c_sub);
    g_signal_connect(create_btn, "clicked", G_CALLBACK(on_welcome_create), NULL);
    gtk_box_append(GTK_BOX(col), create_btn);

    // Link existing profile button card
    GtkWidget *link_box = gtk_box_new(GTK_ORIENTATION_VERTICAL, 4);
    GtkWidget *l_title = gtk_label_new(link_title ? link_title : "");
    gtk_label_set_xalign(GTK_LABEL(l_title), 0.0f);
    gtk_widget_add_css_class(l_title, "heading");
    GtkWidget *l_sub = gtk_label_new(link_sub ? link_sub : "");
    gtk_label_set_xalign(GTK_LABEL(l_sub), 0.0f);
    gtk_label_set_wrap(GTK_LABEL(l_sub), TRUE);
    gtk_widget_add_css_class(l_sub, "dim-label");
    gtk_box_append(GTK_BOX(link_box), l_title);
    gtk_box_append(GTK_BOX(link_box), l_sub);

    GtkWidget *link_btn = gtk_button_new();
    gtk_button_set_child(GTK_BUTTON(link_btn), link_box);
    bounce_a11y_link_label_desc(link_btn, l_title, l_sub);
    g_signal_connect(link_btn, "clicked", G_CALLBACK(on_welcome_link), NULL);
    gtk_box_append(GTK_BOX(col), link_btn);

    // Bottom language selector
    if (lang_count > 0) {
        GtkWidget *lb = bounce_listbox_new();
        GtkWidget *dd = NULL;
        GtkWidget *row = bounce_combo_row_new(lang_label, NULL, lang_labels, lang_count, selected_lang, &dd);
        gtk_list_box_append(GTK_LIST_BOX(lb), row);
        gtk_box_append(GTK_BOX(col), lb);

        WelcomeLangData *ld = g_new0(WelcomeLangData, 1);
        ld->count = lang_count;
        ld->tags = g_new0(char *, lang_count);
        for (int i = 0; i < lang_count; i++) {
            ld->tags[i] = g_strdup(lang_tags[i]);
        }
        g_object_set_data_full(G_OBJECT(dd), "lang-data", ld, welcome_lang_data_free);
        g_signal_connect(dd, "notify::selected", G_CALLBACK(on_welcome_lang_changed), ld);
    }

    gtk_box_append(GTK_BOX(g_bounce.onboarding_container), bounce_clamped_scroll(col, 480));
}

typedef struct {
    GtkWidget *name_entry;
    GtkWidget *dev_entry;
    GtkWidget *avatar_btn;
    GtkWidget *err_lbl;
    char *avatar_path;
    char *change_photo_label;
} CreateProfileForm;

static void create_form_free(gpointer p) {
    CreateProfileForm *f = (CreateProfileForm *)p;
    if (!f) return;
    g_free(f->avatar_path);
    g_free(f->change_photo_label);
    g_free(f);
}

static void on_create_avatar_picked(GObject *source, GAsyncResult *res, gpointer data) {
    CreateProfileForm *f = (CreateProfileForm *)data;
    g_autoptr(GError) err = NULL;
    g_autoptr(GFile) file = gtk_file_dialog_open_finish(GTK_FILE_DIALOG(source), res, &err);
    if (err || !file) return;
    g_autofree char *path = g_file_get_path(file);
    if (!path) return;
    char *err_text = goBounceValidateAvatarFile(path);
    if (err_text && err_text[0]) {
        gtk_label_set_text(GTK_LABEL(f->err_lbl), err_text);
        gtk_widget_set_visible(f->err_lbl, TRUE);
        bounce_a11y_announce(g_bounce.window, err_text, TRUE);
        free(err_text);
        return;
    }
    free(err_text);
    g_free(f->avatar_path);
    f->avatar_path = g_strdup(path);
    gtk_button_set_label(GTK_BUTTON(f->avatar_btn), f->change_photo_label);
    gtk_widget_set_visible(f->err_lbl, FALSE);
}

static void on_create_pick_avatar(GtkButton *btn, gpointer data) {
    (void)btn;
    GtkFileDialog *dlg = gtk_file_dialog_new();
    GtkFileFilter *flt = gtk_file_filter_new();
    gtk_file_filter_add_pixbuf_formats(flt);
    GListStore *filters = g_list_store_new(GTK_TYPE_FILE_FILTER);
    g_list_store_append(filters, flt);
    gtk_file_dialog_set_filters(dlg, G_LIST_MODEL(filters));
    gtk_file_dialog_open(dlg, GTK_WINDOW(g_bounce.window), NULL, on_create_avatar_picked, data);
    g_object_unref(flt);
    g_object_unref(filters);
    g_object_unref(dlg);
}

static void on_create_submit(GtkWidget *w, gpointer data) {
    (void)w;
    CreateProfileForm *f = (CreateProfileForm *)data;
    const char *name = gtk_editable_get_text(GTK_EDITABLE(f->name_entry));
    const char *dev = gtk_editable_get_text(GTK_EDITABLE(f->dev_entry));
    goBounceOnboardingCreateProfile((char *)name, (char *)dev, (char *)(f->avatar_path ? f->avatar_path : ""));
}

static void on_onboarding_back_welcome(GtkButton *btn, gpointer data) {
    (void)btn; (void)data;
    bounce_camera_stop();
    goBounceOnboardingBackWelcome();
}

void bounce_onboarding_show_create(const char *title, const char *back_label,
                                   const char *add_photo_label, const char *change_photo_label,
                                   const char *name_label, const char *device_label,
                                   const char *device_help, const char *default_device,
                                   const char *create_label, const char *error_msg) {
    bounce_camera_stop();
    bounce_clear_box(g_bounce.onboarding_container);
    bounce_gtk_set_root_view(BOUNCE_ROOT_ONBOARDING);

    GtkWidget *hdr = bounce_subview_header(title, back_label, G_CALLBACK(on_onboarding_back_welcome), NULL, NULL);
    gtk_box_append(GTK_BOX(g_bounce.onboarding_container), hdr);

    GtkWidget *col = gtk_box_new(GTK_ORIENTATION_VERTICAL, 14);
    gtk_widget_set_size_request(col, 420, -1);

    GtkWidget *err = gtk_label_new(error_msg ? error_msg : "");
    gtk_widget_add_css_class(err, "bounce-error-text");
    gtk_label_set_wrap(GTK_LABEL(err), TRUE);
    gtk_widget_set_visible(err, error_msg && error_msg[0]);
    gtk_box_append(GTK_BOX(col), err);
    if (error_msg && error_msg[0]) {
        bounce_a11y_announce(g_bounce.window, error_msg, TRUE);
    }

    GtkWidget *avatar_btn = gtk_button_new_with_label(add_photo_label);
    gtk_widget_set_halign(avatar_btn, GTK_ALIGN_CENTER);
    gtk_box_append(GTK_BOX(col), avatar_btn);

    GtkWidget *name_lbl = gtk_label_new(name_label);
    gtk_label_set_xalign(GTK_LABEL(name_lbl), 0.0f);
    gtk_box_append(GTK_BOX(col), name_lbl);

    GtkWidget *name_entry = gtk_entry_new();
    gtk_entry_set_max_length(GTK_ENTRY(name_entry), 128);
    bounce_a11y_link_label_desc(name_entry, name_lbl, NULL);
    gtk_box_append(GTK_BOX(col), name_entry);

    GtkWidget *dev_lbl = gtk_label_new(device_label);
    gtk_label_set_xalign(GTK_LABEL(dev_lbl), 0.0f);
    gtk_box_append(GTK_BOX(col), dev_lbl);

    GtkWidget *dev_entry = gtk_entry_new();
    gtk_entry_set_max_length(GTK_ENTRY(dev_entry), 128);
    if (default_device) gtk_editable_set_text(GTK_EDITABLE(dev_entry), default_device);
    GtkWidget *dev_help = gtk_label_new(device_help ? device_help : "");
    gtk_label_set_xalign(GTK_LABEL(dev_help), 0.0f);
    gtk_label_set_wrap(GTK_LABEL(dev_help), TRUE);
    gtk_widget_add_css_class(dev_help, "dim-label");
    gtk_widget_add_css_class(dev_help, "caption");
    bounce_a11y_link_label_desc(dev_entry, dev_lbl, dev_help);
    gtk_box_append(GTK_BOX(col), dev_entry);
    gtk_box_append(GTK_BOX(col), dev_help);

    CreateProfileForm *form = g_new0(CreateProfileForm, 1);
    form->name_entry = name_entry;
    form->dev_entry = dev_entry;
    form->avatar_btn = avatar_btn;
    form->err_lbl = err;
    form->change_photo_label = g_strdup(change_photo_label);
    g_object_set_data_full(G_OBJECT(col), "create-form", form, create_form_free);

    g_signal_connect(avatar_btn, "clicked", G_CALLBACK(on_create_pick_avatar), form);
    g_signal_connect(dev_entry, "activate", G_CALLBACK(on_create_submit), form);

    GtkWidget *create_btn = gtk_button_new_with_label(create_label);
    gtk_widget_add_css_class(create_btn, "suggested-action");
    g_signal_connect(create_btn, "clicked", G_CALLBACK(on_create_submit), form);
    gtk_box_append(GTK_BOX(col), create_btn);

    gtk_box_append(GTK_BOX(g_bounce.onboarding_container), bounce_clamped_scroll(col, 480));
    gtk_widget_grab_focus(name_entry);
}

static void on_link_step1_continue(GtkWidget *w, gpointer data) {
    (void)w;
    GtkWidget *dev_entry = GTK_WIDGET(data);
    const char *dev = gtk_editable_get_text(GTK_EDITABLE(dev_entry));
    goBounceOnboardingLinkStep1Continue((char *)dev);
}

void bounce_onboarding_show_link_step1(const char *title, const char *back_label,
                                       const char *instructions, const char *device_label,
                                       const char *device_help, const char *default_device,
                                       const char *continue_label) {
    bounce_camera_stop();
    bounce_clear_box(g_bounce.onboarding_container);
    bounce_gtk_set_root_view(BOUNCE_ROOT_ONBOARDING);

    GtkWidget *hdr = bounce_subview_header(title, back_label, G_CALLBACK(on_onboarding_back_welcome), NULL, NULL);
    gtk_box_append(GTK_BOX(g_bounce.onboarding_container), hdr);

    GtkWidget *col = gtk_box_new(GTK_ORIENTATION_VERTICAL, 14);
    gtk_widget_set_size_request(col, 420, -1);

    GtkWidget *inst = gtk_label_new(instructions ? instructions : "");
    gtk_label_set_wrap(GTK_LABEL(inst), TRUE);
    gtk_label_set_xalign(GTK_LABEL(inst), 0.0f);
    gtk_box_append(GTK_BOX(col), inst);

    GtkWidget *dev_lbl = gtk_label_new(device_label);
    gtk_label_set_xalign(GTK_LABEL(dev_lbl), 0.0f);
    gtk_box_append(GTK_BOX(col), dev_lbl);

    GtkWidget *dev_entry = gtk_entry_new();
    gtk_entry_set_max_length(GTK_ENTRY(dev_entry), 128);
    if (default_device) gtk_editable_set_text(GTK_EDITABLE(dev_entry), default_device);
    GtkWidget *help = gtk_label_new(device_help ? device_help : "");
    gtk_label_set_xalign(GTK_LABEL(help), 0.0f);
    gtk_label_set_wrap(GTK_LABEL(help), TRUE);
    gtk_widget_add_css_class(help, "dim-label");
    gtk_widget_add_css_class(help, "caption");
    bounce_a11y_link_label_desc(dev_entry, dev_lbl, help);
    gtk_box_append(GTK_BOX(col), dev_entry);
    gtk_box_append(GTK_BOX(col), help);

    g_signal_connect(dev_entry, "activate", G_CALLBACK(on_link_step1_continue), dev_entry);

    GtkWidget *btn = gtk_button_new_with_label(continue_label);
    gtk_widget_add_css_class(btn, "suggested-action");
    g_signal_connect(btn, "clicked", G_CALLBACK(on_link_step1_continue), dev_entry);
    gtk_box_append(GTK_BOX(col), btn);

    gtk_box_append(GTK_BOX(g_bounce.onboarding_container), bounce_clamped_scroll(col, 480));
    gtk_widget_grab_focus(dev_entry);
}

static void on_link_step2_back(GtkButton *btn, gpointer data) {
    (void)btn; (void)data;
    bounce_camera_stop();
    goBounceOnboardingStartLink();
}

static void on_link_step2_submit(GtkWidget *w, gpointer data) {
    (void)w;
    GtkWidget *entry = GTK_WIDGET(data);
    const char *code = gtk_editable_get_text(GTK_EDITABLE(entry));
    bounce_camera_stop();
    goBounceOnboardingSubmitSyncCode((char *)code);
}

static void on_paste_clipboard_done(GObject *src, GAsyncResult *res, gpointer data) {
    g_autoptr(GError) err = NULL;
    g_autofree char *text = gdk_clipboard_read_text_finish(GDK_CLIPBOARD(src), res, &err);
    if (!err && text && GTK_IS_EDITABLE(data)) {
        gtk_editable_set_text(GTK_EDITABLE(data), text);
    }
}

static void on_paste_into_entry(GtkButton *btn, gpointer data) {
    (void)btn;
    GdkDisplay *display = gdk_display_get_default();
    if (!display) return;
    GdkClipboard *cb = gdk_display_get_clipboard(display);
    if (cb) {
        gdk_clipboard_read_text_async(cb, NULL, on_paste_clipboard_done, data);
    }
}

void bounce_onboarding_show_link_step2(const char *title, const char *back_label,
                                       const char *point_hint, const char *unavail_text,
                                       const char *paste_label, const char *paste_btn,
                                       const char *submit_label, const char *error_msg) {
    bounce_camera_stop();
    bounce_clear_box(g_bounce.onboarding_container);
    bounce_gtk_set_root_view(BOUNCE_ROOT_ONBOARDING);

    GtkWidget *hdr = bounce_subview_header(title, back_label, G_CALLBACK(on_link_step2_back), NULL, NULL);
    gtk_box_append(GTK_BOX(g_bounce.onboarding_container), hdr);

    GtkWidget *col = gtk_box_new(GTK_ORIENTATION_VERTICAL, 12);
    gtk_widget_set_size_request(col, 440, -1);

    if (error_msg && error_msg[0]) {
        GtkWidget *err = gtk_label_new(error_msg);
        gtk_widget_add_css_class(err, "bounce-error-text");
        gtk_label_set_wrap(GTK_LABEL(err), TRUE);
        gtk_box_append(GTK_BOX(col), err);
        bounce_a11y_announce(g_bounce.window, error_msg, TRUE);
    }

    GtkWidget *cam = bounce_camera_widget_new(BOUNCE_CAM_ONBOARDING_SYNC, point_hint, unavail_text);
    gtk_box_append(GTK_BOX(col), cam);

    GtkWidget *plbl = gtk_label_new(paste_label);
    gtk_label_set_xalign(GTK_LABEL(plbl), 0.0f);
    gtk_box_append(GTK_BOX(col), plbl);

    GtkWidget *row = gtk_box_new(GTK_ORIENTATION_HORIZONTAL, 8);
    GtkWidget *entry = gtk_entry_new();
    gtk_widget_set_hexpand(entry, TRUE);
    bounce_a11y_link_label_desc(entry, plbl, NULL);
    g_signal_connect(entry, "activate", G_CALLBACK(on_link_step2_submit), entry);
    gtk_box_append(GTK_BOX(row), entry);

    GtkWidget *pbtn = gtk_button_new_with_label(paste_btn);
    g_signal_connect(pbtn, "clicked", G_CALLBACK(on_paste_into_entry), entry);
    gtk_box_append(GTK_BOX(row), pbtn);
    gtk_box_append(GTK_BOX(col), row);

    GtkWidget *submit = gtk_button_new_with_label(submit_label);
    gtk_widget_add_css_class(submit, "suggested-action");
    g_signal_connect(submit, "clicked", G_CALLBACK(on_link_step2_submit), entry);
    gtk_box_append(GTK_BOX(col), submit);

    gtk_box_append(GTK_BOX(g_bounce.onboarding_container), bounce_clamped_scroll(col, 500));
}

static void on_sync_cancel(GtkButton *btn, gpointer data) {
    (void)btn; (void)data;
    goBounceOnboardingCancelSync();
}

static void on_sync_retry(GtkButton *btn, gpointer data) {
    (void)btn; (void)data;
    goBounceOnboardingRetrySync();
}

static gboolean on_pulse_progress_bar(gpointer data) {
    gtk_progress_bar_pulse(GTK_PROGRESS_BAR(data));
    return G_SOURCE_CONTINUE;
}

static void on_pulse_progress_bar_destroy(GtkWidget *w, gpointer data) {
    (void)w;
    guint id = GPOINTER_TO_UINT(data);
    if (id != 0) {
        g_source_remove(id);
    }
}

void bounce_onboarding_show_link_progress(const char *title, const char *status_text,
                                          const char *progress_text,
                                          const char *keep_open_text, double fraction,
                                          gboolean determinate, gboolean cancellable,
                                          const char *cancel_label, gboolean failed,
                                          const char *retry_label) {
    bounce_camera_stop();
    bounce_clear_box(g_bounce.onboarding_container);
    bounce_gtk_set_root_view(BOUNCE_ROOT_ONBOARDING);

    GtkWidget *col = gtk_box_new(GTK_ORIENTATION_VERTICAL, 16);
    gtk_widget_set_valign(col, GTK_ALIGN_CENTER);
    gtk_widget_set_halign(col, GTK_ALIGN_CENTER);
    gtk_widget_set_size_request(col, 420, -1);

    GtkWidget *logo = bounce_logo_widget(180, 126);
    gtk_widget_set_halign(logo, GTK_ALIGN_CENTER);
    gtk_box_append(GTK_BOX(col), logo);

    GtkWidget *tlbl = gtk_label_new(title ? title : "");
    gtk_widget_add_css_class(tlbl, "bounce-locked-title");
    gtk_label_set_wrap(GTK_LABEL(tlbl), TRUE);
    gtk_label_set_justify(GTK_LABEL(tlbl), GTK_JUSTIFY_CENTER);
    gtk_box_append(GTK_BOX(col), tlbl);

    if (progress_text && progress_text[0] && !failed) {
        GtkWidget *srow = gtk_box_new(GTK_ORIENTATION_HORIZONTAL, 12);
        GtkWidget *slbl = gtk_label_new(status_text ? status_text : "");
        gtk_label_set_xalign(GTK_LABEL(slbl), 0.0f);
        gtk_widget_set_hexpand(slbl, TRUE);
        GtkWidget *plbl = gtk_label_new(progress_text);
        gtk_widget_add_css_class(plbl, "dim-label");
        gtk_label_set_xalign(GTK_LABEL(plbl), 1.0f);
        gtk_box_append(GTK_BOX(srow), slbl);
        gtk_box_append(GTK_BOX(srow), plbl);
        gtk_box_append(GTK_BOX(col), srow);
    } else {
        GtkWidget *slbl = gtk_label_new(status_text ? status_text : "");
        gtk_label_set_wrap(GTK_LABEL(slbl), TRUE);
        gtk_label_set_justify(GTK_LABEL(slbl), GTK_JUSTIFY_CENTER);
        if (failed) gtk_widget_add_css_class(slbl, "bounce-error-text");
        gtk_box_append(GTK_BOX(col), slbl);
    }
    bounce_a11y_announce(g_bounce.window, status_text, failed);

    if (!failed) {
        GtkWidget *bar = gtk_progress_bar_new();
        if (determinate) {
            gtk_progress_bar_set_fraction(GTK_PROGRESS_BAR(bar), fraction < 0 ? 0 : (fraction > 1 ? 1 : fraction));
            gtk_progress_bar_set_show_text(GTK_PROGRESS_BAR(bar), FALSE);
        } else {
            gtk_progress_bar_pulse(GTK_PROGRESS_BAR(bar));
            guint tid = g_timeout_add(120, on_pulse_progress_bar, bar);
            g_signal_connect(bar, "destroy", G_CALLBACK(on_pulse_progress_bar_destroy), GUINT_TO_POINTER(tid));
        }
        gtk_box_append(GTK_BOX(col), bar);
        if (keep_open_text && keep_open_text[0]) {
            GtkWidget *ko = gtk_label_new(keep_open_text);
            gtk_widget_add_css_class(ko, "dim-label");
            gtk_label_set_wrap(GTK_LABEL(ko), TRUE);
            gtk_label_set_justify(GTK_LABEL(ko), GTK_JUSTIFY_CENTER);
            gtk_box_append(GTK_BOX(col), ko);
        }
        if (cancellable && cancel_label) {
            GtkWidget *cbtn = gtk_button_new_with_label(cancel_label);
            gtk_widget_add_css_class(cbtn, "flat");
            g_signal_connect(cbtn, "clicked", G_CALLBACK(on_sync_cancel), NULL);
            gtk_box_append(GTK_BOX(col), cbtn);
        }
    } else {
        GtkWidget *rbtn = gtk_button_new_with_label(retry_label);
        gtk_widget_add_css_class(rbtn, "suggested-action");
        g_signal_connect(rbtn, "clicked", G_CALLBACK(on_sync_retry), NULL);
        gtk_box_append(GTK_BOX(col), rbtn);
    }

    gtk_box_append(GTK_BOX(g_bounce.onboarding_container), bounce_clamped_scroll(col, 480));
}
