//go:build (linux && !android) || freebsd || openbsd

#ifndef BOUNCE_GTK_UI_H
#define BOUNCE_GTK_UI_H

#define GDK_VERSION_MIN_REQUIRED GDK_VERSION_4_14

#include <gtk/gtk.h>
#include <gio/gio.h>
#include <gst/gst.h>
#include <stdbool.h>
#include <stdint.h>

// Root view identifiers
typedef enum {
    BOUNCE_ROOT_LOCKED = 0,
    BOUNCE_ROOT_ONBOARDING = 1,
    BOUNCE_ROOT_MAIN = 2,
} BounceRootView;

// Banner severity
typedef enum {
    BOUNCE_BANNER_INFO = 0,
    BOUNCE_BANNER_WARNING = 1,
    BOUNCE_BANNER_ERROR = 2,
} BounceBannerSeverity;

// Thread kind (matches Go ThreadKind)
typedef enum {
    BOUNCE_THREAD_DM = 1,
    BOUNCE_THREAD_GROUP = 2,
} BounceThreadKind;

// Delivery states (matches Go DeliveryState)
typedef enum {
    BOUNCE_DELIVERY_NONE = 0,
    BOUNCE_DELIVERY_ON_DEVICE = 1,
    BOUNCE_DELIVERY_SYNCED = 2,
    BOUNCE_DELIVERY_DELIVERED = 3,
    BOUNCE_DELIVERY_READ = 4,
    BOUNCE_DELIVERY_UNDELIVERABLE = 5,
} BounceDeliveryState;

// Camera target identifies which screen currently owns the QR scanner
typedef enum {
    BOUNCE_CAM_NONE = 0,
    BOUNCE_CAM_ONBOARDING_SYNC = 1,
    BOUNCE_CAM_ADD_CONTACT = 2,
    BOUNCE_CAM_LINK_ENCRYPTED = 3,
} BounceCameraTarget;

// Global GTK application state (owned strictly by the GLib main thread)
typedef struct BounceApp {
    GtkApplication *app;
    GtkWidget *window;
    GtkWidget *toast_overlay;
    GtkWidget *toast_revealer;
    GtkWidget *toast_label;
    guint toast_timer_id;

    GtkWidget *root_stack;
    GtkWidget *locked_container;
    GtkWidget *onboarding_container;
    GtkWidget *main_container;

    // Adaptive main shell
    GtkWidget *shell_stack;      // "split" vs subviews ("add_contact", "contacts", "new_group", "devices", "settings", "contact_profile", "group_info")
    GtkWidget *wide_box;         // wide mode: wide_banner_slot above split_paned
    GtkWidget *wide_banner_slot;
    GtkWidget *split_paned;
    GtkWidget *narrow_stack;     // used when width < 720px: "sidebar" vs "detail"
    GtkWidget *sidebar_box;
    GtkWidget *sidebar_banner_slot;
    GtkWidget *detail_box;
    GtkWidget *sidebar_slot;
    GtkWidget *detail_slot;
    gboolean is_narrow;
    gboolean detail_active;

    // Shell banners
    GtkWidget *banner_box;
    GtkWidget *banner_revoked;
    GtkWidget *banner_network;
    GtkWidget *banner_sync;
    GtkWidget *banner_sync_bar;
    GtkWidget *banner_recovery;

    // Shell sidebar controls
    GtkWidget *sidebar_footer;
    GtkWidget *search_btn;
    GtkWidget *menu_btn;
    GtkWidget *search_entry;
    GtkWidget *footer_icon;
    GtkWidget *thread_list_box;
    GtkWidget *thread_scroll;
    GtkWidget *thread_empty_box;
    GtkWidget *thread_empty_title;
    GtkWidget *thread_empty_body;

    // Subviews hosted inside shell_stack
    GtkWidget *subview_slot;
    char *current_subview;       // NULL or "add_contact", "contacts", "new_group", "devices", "settings", "contact_profile", "group_info", "link_device"
    char *subview_target_id;     // userID or groupID for profile/group_info

    // Active conversation state
    BounceThreadKind active_kind;
    char *active_thread_id;
    GtkWidget *conv_root;
    GtkWidget *conv_header_slot;
    GtkWidget *conv_back_btn;
    GtkWidget *conv_timeline_stack; // "list" vs "empty"
    GtkWidget *conv_empty_title;
    GtkWidget *conv_empty_sub;
    GtkWidget *conv_scroll;
    GtkWidget *conv_list_view;
    GListModel *conv_timeline_model;
    GHashTable *conv_bound_slots;
    GtkWidget *conv_typing_label;
    GtkWidget *conv_jump_btn;
    GtkWidget *conv_jump_badge;
    GtkWidget *conv_composer_view;
    GtkWidget *conv_composer_scroll;
    GtkWidget *conv_composer_stack; // "input" vs "disabled"
    GtkWidget *conv_disabled_label;
    GtkWidget *conv_attach_strip;
    GtkWidget *conv_char_count;
    gboolean conv_at_bottom;
    gboolean conv_user_scrolled;
    gboolean conv_in_pin;
    guint draft_timer_id;
    gint64 last_typing_sent;

    // Modals / overlays (all hosted inside the single main window)
    GtkWidget *modal_layer;
    GPtrArray *modal_stack;
    GtkWidget *unmanageable_dialog;
    char *unmanageable_device_id;

    // Active-device heartbeat timer (30s while foregrounded) & relative timestamp tick (60s)
    guint active_timer_id;
    guint timestamp_timer_id;
    gboolean window_active;
    gboolean close_to_tray;
    gboolean tray_available;
    gboolean device_revoked;
    gboolean dark_theme;
    gboolean rtl;

    // CSS provider
    GtkCssProvider *css_provider;

    // Camera state
    BounceCameraTarget cam_target;
    GtkWidget *cam_picture;
    GtkWidget *cam_status_label;
    void *cam_pipeline; // GstElement*
    guint64 cam_last_qr_ms;
    gboolean cam_qr_claimed;
} BounceApp;

extern BounceApp g_bounce;

// App lifecycle & event pump (c_app.c)
int bounce_gtk_run(int width, int height, gboolean dark, gboolean rtl, gboolean close_to_tray);
void bounce_gtk_schedule_drain(void);
void bounce_gtk_quit(void);
void bounce_gtk_present_window(void);
void bounce_gtk_set_dark_theme(gboolean dark);
void bounce_gtk_set_rtl(gboolean rtl);
void bounce_gtk_set_tray_state(gboolean close_to_tray, gboolean available);
gboolean bounce_gtk_has_theme_icon(const char *name);
void bounce_gtk_set_root_view(BounceRootView view);
void bounce_gtk_show_toast(const char *message, gboolean high_priority);
void bounce_gtk_post_notification(const char *id, const char *title, const char *body,
                                  const char *open_thread, gboolean show_mark_read,
                                  const uint8_t *icon_png, int icon_len);
void bounce_gtk_clear_notification(const char *id);
void bounce_gtk_copy_to_clipboard(const char *text, gboolean show_toast);

// Reusable accessible widgets (c_widgets.c)
void bounce_a11y_set_label(GtkWidget *w, const char *label);
void bounce_a11y_set_description(GtkWidget *w, const char *desc);
void bounce_a11y_link_label_desc(GtkWidget *target, GtkWidget *label_w, GtkWidget *desc_w);
void bounce_a11y_announce(GtkWidget *w, const char *text, gboolean high_priority);

GdkTexture *bounce_texture_from_bytes(const uint8_t *data, int len);
GdkTexture *bounce_texture_from_rgba(const uint8_t *rgba, int width, int height);
GtkWidget *bounce_logo_widget(int width, int height);
GtkWidget *bounce_app_icon_widget(int size);
GtkWidget *bounce_status_icon_new(const char *name, int size, const char *a11y_label);
GtkWidget *bounce_jump_icon_new(int size);
GtkWidget *bounce_delivery_icon_new(BounceDeliveryState state, int size, const char *label);
GtkWidget *bounce_avatar_new(int size, const char *initial, uint8_t r, uint8_t g, uint8_t b,
                             const uint8_t *img_bytes, int img_len,
                             gboolean online_dot, gboolean note_to_self, const char *a11y_label);
void bounce_avatar_set_initial(GtkWidget *avatar, const char *initial);
void bounce_avatar_set_image(GtkWidget *avatar, const uint8_t *img_bytes, int img_len);
GtkWidget *bounce_editable_avatar_button_new(GtkWidget *avatar, const char *tooltip,
                                             GCallback clicked_cb, gpointer user_data);
void bounce_append_save_cancel_buttons(GtkWidget *row,
                                       const char *save_label, GCallback on_save, gpointer save_data,
                                       const char *cancel_label, GCallback on_cancel, gpointer cancel_data);
GtkWidget *bounce_clamped_scroll(GtkWidget *child, int max_width);
GtkWidget *bounce_section_new(const char *heading);
GtkWidget *bounce_listbox_new(void);
GtkWidget *bounce_user_list_wrap(GtkWidget *lb, int count, int max_height,
                                 const char *search_placeholder,
                                 GtkWidget *subview_root, const char *search_key,
                                 GtkWidget **out_search);
GtkWidget *bounce_action_row_new(const char *title, const char *subtitle, GtkWidget *trailing,
                                 gboolean activatable);
void bounce_row_ellipsize_title(GtkWidget *row);
GtkWidget *bounce_switch_row_new(const char *title, const char *subtitle, gboolean active,
                                 GtkWidget **out_switch);
GtkWidget *bounce_combo_row_new(const char *title, const char *subtitle,
                                const char **items, int count, int selected,
                                GtkWidget **out_dropdown);
GtkWidget *bounce_banner_new(BounceBannerSeverity sev, const char *text,
                             const char *action_label, GCallback action_cb, gpointer action_data,
                             gboolean dismissible, GCallback dismiss_cb, gpointer dismiss_data);
GtkWidget *bounce_subview_header(const char *title, const char *back_label,
                                 GCallback back_cb, gpointer back_data,
                                 GtkWidget *trailing);
GtkWidget *bounce_modal_new(const char *title, int width, int height, gboolean non_dismissible);
void bounce_modal_set_title(GtkWidget *modal, const char *title);
void bounce_modal_set_child(GtkWidget *modal, GtkWidget *child);
void bounce_modal_present(GtkWidget *modal);
void bounce_modal_close(GtkWidget *modal);
gboolean bounce_modal_handle_escape(void);
void bounce_subview_register_scroll(GtkWidget *root, GtkWidget *scroll);
void bounce_subview_register_editable(GtkWidget *root, const char *key, GtkWidget *widget, gulong changed_handler_id);
void bounce_show_confirm_dialog(const char *title, const char *body,
                                const char *confirm_label, const char *cancel_label,
                                gboolean destructive,
                                void (*on_confirm)(gpointer), gpointer user_data);
void bounce_show_info_dialog(const char *title, const char *body, const char *ok_label);
void bounce_show_go_confirm(const char *title, const char *body,
                            const char *confirm_label, const char *cancel_label,
                            gboolean destructive, const char *tag, const char *arg1, const char *arg2);
void bounce_show_mute_picker(BounceThreadKind kind, const char *thread_id);
void bounce_show_retention_picker(const char *user_id, int current_idx);
void bounce_show_history_warning_dialog(const char *group_id);
void bounce_clear_box(GtkWidget *box);

// Blob input stream & video thumbnail extraction (c_blob_stream.c)
GInputStream *bounce_blob_stream_new(uint64_t reader_handle, int64_t file_size);
gboolean bounce_extract_video_thumb(uint64_t reader_handle, int64_t file_size,
                                    uint8_t **out_rgba, int *out_w, int *out_h);
void bounce_g_free(void *p);

// Native GStreamer camera QR viewfinder (c_camera.c)
GtkWidget *bounce_camera_widget_new(BounceCameraTarget target, const char *point_hint,
                                    const char *unavail_text);
void bounce_camera_stop(void);

// Locked / startup screens (c_locked.c)
void bounce_locked_show_opening(const char *title);
void bounce_locked_show_unlock(const char *title, const char *password_hint,
                               const char *unlock_label, const char *forgot_label,
                               const char *error_msg);
void bounce_locked_show_recover(const char *title, const char *explanation,
                                const char *code_hint, const char *new_pw_hint,
                                const char *confirm_pw_hint, const char *recover_label,
                                const char *no_code_label, const char *back_label,
                                const char *error_msg, gboolean show_back);
void bounce_locked_show_recovered(const char *title, const char *body,
                                  const char *settings_hint, const char *open_label,
                                  const char *new_password);
void bounce_locked_show_dead_end(const char *title, const char *reason,
                                 const char *reset_expl, const char *reset_label,
                                 const char *confirm_title, const char *confirm_body,
                                 const char *confirm_btn, const char *cancel_btn,
                                 const char *back_label, gboolean show_back);
void bounce_locked_show_failed(const char *title, const char *message,
                               const char *retry_label, const char *quit_label,
                               const char *retry_password);

// Onboarding screens (c_onboarding.c)
void bounce_onboarding_show_welcome(const char *create_title, const char *create_sub,
                                    const char *link_title, const char *link_sub,
                                    const char *lang_label, const char **lang_labels,
                                    const char **lang_tags, int lang_count, int selected_lang);
void bounce_onboarding_show_create(const char *title, const char *back_label,
                                   const char *add_photo_label, const char *change_photo_label,
                                   const char *name_label, const char *device_label,
                                   const char *device_help, const char *default_device,
                                   const char *create_label, const char *error_msg);
void bounce_onboarding_show_link_step1(const char *title, const char *back_label,
                                       const char *instructions, const char *device_label,
                                       const char *device_help, const char *default_device,
                                       const char *continue_label);
void bounce_onboarding_show_link_step2(const char *title, const char *back_label,
                                       const char *point_hint, const char *unavail_text,
                                       const char *paste_label, const char *paste_btn,
                                       const char *submit_label, const char *error_msg);
void bounce_onboarding_show_link_progress(const char *title, const char *status_text,
                                          const char *progress_text,
                                          const char *keep_open_text, double fraction,
                                          gboolean determinate, gboolean cancellable,
                                          const char *cancel_label, gboolean failed,
                                          const char *retry_label);

// Main shell & thread list (c_shell.c)
typedef struct {
    BounceThreadKind kind;
    const char *id;
    const char *title;
    const char *preview;
    const char *time_str;
    const char *unread_badge;
    int unread_count;
    gboolean online;
    gboolean muted;
    gboolean is_note_to_self;
    gboolean is_pending_invite;
    gboolean blocked;
    BounceDeliveryState delivery;
    const char *delivery_label;
    const char *avatar_initial;
    uint8_t avatar_r, avatar_g, avatar_b;
    const uint8_t *avatar_bytes;
    int avatar_len;
} BounceThreadRowData;

void bounce_shell_init_widgets(void);
void bounce_shell_update_chrome(const char *search_hint, const char *more_label,
                                const char *m_add_contact, const char *m_contacts,
                                const char *m_new_group, const char *m_devices,
                                const char *m_settings, gboolean device_revoked);
void bounce_shell_update_banners(gboolean revoked, const char *revoked_text,
                                 gboolean show_network, const char *network_text,
                                 gboolean syncing, const char *sync_text, const char *sync_detail, double sync_prog,
                                 gboolean show_recovery, const char *recovery_text,
                                 const char *recovery_btn, const char *dismiss_label);
void bounce_shell_threads_begin(const char *empty_title, const char *empty_body,
                                const char *select_prompt);
void bounce_shell_threads_add(const BounceThreadRowData *row);
void bounce_shell_threads_commit(gboolean scroll_to_top);
void bounce_shell_show_split(void);
void bounce_shell_set_search_open(gboolean open);
void bounce_shell_show_subview(const char *name, const char *target_id, GtkWidget *content);
void bounce_shell_check_narrow(int width);

// Conversation, Group Invite & Overlays (c_conversation.c)
typedef struct {
    const char *id;
    const char *name;
    const char *size_str;
    int width;
    int height;
    const uint8_t *blurhash_rgba;
    int bh_w, bh_h;
    const uint8_t *thumb_bytes;
    int thumb_len;
    gboolean is_image;
    gboolean is_video;
    gboolean embedded;
    gboolean downloaded;
    gboolean wanted;
    double progress;
} BounceAttachmentData;

typedef struct {
    const char *id;
    gboolean is_system;
    gboolean is_outgoing;
    gboolean merged_with_prev;
    gboolean merged_with_next;
    gboolean show_date_pill;
    const char *date_pill_text;
    const char *author_id;
    const char *author_name;
    const char *author_initial;
    uint8_t author_r, author_g, author_b;
    const uint8_t *author_img;
    int author_img_len;
    const char *text_raw;
    const char *text_markup;
    gboolean truncated;
    const char *time_str;
    const char *full_time_str;
    gboolean expires;
    BounceDeliveryState delivery;
    const char *delivery_label;
    gboolean pending;
    const BounceAttachmentData *attachments;
    int attachment_count;
} BounceTimelineRowData;

void bounce_conv_open_header(BounceThreadKind kind, const char *thread_id,
                             const char *title, const char *subtitle,
                             gboolean is_note_to_self, gboolean online, gboolean muted,
                             const char *avatar_initial, uint8_t r, uint8_t g, uint8_t b,
                             const uint8_t *avatar_bytes, int avatar_len,
                             const char *draft_text, const char *disabled_reason);
void bounce_conv_update_header(BounceThreadKind kind,
                               const char *title, const char *subtitle,
                               gboolean is_note_to_self, gboolean online, gboolean muted,
                               const char *avatar_initial, uint8_t r, uint8_t g, uint8_t b,
                               const uint8_t *avatar_bytes, int avatar_len,
                               const char *disabled_reason);
void bounce_conv_timeline_set_empty(const char *empty_title, const char *empty_subtitle);
void bounce_conv_timeline_reset(guint count);
void bounce_conv_timeline_prepend(guint added);
void bounce_conv_timeline_splice(guint pos, guint removed, guint added);
void bounce_conv_timeline_rebind(guint pos);
void bounce_conv_populate_timeline_slot(GtkWidget *slot, const BounceTimelineRowData *row);
void bounce_conv_timeline_commit(gboolean scroll_bottom, int unread_below);
void bounce_conv_scroll_to_bottom(void);
guint bounce_conv_timeline_get_n_items(void);
void bounce_conv_set_typing(const char *typing_text);
void bounce_conv_set_pending_attachments(const char **names, const char **sizes, int count);
void bounce_conv_focus_composer(void);
void bounce_conv_clear_active(const char *select_prompt);
void bounce_conv_show_group_invite(const char *group_id, const char *group_name,
                                   const char *invited_by_text,
                                   const char *avatar_initial, uint8_t r, uint8_t g, uint8_t b,
                                   const uint8_t *avatar_bytes, int avatar_len,
                                   const char **member_names, const gboolean *member_admins, int member_count,
                                   const char **invite_names, int invite_count);
void bounce_show_image_viewer(const char *title, const char **file_ids, const char **names,
                              int count, int start_index);
void bounce_show_video_player(const char *file_id, const char *filename,
                              uint64_t reader_handle, int64_t file_size);
void bounce_show_member_quick_card(const char *user_id, const char *display_name,
                                   const char *initial, uint8_t r, uint8_t g, uint8_t b,
                                   const uint8_t *avatar_bytes, int avatar_len, gboolean has_photo);
const char *bounce_member_card_get_uid(void);
void bounce_member_card_update(const char *user_id, const char *display_name,
                               const char *initial, uint8_t r, uint8_t g, uint8_t b,
                               const uint8_t *avatar_bytes, int avatar_len, gboolean has_photo);
void bounce_show_expanded_message(const char *sender, const char *full_time,
                                  const char *raw_text, const char *markup);

// Contacts, Add Contact & Contact Profile (c_contacts.c)
typedef struct {
    const char *id;
    const char *display_name;
    const char *self_name;
    const char *initial;
    uint8_t r, g, b;
    const uint8_t *avatar_bytes;
    int avatar_len;
    gboolean online;
    gboolean muted;
    gboolean blocked;
} BounceContactRowData;

void bounce_contacts_show(const char *search_query, gboolean device_revoked,
                          gboolean has_self, const char *self_id,
                          const BounceContactRowData *active, int active_count,
                          const BounceContactRowData *blocked, int blocked_count);
void bounce_add_contact_show(const char *code_text, const uint8_t *qr_png, int qr_len,
                             const char *scan_status, gboolean scan_busy, gboolean scan_error);
void bounce_add_contact_update_code(const char *code_text, const uint8_t *qr_png, int qr_len);
void bounce_add_contact_update_scan_status(const char *status, gboolean busy, gboolean is_error);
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
                                 const uint8_t *avatar_bytes, int avatar_len, gboolean has_photo);

// Groups: New Group & Group Info (c_groups.c)
typedef struct {
    const char *user_id;
    const char *display_name;
    const char *initial;
    uint8_t r, g, b;
    const uint8_t *avatar_bytes;
    int avatar_len;
    gboolean is_admin;
    gboolean is_self;
    gboolean can_promote;
    gboolean can_demote;
    gboolean can_remove;
} BounceGroupMemberData;

void bounce_new_group_show(const BounceContactRowData *contacts, int count,
                           uint8_t avatar_r, uint8_t avatar_g, uint8_t avatar_b,
                           int default_retention_idx,
                           gboolean restrict_users, gboolean restrict_edits, gboolean restrict_posting);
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
                            const uint8_t *avatar_bytes, int avatar_len, gboolean has_photo);
void bounce_group_show_invite_picker(const char *group_id, const BounceContactRowData *candidates, int count);

// Devices & Link a Device (c_devices.c)
typedef struct {
    const char *id;
    const char *name;
    const char *fallback_label;
    const char **listener_labels;
    const char **listener_addresses;
    int listener_count;
    const char *subtitle;
    const char *last_seen_str;
    const char *created_str;
    gboolean is_local;
    gboolean online;
    gboolean encrypted;
} BounceDeviceRowData;

void bounce_devices_show(const BounceDeviceRowData *devices, int count);
const char *bounce_devices_get_edit_id(void);
void bounce_devices_update_edit_modal(gboolean exists, const char *name,
                                      const char **listener_labels, const char **listener_addresses, int listener_count,
                                      const char *last_seen, const char *created);
void bounce_link_device_show(const char *sync_code, const uint8_t *qr_png, int qr_len,
                             const char *enc_status, gboolean enc_busy, gboolean enc_error);
void bounce_link_device_update_code(const char *sync_code, const uint8_t *qr_png, int qr_len);
void bounce_link_device_update_enc_status(const char *status, gboolean busy, gboolean is_error);
void bounce_show_unmanageable_device_modal(const char *device_id, const char *device_name);
void bounce_dismiss_unmanageable_device_modal(const char *device_id);

// Settings & Security Dialogs (c_settings.c)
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
                          const char *version_str);
void bounce_security_show_password_set_dialog(gboolean changed, gboolean needs_restart, gboolean offer_recovery);
void bounce_security_show_recovery_code_dialog(const char *code);
void bounce_security_show_action_error(const char *message);

// Localized string helper implemented in Go (bridge.go)
char *bounce_tr(const char *key);

// Headless GTK4/a11y/blob-stream smoke test entry point (c_app.c)
int bounce_gtk_smoke_test(uint64_t reader_handle, int64_t file_size);
int bounce_gtk_smoke_init_shell(void);
void bounce_gtk_smoke_teardown_shell(void);
int bounce_gtk_smoke_avatar_and_banners(const uint8_t *img_bytes, int img_len,
                                        uint8_t expect_r, uint8_t expect_g, uint8_t expect_b);
int bounce_avatar_smoke_sample_center(GtkWidget *avatar, uint8_t *out_r, uint8_t *out_g, uint8_t *out_b, uint8_t *out_a);
gboolean bounce_smoke_conv_has_scaffold(void);
void bounce_smoke_subview_set_editable(const char *key, const char *text);
char *bounce_smoke_subview_get_editable(const char *key);
char *bounce_smoke_member_card_name(void);
int bounce_smoke_check_image_sizing(void);

#endif // BOUNCE_GTK_UI_H
