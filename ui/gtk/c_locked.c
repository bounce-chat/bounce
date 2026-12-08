//go:build (linux && !android) || freebsd || openbsd

#include "c_ui.h"
#include "_cgo_export.h"
#include <string.h>

static GtkWidget *make_locked_shell(const char *title, GtkWidget **out_column) {
    bounce_clear_box(g_bounce.locked_container);
    bounce_gtk_set_root_view(BOUNCE_ROOT_LOCKED);

    GtkWidget *col = gtk_box_new(GTK_ORIENTATION_VERTICAL, 14);
    gtk_widget_set_valign(col, GTK_ALIGN_CENTER);
    gtk_widget_set_halign(col, GTK_ALIGN_CENTER);
    gtk_widget_set_size_request(col, 400, -1);

    GtkWidget *logo = bounce_logo_widget(200, 140);
    gtk_widget_set_halign(logo, GTK_ALIGN_CENTER);
    gtk_box_append(GTK_BOX(col), logo);

    GtkWidget *title_lbl = gtk_label_new(title ? title : "");
    gtk_widget_add_css_class(title_lbl, "bounce-locked-title");
    gtk_label_set_wrap(GTK_LABEL(title_lbl), TRUE);
    gtk_label_set_justify(GTK_LABEL(title_lbl), GTK_JUSTIFY_CENTER);
    gtk_box_append(GTK_BOX(col), title_lbl);

    GtkWidget *scroll = bounce_clamped_scroll(col, 440);
    gtk_box_append(GTK_BOX(g_bounce.locked_container), scroll);
    if (out_column) *out_column = col;
    return col;
}

void bounce_locked_show_opening(const char *title) {
    GtkWidget *col = NULL;
    make_locked_shell(title, &col);

    GtkWidget *spinner = gtk_spinner_new();
    gtk_spinner_start(GTK_SPINNER(spinner));
    gtk_widget_set_size_request(spinner, 32, 32);
    gtk_widget_set_halign(spinner, GTK_ALIGN_CENTER);
    gtk_box_append(GTK_BOX(col), spinner);
}

static void on_unlock_submit(GtkWidget *w, gpointer data) {
    (void)w;
    GtkWidget *entry = GTK_WIDGET(data);
    const char *pw = gtk_editable_get_text(GTK_EDITABLE(entry));
    goBounceUnlockSubmit((char *)pw);
}

static void on_unlock_forgot(GtkButton *btn, gpointer data) {
    (void)btn; (void)data;
    goBounceUnlockForgot();
}

void bounce_locked_show_unlock(const char *title, const char *password_hint,
                               const char *unlock_label, const char *forgot_label,
                               const char *error_msg) {
    GtkWidget *col = NULL;
    make_locked_shell(title, &col);

    if (error_msg && error_msg[0]) {
        GtkWidget *err = gtk_label_new(error_msg);
        gtk_widget_add_css_class(err, "bounce-error-text");
        gtk_label_set_wrap(GTK_LABEL(err), TRUE);
        gtk_label_set_justify(GTK_LABEL(err), GTK_JUSTIFY_CENTER);
        gtk_box_append(GTK_BOX(col), err);
        bounce_a11y_announce(g_bounce.window, error_msg, TRUE);
    }

    GtkWidget *pw = gtk_password_entry_new();
    gtk_password_entry_set_show_peek_icon(GTK_PASSWORD_ENTRY(pw), TRUE);
    g_object_set(pw, "placeholder-text", password_hint ? password_hint : "", NULL);
    bounce_a11y_set_label(pw, password_hint ? password_hint : "");
    g_signal_connect(pw, "activate", G_CALLBACK(on_unlock_submit), pw);
    gtk_box_append(GTK_BOX(col), pw);

    GtkWidget *unlock_btn = gtk_button_new_with_label(unlock_label);
    gtk_widget_add_css_class(unlock_btn, "suggested-action");
    g_signal_connect(unlock_btn, "clicked", G_CALLBACK(on_unlock_submit), pw);
    gtk_box_append(GTK_BOX(col), unlock_btn);

    GtkWidget *forgot_btn = gtk_button_new_with_label(forgot_label);
    gtk_widget_add_css_class(forgot_btn, "flat");
    g_signal_connect(forgot_btn, "clicked", G_CALLBACK(on_unlock_forgot), NULL);
    gtk_box_append(GTK_BOX(col), forgot_btn);

    gtk_widget_grab_focus(pw);
}

typedef struct {
    GtkWidget *code_entry;
    GtkWidget *pw1_entry;
    GtkWidget *pw2_entry;
    GtkWidget *err_lbl;
} RecoverForm;

static void on_recover_submit(GtkWidget *w, gpointer data) {
    (void)w;
    RecoverForm *f = (RecoverForm *)data;
    const char *code = gtk_editable_get_text(GTK_EDITABLE(f->code_entry));
    const char *pw1 = gtk_editable_get_text(GTK_EDITABLE(f->pw1_entry));
    const char *pw2 = gtk_editable_get_text(GTK_EDITABLE(f->pw2_entry));
    if (strcmp(pw1, pw2) != 0) {
        g_autofree char *diff = bounce_tr("lock_passwords_differ");
        gtk_label_set_text(GTK_LABEL(f->err_lbl), diff);
        gtk_widget_set_visible(f->err_lbl, TRUE);
        bounce_a11y_announce(g_bounce.window, diff, TRUE);
        return;
    }
    goBounceRecoverSubmit((char *)code, (char *)pw1);
}

static void on_recover_no_code(GtkButton *btn, gpointer data) {
    (void)btn; (void)data;
    goBounceRecoverNoCode();
}

static void on_locked_back(GtkButton *btn, gpointer data) {
    (void)btn; (void)data;
    goBounceLockedBack();
}

void bounce_locked_show_recover(const char *title, const char *explanation,
                                const char *code_hint, const char *new_pw_hint,
                                const char *confirm_pw_hint, const char *recover_label,
                                const char *no_code_label, const char *back_label,
                                const char *error_msg, gboolean show_back) {
    GtkWidget *col = NULL;
    make_locked_shell(title, &col);

    GtkWidget *expl = gtk_label_new(explanation ? explanation : "");
    gtk_label_set_wrap(GTK_LABEL(expl), TRUE);
    gtk_label_set_justify(GTK_LABEL(expl), GTK_JUSTIFY_CENTER);
    gtk_box_append(GTK_BOX(col), expl);

    GtkWidget *err = gtk_label_new(error_msg ? error_msg : "");
    gtk_widget_add_css_class(err, "bounce-error-text");
    gtk_label_set_wrap(GTK_LABEL(err), TRUE);
    gtk_widget_set_visible(err, error_msg && error_msg[0]);
    gtk_box_append(GTK_BOX(col), err);
    if (error_msg && error_msg[0]) {
        bounce_a11y_announce(g_bounce.window, error_msg, TRUE);
    }

    GtkWidget *code = gtk_entry_new();
    gtk_entry_set_placeholder_text(GTK_ENTRY(code), code_hint ? code_hint : "");
    bounce_a11y_set_label(code, code_hint ? code_hint : "");
    gtk_box_append(GTK_BOX(col), code);

    GtkWidget *pw1 = gtk_password_entry_new();
    gtk_password_entry_set_show_peek_icon(GTK_PASSWORD_ENTRY(pw1), TRUE);
    g_object_set(pw1, "placeholder-text", new_pw_hint ? new_pw_hint : "", NULL);
    bounce_a11y_set_label(pw1, new_pw_hint ? new_pw_hint : "");
    gtk_box_append(GTK_BOX(col), pw1);

    GtkWidget *pw2 = gtk_password_entry_new();
    gtk_password_entry_set_show_peek_icon(GTK_PASSWORD_ENTRY(pw2), TRUE);
    g_object_set(pw2, "placeholder-text", confirm_pw_hint ? confirm_pw_hint : "", NULL);
    bounce_a11y_set_label(pw2, confirm_pw_hint ? confirm_pw_hint : "");
    gtk_box_append(GTK_BOX(col), pw2);

    RecoverForm *form = g_new0(RecoverForm, 1);
    form->code_entry = code;
    form->pw1_entry = pw1;
    form->pw2_entry = pw2;
    form->err_lbl = err;
    g_object_set_data_full(G_OBJECT(col), "recover-form", form, g_free);

    g_signal_connect(pw2, "activate", G_CALLBACK(on_recover_submit), form);

    GtkWidget *btn = gtk_button_new_with_label(recover_label);
    gtk_widget_add_css_class(btn, "suggested-action");
    g_signal_connect(btn, "clicked", G_CALLBACK(on_recover_submit), form);
    gtk_box_append(GTK_BOX(col), btn);

    GtkWidget *nocode = gtk_button_new_with_label(no_code_label);
    gtk_widget_add_css_class(nocode, "flat");
    g_signal_connect(nocode, "clicked", G_CALLBACK(on_recover_no_code), NULL);
    gtk_box_append(GTK_BOX(col), nocode);

    if (show_back) {
        GtkWidget *back = gtk_button_new_with_label(back_label);
        gtk_widget_add_css_class(back, "flat");
        g_signal_connect(back, "clicked", G_CALLBACK(on_locked_back), NULL);
        gtk_box_append(GTK_BOX(col), back);
    }
    gtk_widget_grab_focus(code);
}

static void on_recovered_open(GtkButton *btn, gpointer data) {
    (void)btn;
    const char *pw = (const char *)data;
    goBounceUnlockSubmit((char *)(pw ? pw : ""));
}

void bounce_locked_show_recovered(const char *title, const char *body,
                                  const char *settings_hint, const char *open_label,
                                  const char *new_password) {
    GtkWidget *col = NULL;
    make_locked_shell(title, &col);

    GtkWidget *b = gtk_label_new(body ? body : "");
    gtk_label_set_wrap(GTK_LABEL(b), TRUE);
    gtk_label_set_justify(GTK_LABEL(b), GTK_JUSTIFY_CENTER);
    gtk_box_append(GTK_BOX(col), b);

    if (settings_hint && settings_hint[0]) {
        GtkWidget *sh = gtk_label_new(settings_hint);
        gtk_widget_add_css_class(sh, "dim-label");
        gtk_label_set_wrap(GTK_LABEL(sh), TRUE);
        gtk_label_set_justify(GTK_LABEL(sh), GTK_JUSTIFY_CENTER);
        gtk_box_append(GTK_BOX(col), sh);
    }

    char *pw_copy = g_strdup(new_password ? new_password : "");
    g_object_set_data_full(G_OBJECT(col), "recovered-pw", pw_copy, g_free);

    GtkWidget *open_btn = gtk_button_new_with_label(open_label);
    gtk_widget_add_css_class(open_btn, "suggested-action");
    g_signal_connect(open_btn, "clicked", G_CALLBACK(on_recovered_open), pw_copy);
    gtk_box_append(GTK_BOX(col), open_btn);
}

typedef struct {
    char *confirm_title;
    char *confirm_body;
    char *confirm_btn;
    char *cancel_btn;
} DeadEndConfirmData;

static void dead_end_confirm_free(gpointer p) {
    DeadEndConfirmData *d = (DeadEndConfirmData *)p;
    if (!d) return;
    g_free(d->confirm_title);
    g_free(d->confirm_body);
    g_free(d->confirm_btn);
    g_free(d->cancel_btn);
    g_free(d);
}

static void on_reset_confirmed(gpointer data) {
    (void)data;
    goBounceResetInstall();
}

static void on_reset_clicked(GtkButton *btn, gpointer data) {
    (void)btn;
    DeadEndConfirmData *d = (DeadEndConfirmData *)data;
    bounce_show_confirm_dialog(d->confirm_title, d->confirm_body,
                               d->confirm_btn, d->cancel_btn, TRUE,
                               on_reset_confirmed, NULL);
}

void bounce_locked_show_dead_end(const char *title, const char *reason,
                                 const char *reset_expl, const char *reset_label,
                                 const char *confirm_title, const char *confirm_body,
                                 const char *confirm_btn, const char *cancel_btn,
                                 const char *back_label, gboolean show_back) {
    GtkWidget *col = NULL;
    make_locked_shell(title, &col);

    GtkWidget *r = gtk_label_new(reason ? reason : "");
    gtk_label_set_wrap(GTK_LABEL(r), TRUE);
    gtk_label_set_justify(GTK_LABEL(r), GTK_JUSTIFY_CENTER);
    gtk_box_append(GTK_BOX(col), r);

    GtkWidget *re = gtk_label_new(reset_expl ? reset_expl : "");
    gtk_widget_add_css_class(re, "dim-label");
    gtk_label_set_wrap(GTK_LABEL(re), TRUE);
    gtk_label_set_justify(GTK_LABEL(re), GTK_JUSTIFY_CENTER);
    gtk_box_append(GTK_BOX(col), re);

    DeadEndConfirmData *d = g_new0(DeadEndConfirmData, 1);
    d->confirm_title = g_strdup(confirm_title);
    d->confirm_body = g_strdup(confirm_body);
    d->confirm_btn = g_strdup(confirm_btn);
    d->cancel_btn = g_strdup(cancel_btn);
    g_object_set_data_full(G_OBJECT(col), "dead-end-data", d, dead_end_confirm_free);

    GtkWidget *reset_btn = gtk_button_new_with_label(reset_label);
    gtk_widget_add_css_class(reset_btn, "destructive-action");
    g_signal_connect(reset_btn, "clicked", G_CALLBACK(on_reset_clicked), d);
    gtk_box_append(GTK_BOX(col), reset_btn);

    if (show_back) {
        GtkWidget *back = gtk_button_new_with_label(back_label);
        gtk_widget_add_css_class(back, "flat");
        g_signal_connect(back, "clicked", G_CALLBACK(on_locked_back), NULL);
        gtk_box_append(GTK_BOX(col), back);
    }
}

static void on_failed_retry(GtkButton *btn, gpointer data) {
    (void)btn;
    const char *pw = (const char *)data;
    goBounceUnlockSubmit((char *)(pw ? pw : ""));
}

static void on_failed_quit(GtkButton *btn, gpointer data) {
    (void)btn; (void)data;
    bounce_gtk_quit();
}

void bounce_locked_show_failed(const char *title, const char *message,
                               const char *retry_label, const char *quit_label,
                               const char *retry_password) {
    GtkWidget *col = NULL;
    make_locked_shell(title, &col);

    GtkWidget *m = gtk_label_new(message ? message : "");
    gtk_label_set_wrap(GTK_LABEL(m), TRUE);
    gtk_label_set_justify(GTK_LABEL(m), GTK_JUSTIFY_CENTER);
    gtk_box_append(GTK_BOX(col), m);
    bounce_a11y_announce(g_bounce.window, message, TRUE);

    char *pw_copy = g_strdup(retry_password ? retry_password : "");
    g_object_set_data_full(G_OBJECT(col), "retry-pw", pw_copy, g_free);

    GtkWidget *retry = gtk_button_new_with_label(retry_label);
    gtk_widget_add_css_class(retry, "suggested-action");
    g_signal_connect(retry, "clicked", G_CALLBACK(on_failed_retry), pw_copy);
    gtk_box_append(GTK_BOX(col), retry);

    GtkWidget *quit = gtk_button_new_with_label(quit_label);
    gtk_widget_add_css_class(quit, "flat");
    g_signal_connect(quit, "clicked", G_CALLBACK(on_failed_quit), NULL);
    gtk_box_append(GTK_BOX(col), quit);
}
