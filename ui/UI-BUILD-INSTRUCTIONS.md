# Building a Bounce UI

This guide is the authoritative reference for building a new native Bounce UI (for example, GTK4, Swift/SwiftUI for macOS or iOS, WinUI 3, etc.). Every Bounce UI shares the same Go chat engine (`chat/`), the same canonical screens and user flows, and the same internationalized copy (`ui/i18n/locales/en.json`).

Read [docs/design.md](../docs/design.md) for protocol background (Tor peering, device groups, group consensus, mailboxes, and encrypted devices). Read this document for everything a UI must implement.

---

## 1. Core Principles

1. **One engine, push-based state.** The UI never touches SQLite, Tor, or cryptography. It starts `chat.Engine`, drains `Engine.Events()`, and sends non-blocking commands back to `Engine`. Every open screen, header, detail sheet, and modal must react to incoming engine events in real time without losing in-progress edits (composer drafts, inline rename inputs).
2. **One canonical screen & flow model.** Every Bounce UI implements the same screens, navigation destinations, settings, edge-case dialogs, and immediate-write interaction model (adapted to native desktop or mobile idioms).
3. **One string catalog.** Every user-visible string in every UI must be defined in `ui/i18n/locales/en.json` and generated via `go generate ./ui/i18n`. Never hardcode user-visible English strings in UI code.
4. **Immediate write everywhere.** Toggles, pickers, and dropdowns persist on change; inline text fields (profile name, nickname, group name, device name) save via compact icon buttons in the order **Save (checkmark, left)** → **Cancel (cross, right)** with localized tooltips/a11y labels, kept **always visible** beside the input (disabled when unmodified, enabled when dirty); multi-line private notes auto-save on debounce/blur. Do not build bottom `Save`/`Cancel` form bars for detail or settings screens.
5. **Single-window desktop experience.** Desktop UIs keep every Bounce screen, dialog, alert, picker, and media viewer inside the one main window (using in-window modal sheets/overlays stacked over the main shell). Only native OS file open/save pickers open an OS dialog.
6. **System theme adaptation & cross-client identity colors.** Inherit the host OS/desktop theme colors by default (including chat bubbles and controls) so Bounce adapts cleanly across user themes. Derive per-user/group default avatar and group sender-name colors using the single canonical HSV formula (Section 6.4) so every client shows the same color for a given ID.
7. **Long-name truncation & extreme-input resilience.** Names/nicknames can be up to `MaximumNameLength` (128 runes) and messages/notes up to `15,000` runes without whitespace. Never allow a long name or unbroken message to push a header, list row, detail page, or modal wider than its container: ellipsize name labels (`...`) to the available width, clamp detail views and modals horizontally, and word/character-wrap long body text inside vertically scrollable containers.

---

## 2. Bridging to the Go Engine

Depending on the UI language, bind to `chat.Engine` in one of two ways:

- **Go UIs and cgo-embedded native UIs** (see `ui/gtk/` for the native C11/GTK4-via-cgo desktop pattern) call `chat.Open(...)` and consume `Engine.Events() <-chan chat.Event` directly, reusing `ui/i18n`, `ui/assets`, BlurHash, QR, and `platform/` in a single binary.
  - When crossing cgo with C structs, never embed Go slice or string pointers inside structs passed to C — allocate C-heap copies (e.g. via a per-call arena using `C.CString` / `C.CBytes` / `C.calloc`) and test under `GOEXPERIMENT=cgocheck2`.
- **Separate-process / FFI native UIs** (Swift, Kotlin, C#/WinUI, Rust) expose a thin Go bridge package (see `ui/android/goengine/` for gomobile and `ui/windows/goengine/` for an in-process C-ABI shared library via `-buildmode=c-shared`):
  - `chat.MarshalEvent(ev)` returns `(eventType string, jsonPayload []byte, err error)`.
  - Every `chat.Event` marshals to **PascalCase JSON** using Go's default struct field names (no JSON struct tags).
  - Binary payloads (`SetProfile` image, `UpdateProfileImage`, `SetGroupImage`, `CreateGroup` image, `SetNotificationIcon`, `GetFileData`, `OpenFile`) cross the FFI boundary as raw byte buffers or file handles/streams rather than base64 JSON.
  - Maintain a `BindingVersion` constant checked at startup so stale native bindings fail loudly instead of crashing on mismatched signatures.
  - For in-process C-ABI shared libraries (`-buildmode=c-shared`): export a matching Go `free` function for every heap string/buffer returned across the ABI (never free across C runtimes), expose shared Go media helpers (`SA2-02` bounded image decode, BlurHash, QR encode/decode, `OpenFile` random-access handles) so native UIs don't duplicate format decoders or decompression-bomb checks, stamp `VERSION_LDFLAGS` (`chat.buildRevision`, `chat.buildModified`) into the library build so `VersionString()` matches desktop builds, and on Windows MinGW cross-builds pass `-extldflags=-static-libgcc` so the DLL has no external MinGW runtime DLL dependencies.

---

## 3. Startup, Unlock, Recovery & Shutdown Lifecycle

The engine is opened synchronously before the main UI shell is rendered:

```go
engine, err := chat.Open(network, platform, password)
```

Show a neutral **Opening / Loading** screen while `chat.Open` runs and until the first `InitialState` event arrives. Never flash Onboarding before `InitialState` is received.

### Startup Error State Machine

Route `chat.Open` errors using `errors.Is`:

| Error | Screen | Behavior |
|---|---|---|
| `nil` | Main Shell or Onboarding | Start draining `engine.Events()`. Wait for `InitialState`. |
| `chat.ErrPasswordRequired` | **Unlock** | Prompt for password (`lock_unlock_title`). Submit retries `chat.Open` with entered password. Offer `Forgot password?` → **Recover**. |
| `chat.ErrWrongPassword` | **Unlock** | Stay on Unlock and show `lock_wrong_password`. |
| `chat.ErrKeystoreSecretMissing` | **Recover** | Explain keystore secret was lost (`lock_recover_keystore`). Accept recovery code + optional new password (`chat.Recover`). Offer `I don't have a recovery code` → **Dead End**. |
| `chat.ErrKeyFileMissing` | **Dead End** | Show `lock_dead_end_key_file_missing` + Reset flow (`chat.Reset`). |
| `chat.ErrKeyFileDamaged` | **Dead End** | Show `lock_dead_end_key_file_damaged` + Reset flow (`chat.Reset`). |
| `chat.ErrKeystoreUnavailable` | **Open Failed (Retryable)** | Show `lock_keystore_unavailable_title` / `lock_keystore_unavailable` + `Try again` (+ `Quit` on desktop). |
| Any other error | **Open Failed (Retryable)** | Show `lock_failed_title` + error message + `Try again` (+ `Quit` on desktop). |

### Recovery & Reset Flows

- **`chat.Recover(platform, recoveryCode, newPassword)`**
  - `chat.ErrMistypedRecoveryCode` → show `lock_code_mistyped` inline.
  - `chat.ErrWrongRecoveryCode` → show `lock_code_wrong` inline.
  - `chat.ErrNoRecoveryCode`, `chat.ErrKeyFileMissing`, `chat.ErrKeyFileDamaged` → transition to **Dead End** (`lock_dead_end_never_had_code`, etc.).
  - `nil` → show **Recovered Confirmation** (`lock_recovered_title`, tailored to whether `newPassword != ""`), then `Open Bounce` calls `chat.Open(network, platform, newPassword)`.
- **`chat.Reset(platform)`**
  - Always gate behind a destructive confirmation dialog (`lock_reset_confirm_title` / `lock_reset_confirm_body`).
  - On success, call `chat.Open(network, platform, "")` to enter Onboarding with a clean install.
- **`engine.Shutdown()`**
  - Call on clean application quit (or when the user explicitly stops a mobile background service). Also handle the `Quit` event from `engine.Events()`.

---

## 4. Bidirectional Async Engine Contract

### 4.1 Inbound: `Engine.Events() <-chan chat.Event`

1. **`InitialState` is always event #1.** It snapshots:
   - `DeviceRevoked`, `NetworkOnline`, `SecurityStatus`
   - `Profile *User` (`nil` means unconfigured → show **Onboarding**)
   - `Settings`, `SyncDevices`, `Users`, `Groups` — **note:** `InitialState.Users` is queried with `profile = false` and **never includes `Profile`**. Any UI store that indexes DM threads by `Users` (including `ThreadList`, `openThread`, `SetDMState`, and reopen-on-activity checks) must seed `Users[Profile.ID] = Profile` when applying `InitialState` (while still excluding `Profile.ID` from the regular alphabetical contacts list) and keep `Profile.State` in sync on `SetDMState`/`SetUserState` so Note to Self persists across restarts.
   - **Windowed history** for open DMs (including Note to Self when `Profile.State.Open`) and groups, tiered by thread activity rank: top **30** most recently active threads (within 30 days) load up to **100** messages; ranks **31–100** (or older threads in the top 30) load up to **15** messages; threads ranked **101+** load **1** preview item (plus any newer status update, or the latest status update when a thread has 0 messages), along with scoped `FileProgress` and `Drafts`. Closed DMs (`User.State.Open == false`) do **not** include their message history in `InitialState`.
   - `ThreadStates []ThreadHistoryState`: per open thread `{Thread, IsGroup, UnreadCount, HasMore, NextCursor}`, carrying the authoritative total unread count (including messages older than the startup window), whether older pages remain on disk, and the engine-computed exclusive cursor (`HistoryCursor{Timestamp, SavedAt, ID}`) for the next page.
   - Note: `DeliveredTo` and `ReadReceipts` are populated only on outgoing messages (`Author == selfID`), as delivery/read checkmarks apply only to sent messages.
2. **Thread history on DM open (`DMHistory`).** Calling `SetOpenDM(userID, true, actionID)` on a closed DM emits `SetDMState` followed by `DMHistory{UserID, History}` carrying that thread's newest bounded window (up to 100 messages), updates, `ThreadStates`, and progress.
3. **On-demand older history (`ThreadHistoryPage`).** Calling `LoadThreadHistory(threadID, isGroup, beforeTimestamp, beforeSavedAt, beforeID, limit)` with the thread's stored `NextCursor` emits `ThreadHistoryPage{Thread, IsGroup, HasMore, NextCursor, History}` carrying the next older page (deduplicated against already-loaded items) and the next cursor to store. Pass `limit = chat.DefaultThreadHistoryPageSize` (`200`).
4. **Coalesced progress events.** High-frequency events (`InitialSyncProgress`, `FileDownloadProgress`) are coalesced inside the engine queue so a slow UI never stalls engine goroutines. `InitialSyncProgress` carries `Completed` and `Total`, advancing monotonically across split reference offers and multi-stage catch-ups; the UI computes the bar fraction (`Completed / Total`, clamped to `[0, 1]`) and displays `X.X% (N/M)` right-aligned on the same row as `"Importing your messages..."` (when `Total > 0`) above the progress bar so movement stays visible even on very large syncs.
5. **Bulk catch-up & event bursts (`CatchUpMessages`, `MessageDelivered`).** After reconnecting or syncing, the engine delivers batched `DirectMessages`, `GroupMessages`, `ReadReceipts`, and `Seen` IDs together with `InitialSync bool` — apply them in one batch without replaying individual notifications or alerts. During a large outgoing sync to a newly linked device, the engine can also emit thousands of `MessageDelivered` events in rapid bursts (one per ACKed message). Maintain an **O(1) message-ID index** in the UI store (never linearly scan all timelines per event), only mark the thread list dirty when a delivery/read status actually changes on the thread's latest message, and **coalesce bursts of ready events on the UI thread** so the thread list and active conversation re-render at most once per burst (yielding to OS input/paint between chunks) instead of freezing the UI.
6. **Structured OS Notifications (`PostNotification` / `ClearNotification`).**
   The engine never emits localized English notification strings. `PostNotification` carries:
   - `ID` (string — echoed later in `ClearNotification`)
   - `Kind`: `NotificationDirectMessage`, `NotificationGroupMessage`, `NotificationGroupAdded`, or `NotificationGroupInvited`
   - `OpenThread` (thread ID string to deep-link into when tapped)
   - `Icon` (optional PNG bytes)
   - `AuthorID`, `AuthorName`, `GroupName`, `Text`, `ImageCount`, `FileCount`

   Format titles and bodies using the shared i18n keys (`notification_attachment_photo`, `notification_attachment_file`, `notification_attachment_mixed`, `notification_group_message`, `notification_group_added`, `notification_group_invited`).

### 4.2 Complete Event Groups (`chat/events.go`)

- **Lifecycle & Network:** `InitialState`, `NetworkOnline`, `NetworkOffline`, `AnotherDeviceActive`, `NoOtherDeviceActive` *(no UI indicator required)*, `Quit`.
- **Profile & Pairing:** `ProfileSet`, `NewSyncDeviceAdded`, `SyncDeviceRequestAccepted`, `SyncDeviceRequestRejected`, `SyncDeviceProfileRefused`, `InitialSyncStarting`, `InitialSyncProgress`, `InitialSyncPreparing`, `InitialSyncComplete`.
- **Devices:** `DeviceOnline`, `DeviceOffline`, `DeviceAdded`, `DeviceRevoked`, `DeviceRenamed`, `DeviceLastSeen`, `EncryptedDeviceAdded`, `EncryptedDeviceRejected`, `EncryptedDeviceUnmanageable`, `EncryptedDeviceManageable`.
- **Contacts & Users:** `AddUserRequestRejected`, `UserAdded`, `SetUserState`, `UserNameUpdated`, `UserImageUpdated`, `UserOnline`, `UserOffline`.
- **Direct Messages:** `DisplayDirectMessage`, `DisplaySentDirectMessage`, `SetDMState`, `DMHistory`, `DMRetentionChanged`, `DMChatHistoryCleared`.
- **Groups:** `OpenNewGroupChat`, `SetGroupState`, `DisplayGroupMessage`, `DisplaySentGroupMessage`, `InviteUser`, `RemoveUser`, `RemovedFromGroup`, `GroupDeleted`, `RenameGroup`, `GroupRetentionChanged`, `GroupChatHistoryCleared`, `AdminPromoted`, `AdminDemoted`, `UserManagementRestricted`, `UserManagementUnrestricted`, `GroupEditsRestricted`, `GroupEditsUnrestricted`, `PostingRestricted`, `PostingUnrestricted`, `UserBlockedGroup`, `UserChangedGroupImage`, `GroupInviteRevoked`, `GroupInviteAccepted`, `GroupInviteRejected`, `RollbackGroup`.
- **Messages & Thread State:** `DeleteItem`, `MessageDelivered`, `MarkMessageUndeliverable`, `MessageSeen`, `ReceivedReadReceipt`, `ShowTypingIndicator`, `HideTypingIndicator`, `CatchUpMessages`, `SetDraft`, `ThreadHistoryPage`.
- **Settings, Security & Files:** `SetSettings`, `SetSecurityStatus`, `FileCompleted`, `FileDownloadProgress`.
- **Async Action Responses:** `ActionResult`, `RecoveryCodeCreated`, `AddUserString`, `SyncString`.

### 4.3 Outbound: Async Actions & `actionID`

Every mutating or network-bound `Engine` method is non-blocking and returns immediately. Methods that can fail or produce a response accept a caller-generated `actionID chat.ID` (pass `chat.NewID()` to track completion, or `chat.NilID` for fire-and-forget):

- When the action completes, the engine emits `ActionResult{ActionID, OK, ErrorCode, Error}`.
- Always branch on `ErrorCode` (never parse `Error` text) for localized UI errors:
  - `ErrorWrongPassword` → `security_error_wrong_password`
  - `ErrorPasswordRequired` → `security_error_password_required`
  - `ErrorKeystoreUnavailable` → `security_error_keystore_unavailable`
  - `ErrorKeystoreSecretMissing` → `security_error_keystore_missing`
  - `ErrorRollUnfinished` → `security_error_restart_first`
  - `ErrorInstallUnwrapped` → `security_recovery_unavailable`
  - `ErrorSyncRequestCancelled` → suppress error (user cancelled)
  - `ErrorFileTooBig` → `conv_image_too_large` / share-too-large message
  - `ErrorFileEmpty` → attachment unreadable error
- Actions with structured return payloads emit their dedicated event with the same `ActionID` **before** (or alongside) `ActionResult`:
  - `RequestAddUserString(actionID)` → `AddUserString{ActionID, Value}`
  - `RequestSyncString(actionID)` → `SyncString{ActionID, Value}`
  - `CreateRecoveryCode(password, actionID)` → `RecoveryCodeCreated{ActionID, Code}`
  - `SendDirectMessage(..., actionID)` → `DisplaySentDirectMessage` (carries `ActionID` so an optimistic pending bubble can be replaced cleanly)
  - `SendGroupMessage(..., actionID)` → `DisplaySentGroupMessage` (carries `ActionID`)
  - `LoadThreadHistory(threadID, isGroup, beforeTimestamp, beforeSavedAt, beforeID, limit)` → `ThreadHistoryPage` (async query; no `ActionResult`)

### 4.4 Synchronous Queries & File I/O

These `Engine` methods return directly without events:

- **Files:**
  - `FileDownloaded(fileID) bool`, `FileEmbedded(fileID) bool`, `FileWanted(fileID) bool`
  - `GetFileData(fileID) ([]byte, error)` — returns decrypted bytes for embedded files (avatars, images, small files ≤ `EmbeddedFileLimit`).
  - `GetFilePath(fileID) (string, error)` — returns the on-disk/platform location for non-embedded files (returns `ErrFileInBlobs` if stored encrypted in blobs).
  - `OpenFile(fileID) (chat.FileReader, error)` — returns a random-access `chat.FileReader` (`io.ReaderAt`, `io.Closer`, `Size() int64`; wrap in `io.NewSectionReader(r, 0, r.Size())` if you need an `io.ReadSeeker`) that streams decrypted blobs or on-disk files cleanly (ideal for video playback and saving large files).
  - `DownloadFileToDisk(fileID, destination)` / `CancelDownload(fileID)` — triggers/cancels chunked downloads of large files.
  - **Image safety & decoding:** Validate image dimensions before decoding untrusted bytes (`SA2-02` decompression-bomb protection) and ensure PNG, JPEG, GIF, and WebP all decode reliably even when optional OS image loaders are absent. When `FileCompleted` arrives, refresh any visible avatars (thread list, active conversation header without resetting the composer draft, group sender avatars, Contact Profile, Group Info, Settings) as well as message attachments.
- **Attachments when sending (`chat.OutgoingAttachment`):**
  - Provide `Name`, `Size`, either `Reader` or `Source` (platform file path / URI), optional `Image: &ImageInfo{Width, Height, BlurHash}` for images ≤ `EmbeddedFileLimit`, and `CopyIn: true` if the picked source cannot be relied on to remain readable later (e.g., cloud storage providers).
- **Status & Utilities:**
  - `CurrentUserID() chat.ID`, `NetworkOnline() bool`, `VersionString() string`
  - `CancelSyncRequest() bool` (cancellable until `SyncDeviceRequestAccepted`)
  - `WaitForSync(ctx) bool` (used by background polling jobs on mobile)

### 4.5 Engine Constants

| Constant | Value | Usage |
|---|---|---|
| `chat.MaximumNameLength` | `128` runes | Profile name, device name, group name, contact nickname |
| `chat.MaximumMessageCharacters` | `15000` runes | Message composer & drafts |
| `chat.MaximumNotesCharacters` | `15000` runes | Private contact notes |
| `chat.EmbeddedFileLimit` | `20 MiB` | Max size for avatars, inline images, and auto-downloaded files |
| `chat.DefaultThreadHistoryPageSize` | `200` items | Default page size for `LoadThreadHistory` and scroll-ahead prefetch threshold |
| `chat.MutedForever` | `-1` | Sentinel value for `MutedUntil` |
| `chat.OnlyAutoJoinGroupsWithNoNewUsers` | `0` | Auto-join setting: known members only |
| `chat.NeverAutoJoinGroups` | `1` | Auto-join setting: never |
| `chat.AlwaysAutoJoinGroups` | `2` | Auto-join setting: always |

---

## 5. Platform Responsibilities (`chat.Platform`)

Every UI constructs a `chat.Platform`:

1. **`ConfigDirectory`**: OS-standard per-user app data directory (e.g., XDG data/config dir on Linux, Application Support on macOS/iOS, LocalAppData on Windows, `filesDir` on Android).
2. **`Secrets` (`chat.SecretStore`, optional)**:
   - Backed by the OS keystore (macOS/iOS Keychain, Linux Secret Service/libsecret, Windows Credential Manager/DPAPI, Android Keystore).
   - **Critical contract:** `Get()` MUST return `chat.ErrSecretNotFound` **only** when the keystore answered and genuinely holds no secret for this install. Any transient failure (locked keyring, user cancelled prompt, service unavailable) MUST return a different error so the engine shows a retryable error instead of declaring the secret lost.
   - Pass `nil` only on platforms with no usable keystore.
3. **`Files` (`chat.FileStore`)**:
   - Standard desktops can use `chat.OSFileStore{}` (plain filesystem paths with `.part` temp files).
   - Sandboxed platforms (Android SAF `content://`, iOS security-scoped bookmarks) implement `Open`, `Create`, `Partial`, `Rename`, `Remove`, and `Release` so large files are streamed directly to/from user-picked destinations.
4. **Presence & Notification Suppression**:
   - Call `engine.SetForeground(true/false)` on app foreground/background transitions.
   - Call `engine.SetActiveThread(threadID)` (`chat.NilID` when no conversation is visible) and `engine.SetScrolledDown(threadID, atBottom)` so the engine suppresses notifications for the conversation you are actively reading.
   - Call `engine.CurrentDeviceActive()` periodically (e.g., every 30s while foregrounded and user is active) so your other linked devices suppress duplicate notifications while you are actively chatting here.
   - Call `engine.UserConnectionDesired(userID)` / `engine.GroupConnectionDesired(groupID)` when opening a conversation so the engine prioritizes peering with that thread.
   - Call `engine.SetNotificationIcon(threadID, pngBytes)` when avatars render if your OS notification system benefits from cached PNG icons.
5. **OS Integrations**:
   - **Notifications**: Render `PostNotification` and dismiss on `ClearNotification`. Clicking a notification deep-links to `OpenThread` (routing pending group invites to **Group Invite** and active threads to **Conversation**). Support inline reply and mark-read actions where the OS supports them.
   - **Camera / QR**: Optional. Where a camera exists, show a live viewfinder alongside the paste input; where unavailable or denied, the paste input remains first-class. Preserve a 1:1 square pixel aspect ratio (never stretch or squish a 16:9 webcam into a fixed 4:3 buffer, which breaks QR detection), capture at a QR-readable resolution (e.g., up to `1280×720` with `pixel-aspect-ratio=1/1`), and display the full uncropped frame inside a bounded aspect-preserving preview container.
   - **Desktop System Tray** *(Desktop)*: Optional close-to-tray behavior where left-clicking the tray icon opens and foregrounds Bounce, and right-clicking shows `Show Bounce` and `Quit` menu items (`tray_show`, `action_quit`). On platforms that resolve window/tray icons by theme name, prefer the installed theme icon (`bounce`) when present and fall back to the bundled `ui/assets/icon.png` otherwise. On Windows, bundle a multi-resolution `.ico` (16–256px) for the application executable, title bar/taskbar (`AppWindow.SetIcon`), and system tray (`Shell_NotifyIconW`).
   - **Mobile Background Sync** *(Mobile)*: Foreground service or scheduled periodic polling (automatically disabled when a local password is set, because background wakes cannot prompt for the password).

---

## 6. Canonical Screen & Flow Specification

Platform tags: **(All)** required everywhere, **(Desktop)** desktop platforms only, **(Mobile)** mobile platforms only, **(Platform-optional)** where OS supports the capability.

### 6.1 Startup, Locking & Recovery *(All)*
Implemented per Section 3: **Opening / Loading**, **Unlock**, **Recover**, **Recovered Confirmation**, **Dead End & Reset**, and **Open Failed (Retryable)**.

### 6.2 Onboarding & Initial Device Pairing *(All)*
Shown when `InitialState.Profile == nil`:

1. **Welcome**: Brand wordmark + **Create a new profile** and **Add to an existing profile**, plus a **Language** selector at the bottom listing every bundled language as `<flag emoji> <native name>` (defaulting to English).
2. **Create Profile**: Avatar picker (validates image decode & `EmbeddedFileLimit`), `Your name` (max `MaximumNameLength`), `Device name` (pre-filled with OS model/hostname), `Create profile` → `SetProfile` → enters Main Shell on `ProfileSet`.
3. **Link Existing Profile**:
   - **Step 1 — Name & Instructions**: Explains where to find the pairing code on the existing device (`My Devices → Link a device`), `Device name` input (saved locally and applied via `RenameDevice` once sync finishes), `Scan the code` / `Continue`.
   - **Step 2 — Scan or Paste Code**: Shared **Code Scanner / Paste** flow → `RequestToSync` once `NetworkOnline`.
   - **Step 3 — Sync Progress**:
     - **Threads stay hidden until `InitialSyncComplete`:** Because frames arrive across multiple split reference offers and catch-up stages, mid-sync state is transiently inconsistent (pending group invites, hidden DMs, unread counts, and sort order have not settled). Never transition to the Main Shell on `SyncDeviceRequestAccepted` when `References == true` (including across Activity recreation on mobile): immediately mark initial sync active on `SyncDeviceRequestAccepted{References: true}`, stay on the full-screen Sync Progress view until `InitialSyncComplete` fires, and only enter Main Shell immediately on `ProfileSet` or `SyncDeviceRequestAccepted{References: false}`. Apply the saved `Device name` via `RenameDevice` and refresh thread/contact/group lists upon completion.
     - **Uniform layout & phases:** Cancellable (`CancelSyncRequest`) *until* `SyncDeviceRequestAccepted` (hide the Cancel/Back action once accepted). Show the phase label on the left (`onboarding_sync_waiting_network` → `onboarding_sync_sending` → `onboarding_sync_waiting_response` → `onboarding_sync_importing` → `onboarding_sync_preparing`) with right-aligned `X.X% (N/M)` on the same row whenever `Total > 0` (resetting preparing state if a later split stage emits `InitialSyncProgress`), a full-width **progress bar** directly below (indeterminate during waiting/sending/starting/preparing; determinate `0–100%` without duplicate bar-overlay text once `Total > 0`), and `onboarding_keep_app_open` below the bar. Handle `SyncDeviceRequestRejected`, `SyncDeviceProfileRefused` (show reason), and dial failures (`ErrorSyncRequestCancelled` silently ignored) with `Try again`.

### 6.3 Main Shell & Thread List *(All)*
- **Adaptive layout**:
  - *(Desktop / wide)*: Single-window split view — Thread List sidebar on the left + active Conversation / Group Invite / empty placeholder (`threads_select_prompt`) on the right. Non-thread destinations and detail views (**Contacts**, **Add Contact**, **Contact Profile**, **New Group**, **Group Info**, **My Devices**, **Link Device**, **Settings**) take over the **full main view** below the top banners (hiding the thread list sidebar while preserving the split view's scroll position and active conversation/draft underneath). Keep all Bounce modals, alerts, pickers, and media viewers as in-window overlays rather than spawning secondary top-level windows. Maintain a **subview back-stack** when drilling between detail/utility pages (e.g., `Conversation → Group Info → Contact Profile → Back` returns to `Group Info` before returning to the conversation): unwind cycles when revisiting a subview already on the stack, skip stale/deleted/revoked destinations on Back, and clear the stack when explicitly jumping out to a conversation (such as `Message` on Contact Profile). Omit the `"Chats"` header title and the `+` **New Chat** quick picker on desktop; instead, pin a single **bottom bar** below the scrollable thread list containing the Bounce app icon (`icon.png`, button-icon size ~24px) on the far left and borderless **search** + upward-opening **menu** buttons on the far right. Clicking the search button (or `Ctrl+F`) hides the Bounce icon and expands the search box across the left space; clicking anywhere inside the search box (including its clear `✕` icon) focuses it; losing focus collapses back to the Bounce icon when the search box is empty (and keeps the search box visible while non-empty); `Escape` clears and collapses; clicking the search button while open and empty toggles it closed. For focus behavior on desktop, opening or switching to a conversation (clicking a thread row, starting a new DM/group, or returning from a subview) automatically focuses the message composer once the thread is visible (placing the caret at the end of any restored draft, whenever the composer is enabled and no modal overlay is open); keep native desktop focus retention on the conversation composer (clicking dead space never steals typing focus), while clicking non-interactive dead space blurs the sidebar search box (collapsing it if empty) and blurs text inputs on settings/detail subviews.
  - *(Mobile / narrow)*: Single-pane navigation stack — Thread List at root, overflow menu for top-level destinations, `+` FAB for **New Chat**.
- **Top-level destinations** (exact 5 across all platforms):
  1. **Add Contact** *(disabled when `DeviceRevoked`; if currently open when revocation arrives, automatically return to the Thread List)*
  2. **Contacts**
  3. **New Group**
  4. **My Devices** *(disabled when `DeviceRevoked`; if currently open when revocation arrives, automatically return to the Thread List)*
  5. **Settings** *(includes **Profile** at top and **About** at bottom)*
- **Status Banners**:
  - **Placement:** In wide / split-pane layouts, banners sit at the very top spanning the **full width of the application** above both the thread list and the active conversation. In narrow / single-pane layouts, banners sit above the **thread list only** (never covering the active conversation).
  - **Device Revoked** (`threads_device_revoked`, error styling, supersedes network banner).
  - **Connecting** (`threads_connecting`, initial startup) / **Offline** (`threads_offline`, after dropping offline).
  - **Initial Sync Progress** *(fallback if app is fully restarted mid-sync after `Profile` was persisted)*: Render the phase label (`threads_syncing`, or `onboarding_sync_preparing` while preparing) on the left, right-aligned `X.X% (N/M)` when `Total > 0`, and a full-width progress bar directly below (indeterminate while starting/preparing, determinate when `Total > 0`).
  - **Recovery Code Banner** *(Desktop only — never on mobile)*: Dismissible banner shown when `(KeystoreUsed || PasswordSet) && RecoveryCodeCreatedAt == 0 && len(contacts) > 1 && !dismissed`, using `recovery_banner_password` or `recovery_banner_keystore` with `Create recovery code`.
- **Thread List**:
  - Search filtering threads by name (collapsible bottom-bar search entry replacing the Bounce icon on desktop, persistent search box on mobile); distinct empty states for "no chats yet" (`threads_empty_title` / `threads_empty_body`) and "no results" (`threads_no_results`).
  - **Selected row styling *(Desktop)*:** Highlight the active thread row with a subtle neutral tint (e.g., ~9% foreground alpha) keeping normal readable text contrast rather than a heavy saturated accent fill.
  - **Visibility & Hide Chat**: A DM (including Note to Self) appears in the Thread List **if and only if** `User.State.Open == true` — never keep a hidden DM visible merely because it has cached history. Run `SetOpenDM` calls on an app-level scope so navigating away immediately after Hide/Open never cancels the engine call. Reopen a hidden DM (`SetOpenDM(userID, true)`) when new live messages, retention changes, history clears, or non-empty **non-initial-sync** (`!CatchUpMessages.InitialSync`) catch-up messages arrive for it (never reopen hidden DMs during `InitialSync`, as the engine is still importing authoritative open/closed state).
  - **Sorting, Timestamps & Scroll-to-Top**: Derive each row's displayed/activity timestamp from the **newest item in its timeline**. When a thread has zero items, fall back to the deterministic introduction/creation timestamp (`User.IntroductionTime` for DMs/Note to Self, `max(Group.AcceptedAt, Group.InvitedAt, Group.CreatedAt)` for groups), and only fall back to `LastActivity` if those are `0` — `LastActivity` is a local peering heuristic initialized to `now` when rows are first inserted during pairing/sync. Rows sort descending by `max(rowTimestamp, hasDraft ? LastOpened : 0)`. Apply `InitialState` atomically before rendering the Thread List (never emit an intermediate list sorted by fallback timestamps before initial messages are installed, which causes keyed lists to anchor mid-list on startup). On single-pane/mobile navigation, sending a message **or** typing a non-blank draft latches a scroll-to-top for that `threadId` so returning to the Thread List pins index `0` once that thread lands at the top (avoiding list key-anchoring drift); opening a thread and backing out without sending or leaving a draft preserves the previous scroll position.
  - Each row shows:
    - Avatar + **online presence dot** for regular DMs; **no dot** for groups; for **Note to Self**, render a dedicated circular solid `#3685E3` (`RGB(54, 133, 227)`) badge with a centered white pencil icon (never the user's profile photo, initials, HSV ID color, online dot, or an overhanging emoji badge).
    - Display title + muted icon when muted. For **Note to Self**, always use the localized `contacts_note_to_self` (`"Note to self"`) as the thread title everywhere (Thread List, Conversation header, long-press/action sheets, Contacts, share targets, and OS conversation shortcuts — never the user's own profile name, while matching both `contacts_note_to_self` and the profile name in search).
    - Preview priority: live typing indicator > `"Draft: ..."` (`thread_draft_prefix`) > latest system event > latest message preview (or pending invite summary).
    - Relative timestamp (`time_now`, `time_minutes_short`, `time_hours_short`, weekday/date) + unread badge (`thread_unread_overflow` = `999+`, counting **only** unread incoming chat messages — never system status updates, which do not receive read receipts across clients — computed as `loadedUnread + unloadedUnread`, where `unloadedUnread = max(0, ThreadHistoryState.UnreadCount - loadedUnread)`, decremented as older unread items page in, and zeroed when `HasMore == false`, on mark-all-read, or on history clear) or outgoing delivery status icon.
  - Row context / long-press actions:
    - Regular DM: `Mute`/`Unmute`, `Clear history`, `Hide chat` (plus `Block`/`Unblock` on desktop; on **mobile**, omit `Block user` from the long-press menu — blocking stays in Contact Profile's Danger Zone so it isn't triggered casually, showing `Unblock` only if already blocked).
    - **Note to Self**: `Clear history`, `Hide chat` *(NO Mute, NO Block)*.
    - Active Group: `Mute`/`Unmute`, `Clear history`, `Leave group` (plus `Block group` on desktop; on **mobile**, omit `Block group` from the long-press menu — blocking stays in Group Info's Danger Zone).
    - Pending Group Invite: a group is a pending invite **if and only if** `Group.InvitedAt != 0 && Group.AcceptedAt == 0` (never test `AcceptedAt == 0` alone, since groups you created or synced without an invite frame have both fields set to `0`). Tapping opens the dedicated **Group Invite** screen (no inline Accept/Decline buttons in the thread list).
- **New Chat Picker *(Mobile only)*** (`+` FAB): Quick launcher with `Add contact`, `New group`, and scrollable non-blocked contacts list. (Not used on desktop.)

### 6.4 Conversations, Group Invites & Media *(All)*

#### Conversation Screen (DM, Group, Note to Self)
- **Header**:
  - Ellipsize long thread titles to the available width; render the three-dots overflow menu button **borderless/flat** (no framed button border); update header title, avatar, presence/member-count subtitle, and mute state live when engine events arrive without resetting the composer draft.
  - Regular DM: Clickable avatar + title + `Connected`/`Offline` subtitle → **Contact Profile**; overflow menu in exact order: **`View info`**, **`Mute`/`Unmute`**, **`Clear history`**.
  - Group: Clickable avatar + title + `N members` (`conv_member_count`) → **Group Info**; overflow menu in exact order: **`View info`**, **`Mute`/`Unmute`**, **`Clear history`**.
  - **Note to Self** *(special-cased)*: Title is always the localized `contacts_note_to_self` (`"Note to self"`, never the user's profile name), dedicated `#3685E3` circular avatar with centered white pencil icon (no user photo/initials), **no subtitle**, header **not clickable**, **no `View info`**, **no `Mute`**, **no `Block`**; overflow menu provides **`Disappearing messages`** (retention picker dialog), **`Clear history`**, and **`Hide chat`** (`confirm_hide_note_to_self_body`).
- **Message History & Bubbles** *(all items below are required baseline for every new UI)*:
  - Empty state (`conv_empty_title` / `conv_empty_subtitle`).
  - **Date separator pills & bubble timestamps:** Render day-boundary separator pills (`conv_today`, `conv_yesterday`, weekday, full date) **and** encode the date directly on older bubble timestamps (matching Fyne's calendar-day buckets, clamped against out-of-range timestamps): `time_now` (`"now"`) when `< 60s` old, bare clock (`3:04 PM`) on the same local calendar day, `<ShortWeekday> <clock>` (`Mon 4:04 PM`) within 7 calendar days in either direction, `<ShortMonth Day>, <clock>` (`Mar 2, 3:04 PM`) within the same calendar year, and `<ShortMonth Day, Year> <clock>` (`Mar 10, 2025 3:04 PM`) in other years. On desktop, attach a full date+time hover tooltip (`Mar 10, 2025 3:04 PM`) to the bubble timestamp, and tick visible timestamps every 60 seconds so `"now"` rolls over to clock time and midnight rollovers stay accurate without shifting scroll.
  - **System rows** for all 20 engine update events using the whole-sentence `conv_sys_*` strings (never concatenate subject + predicate).
  - **Virtualized timeline & scalability:** Chat histories can grow very long (tens of thousands of messages). Always render the message timeline (and thread list) with the platform's native virtualized list (`GtkListView` + lazy `GListModel`, Jetpack Compose `LazyColumn`, `NSTableView` / `List`, WinUI `ListView`) backed by lightweight data models and true container recycling (e.g., WinUI `ContainerContentChanging` clearing child visuals and asset subscriptions when `InRecycleQueue == true` — never populate `ItemsSource` with pre-built `UIElement` instances, which defeats recycling) so only rows near the viewport are instantiated, decoded (avatars, thumbnails, BlurHash), and measured, and recycled/unbound rows release image buffers immediately. Do **not** pre-measure all bubble heights or keep an on-disk height cache (legacy Fyne's `messageStore.cache` is unnecessary and leaks plaintext metadata). Diff timeline state using lightweight in-memory stamps (no per-row SQLite/disk reads during diffing) so new messages emit an O(1) tail append, older pages prepend incrementally, and delivery/read/progress/decoded-media updates rebind only the affected realized container(s) **in place** without clearing or rebuilding the collection. Keep scroll-to-bottom pinned cleanly as variable-height rows refine their measurements on open or jump-to-bottom (including while background page-1 prefetch runs), without overriding manual scroll-up.
  - **Windowed history & scroll-ahead paging:** `InitialState` and `DMHistory` deliver only the newest window per thread (tiered by thread rank: top 30 active within 30 days get 100 messages, ranks 31–100 or older get 15, ranks 101+ get 1 preview item) along with `ThreadStates`. Track per-thread `hasMore`, `nextCursor` (stored directly from `ThreadHistoryState.NextCursor` and updated from each `ThreadHistoryPage.NextCursor` — never derived from `timeline[0]`, so same-second status updates or out-of-order delayed catch-up messages cannot corrupt paging), `loadingOlder` (single in-flight request guard), and `unloadedUnread`. Sort timeline items by `(Timestamp, SavedAt, ID)` (with `SavedAt = 0` for status updates) to match SQLite cursor tie-breaking, and during `InitialState` ignore `UpdateUser*` rows older than a windowed (`HasMore == true`) thread's oldest loaded item so they arrive naturally on their matching older page. Trigger `LoadThreadHistory` with `limit = chat.DefaultThreadHistoryPageSize` (`200`) using the stored `nextCursor`:
    - **On thread open:** immediately prefetch page 1 in the background when `hasMore && loadedCount < 100` (so older 15-message threads fill out transparently before the user even scrolls).
    - **On scroll-up:** proactively prefetch the next page above as soon as the top visible row enters within `chat.DefaultThreadHistoryPageSize` (`200`) rows of the oldest loaded item ("load the page above while scrolling through the page below").
    - **Zero-jump head prepend:** when `ThreadHistoryPage` arrives, prepend the older rows without shifting the user's visible scroll anchor (e.g., `g_list_model_items_changed(model, 0, 0, added)` in GTK4, tail-append on a `reverseLayout = true` `LazyColumn` on Android, or shifting scroll offset by exact prepended height).
  - **Merged message runs** *(matching Android's rules)*:
    - Consecutive messages from the same author within **5 minutes (`300s`)** on the **same local calendar day** merge into a run (`firstInRun = !mergedWithPrev`, `lastInRun = !mergedWithNext`). System rows, author changes, >5-minute gaps, and calendar-day changes break runs. Compute merge flags strictly from immediate neighbors (`i-1`, `i+1` — O(1) per row).
    - **Collapsed metadata:** Timestamp, disappearing timer icon, and outgoing delivery/read ticks appear **only on the last bubble of a run** (`lastInRun`).
    - **Group sender name & avatar:** Sender name appears only on `firstInRun`, styled **bold** in the sender's deterministic user color. Sender avatar appears only on `lastInRun`, **bottom-aligned** with the bottom of the bubble, with tight padding around the avatar (~6–8px from the left edge, ~6px between avatar and bubble) and a same-width spacer on earlier bubbles in the run so all bubbles stay flush. Resolve group sender avatars from `Profile`, `Users`, and `group.Users` (for non-contact group members).
    - **Canonical per-ID user color *(exact parity across all clients)*:** Derive default avatar colors and incoming group sender-name colors from the 16-byte `chat.ID` using HSV: `H = float(BigEndianUint16(id[0:2]) % 360)`, `S = float(id[3]%10 + 65) / 100.0`, `V = 0.8`, converted to 8-bit RGB via standard HSV-to-RGB (`uint8((c' + m) * 255)`). Reference implementations: `ui/fyneui/default_image.go` (`idToColor`), `ui/android/` (`uuidColor`), `ui/gtk/media.go` (`avatarColorRGB`).
    - **Spacing & corners:** Tight vertical gap between merged bubbles (~2px total vs ~12px between separate runs) and tightened joined-side corner radii (~4px on joined edges vs ~16–18px outer, mirrored in RTL).
  - **Bubble width & opposite-side padding:** Reserve generous margin on the opposite side of every bubble (left margin for outgoing bubbles, right margin for incoming bubbles, mirrored in RTL) so incoming vs outgoing alignment stays unambiguous even when the window is shrunk narrow. Constrain bubbles containing image attachments to a narrower max width (~half the text-bubble width cap).
  - **Disappearing timer & delivery status icons:** Use Bounce's bundled `ui/assets/icons/chat_bubble/{black,white}/` icons (`pending`, `synced`, `delivered`, `read`, `error`, `disappears`), choosing the `black` or `white` asset variant according to the resolved light/dark surface luminance of the active theme.
  - **5 outgoing delivery states**: `OnDevice`, `SyncedToMyDevices`, `DeliveredToOthers`, `ReadByOthers`, `Undeliverable`. Show an optimistic pending bubble if a send takes >300ms, matched by `ActionID` when `DisplaySent*` arrives. Show the disappearing timer icon whenever `ExpiresAt != 0`.
  - **Clickable links & long messages**: Linkify both explicit `http://`/`https://` URLs (including IPs, `localhost`, queries/fragments, `//` in paths) and known-TLD bare domains (common gTLDs + ISO ccTLDs + `.onion` + `xn--`, excluding `.zip`/`.mov` filename extensions; defaulting bare `href`s to `https://`). Strictly enforce `http`/`https` only (`SA2-49`), reject emails / disallowed schemes / invalid ports / mid-word matches, and strip trailing sentence punctuation while preserving balanced `()`, `[]`, and `{}` (keeping Wikipedia URLs ending in `)` clickable even when wrapped in outer parentheses). Truncate long messages with **Read more** → **Expanded Message** dialog (`Copy`, `Close`).
  - **Bubble context / long-press menu**: `Copy text` (`conv_copy_text`), `Save attachment` / `Save attachments` (`conv_save_attachment` / `conv_save_attachments`).
  - **Images**: Render single images at their **actual aspect ratio** unless extreme (wider than `3:1` or taller than `1:3`), in which case **center-crop to a square**; use a 2-column grid for multi-image bubbles, BlurHash placeholder while loading, tap → **Image Viewer**.
  - **Videos**: Once downloaded, render directly as a clickable rounded thumbnail (extracted asynchronously from `OpenFile` without writing plaintext temp files, auto-rotated, sized with the same aspect-ratio/extreme-crop rules as single images, with a dark placeholder while decoding) overlaid with a centered circular Play icon — tap → **Video Player**. Omit the inline `Save` button from downloaded video bubbles (`Save video` lives in the Video Player and bubble context menu). Undownloaded videos use the standard file download/progress card until complete.
  - **Files**: Embedded files (`FileEmbedded`) auto-download (`conv_receiving` while in-flight, Save when ready); large files show `Download` (prompts save destination → `DownloadFileToDisk`), progress bar, and `Cancel` (`CancelDownload`).
  - **Group sender avatar**: Tap → **Group Member Quick Card** (avatar → Image Viewer if real photo, display name, `Message`, `View details` → Contact Profile).
  - **Jump-to-bottom button & auto-scroll on send**:
    - Use Bounce's bundled `ui/assets/icons/thread/jump_to_bottom.png` asset icon rendered **flat and borderless with a transparent background** (the PNG already has its own circular background — do not wrap it in a secondary OS circular/tinted button plate), with an unread count badge anchored at the corner when unread items sit below.
    - Show the button only once scrolled up by **more than one full viewport height** (the height of the message list container).
    - *(Desktop)*: Forward scroll-wheel / pointer scroll events over the floating jump-to-bottom button to the underlying message list so hovering over the button never pauses scrolling.
    - Sending a message while scrolled up must **automatically jump to the bottom** and remain cleanly pinned there as the newly appended row is measured (no jumping back up a message or single-frame flashes).
  - Mark visible unread items read (`MarkAsRead`) as they appear while foregrounded.
- **Composer**:
  - Live typing indicator above composer (`conv_typing_one`, `conv_typing_two`, `conv_typing_many`).
  - Disabled replacement banner when: removed from group (`conv_composer_removed`), posting restricted to admins (`conv_composer_restricted`), blocked contact (`conv_composer_blocked`), or pending invite (`conv_composer_invite_pending`).
  - Pending attachment strip with thumbnails/chips and remove buttons.
  - **Character counter** (`conv_character_count`) shown when approaching `MaximumMessageCharacters`.
  - **Input, attach & send**:
    - *(Desktop)*: Multi-line text input with debounced `UpdateDraft` starting at **1 line** high (always visibly framed even when empty or unfocused — never collapsing), growing smoothly up to **5 lines** before scrolling internally. **No Send button** on desktop (`Enter` sends, `Shift+Enter` inserts a newline). Place a **`+` attach button** to the **right** of the input that **directly opens a multi-file OS file picker** (no separate Photos vs File submenu; classify picked files as images vs generic attachments automatically).
    - *(Mobile)*: Multi-line text input with debounced `UpdateDraft`, attach menu (`Photos`, `File`), and an explicit Send button.
- **Group Removal, Deletion & Rollback *(All — uniform behavior)***:
  - `RemovedFromGroup`: Close Conversation and Group Info if open; remove thread; if `actor != self` (and not during initial sync), notify user (`group_removed_title` + `group_removed_body` or `group_invite_removed_body`).
  - `GroupDeleted`: Close Conversation and Group Info if open; remove thread; if `actor != self` (and not during initial sync), notify user (`group_deleted_title` + `group_deleted_body`).
  - `RollbackGroup`: Silently close Conversation and Group Info if open and remove thread.

#### Group Invite Screen *(All)*
Dedicated screen opened by tapping a pending group invite in the Thread List (or tapping a group invite notification):
- Shows inviter attribution (`group_invite_by` / `group_invite_generic`), group avatar and name.
- **`Join`** (`AcceptInvite`) and **`Reject`** buttons.
- Clicking **`Reject`** opens a confirmation dialog (`group_invite_reject_title` / `group_invite_reject_body`) containing a **`Permanently block group`** checkbox (`group_invite_block_permanently`): calls `BlockGroup` if checked, `RejectInvite` otherwise.
- **Scrollable lists of Current members** (with `Admin` badges) and **Pending invites** (applying the `> 7` user scrollable-box + search-filter rule from Section 6.6).
- Automatically transitions into the live Group Conversation when `SetGroupState` marks the invite accepted, or pops back if rejected/revoked.

#### Media & Message Overlays *(All)*
- **Expanded Message**: Vertically scrollable full text with links, ellipsized sender name, full timestamp, `Copy`, `Close`. Must horizontally clamp to the dialog/window width and word/character-wrap (`WORD_CHAR`) even 15,000-character unbroken strings (no horizontal overflow or horizontal scrollbar).
- **Image Viewer**: Full-screen viewer shared by thread images and contact profile photos, with BlurHash fallback, prev/next navigation (`conv_photo_count`), pinch/double-tap zoom and pan clamped to the decoded image's aspect ratio (even when pre-recorded dimensions are zero, as on avatars), `Save` (detecting `.png`/`.jpg`/`.webp`/`.gif` from file headers when no filename is recorded), and `Close`.
- **Video Player**: Playback via `OpenFile` / `GetFilePath` (no plaintext temp files), transport controls, filename, `Save video`, `Close`, and unsupported-codec fallback (`video_playback_failed` / `video_playback_failed_detail`). Clicking/tapping anywhere on the video surface outside the transport controls toggles pause/resume (`Space` on desktop), and a **Fullscreen** toggle (`video_fullscreen` / `video_exit_fullscreen`, `F`/`F11` on desktop) expands the player edge-to-edge with an auto-hiding top overlay bar (`Escape` exits fullscreen first before closing the player).
- **Group Member Quick Card**: Avatar, display name, `Message`, `View details`.

### 6.5 Contacts & Contact Profile *(All)*

- **Contacts (Address Book)**:
  - Search box matching both nickname (`Alias`) and self-chosen `Name` + `Add contact` action (disabled when revoked).
  - Pinned **Note to self** row at top (`contacts_note_to_self`, dedicated `#3685E3` circular white-pencil avatar, no online dot, no info button).
  - Alphabetically grouped (`A–Z`, `#`) contact rows: avatar + online dot, display name (with self-chosen name subtitle if aliased), muted icon, tap row → opens DM, info button → **Contact Profile**.
  - Dedicated dimmed **Blocked** section at the bottom with `Blocked` badge so blocked contacts remain reachable to unblock.
  - Empty states (`contacts_empty_title` / `contacts_empty_body`, `contacts_no_results`).
- **Add Contact**:
  - Two tabs in a **horizontally centered** tab switcher above the centered content column: **My code** (`RequestAddUserString` → QR code + copyable text + `add_contact_both_online`) and **Scan** (embeds the live camera QR viewfinder / permission prompt + paste-a-code input directly on the tab — no intermediate "Open camera" button — calling `RequestToAddUser` after online, with inline sending/waiting/rejected states).
  - **On `UserAdded`**: If currently on Add Contact, navigate straight to the new DM. If the user has navigated away (and not during initial sync), show a dialog/toast (`add_contact_added_title` / `add_contact_added`).
- **Contact Profile** *(unreachable for Note to Self)*:
  - Header: Large hero avatar (`~180px` on desktop; tap → Image Viewer if real photo) with an online presence dot anchored along the lower-right rim of the circle (radius capped at `<= 12px` so large avatars do not draw an oversized dot), ellipsized display name expanding to available width without pushing container width wide, provenance subtitle **only when a local nickname is set** (`contact_header_alias_for`; omit `contact_header_self_named` when unaliased), Connected/Offline status, blocked banner if blocked, `Message` button, inline-editable **Nickname** with icon **Save** (left, checkmark) / **Cancel** (right, cross) buttons.
  - **Private Notes**: Multi-line horizontally clamped text field (`SetUserNotes`) with word/character wrapping (no horizontal scroll), paired with a checkmark icon save button aligned underneath on the right that is enabled only when there are unsaved changes, plus a 2-second auto-save debounce that commits the edit and disables the button until changed again.
  - **Disappearing Messages**: Retention picker (`Off`, `1 hour`, `1 day`, `1 week`, `4 weeks`, plus any custom duration formatted with `retention_*` plurals).
  - **Notifications**: Unified Mute/Unmute row (shared with Group Info): when unmuted, tapping opens the duration picker (`5 minutes`, `1 hour`, `1 day`, `1 week`, `Until I turn it back on`); when muted, shows `Unmute` with `Muted until <time>. Tap to unmute.` (`mute_until_tap_to_unmute`, or `mute_forever_tap_to_unmute` if indefinite) and tapping immediately unmutes.
  - **Privacy**: Per-DM 3-state overrides (`override_default`, `override_on`, `override_off`) for Read Receipts and Typing Indicators.
  - **Groups in Common**: Tappable group list (opens Group Info) or `contact_groups_none`.
  - **Advanced (collapsible)**: Labeled raw **User ID** (`<contact_user_id>:` non-selectable prefix ahead of the selectable ID, with **Copy** copying only the raw ID) and **Added date** (`contact_introduced_on`).
  - **Danger Zone**: `Hide chat` / `Show chat in list`, `Clear history` (confirm), `Block contact` (confirm) / `Unblock contact` (confirm).

### 6.6 Groups *(All)*

- **Searchable User Lists (`> 7` users rule) *(All)***:
  - Anywhere a list of users is displayed outside the full-height **Contacts** screen (Group Info members & pending invites, Group Invite members & pending invites, Invite People picker, New Group selected & available contact lists), once the list contains **more than 7 users**, place it in a bounded vertically scrollable box with a live **search filter** (`threads_search`) directly above it. Ellipsize long user names in every row so names never widen the container.
- **New Group**:
  - Large circular hero avatar (`~180px` on desktop) initialized with the `NilID` canonical color (`avatarColorRGB(chat.NilID)`) and blank text: as the user types the group name, the circle live-updates with the uppercased first non-whitespace character (or previews any picked photo). Make the avatar itself clickable to pick an image, with a circular pencil edit badge anchored at its lower-right rim (no separate Add/Change Photo button below it).
  - `Group name`, **`+` / `-` member picker** (no checkboxes):
    - **Selected members list** rendered **above** the search box (replacing/extending the `new_group_selected` counter): each selected contact shows a **`-`** button on the right to remove them.
    - **Available contacts list** (non-blocked, not yet selected) below: each contact row shows a **`+`** button on the right to add them to the selected list above (both lists follow the `> 7` scrollable-box + search-filter rule, and ellipsize long names).
  - `Advanced` section seeded from global settings (retention picker including `1 hour`, plus 3 admin-restriction toggles), `Create` → opens Group Conversation on `OpenNewGroupChat`.
- **Group Info**:
  - Auto-closes cleanly if the group is deleted, removed, left, or rolled back.
  - Header: Large hero avatar (`~180px` on desktop; when `canEdit`, directly clickable to pick an image with the lower-right circular pencil edit badge and no separate Change Photo button; when `!canEdit`, plain non-editable avatar with no badge), inline-editable group name (if `canEdit`), member count (`conv_member_count`), creation attribution (`group_info_created_by_on` / `group_info_created_by` / `group_info_created_on`), restriction notice if `!canEdit`.
  - **Notifications** (same Mute/Unmute row as Contact Profile: opens duration picker when unmuted; shows muted-until timestamp + tap-to-unmute hint and immediately unmutes when tapped while muted), **Disappearing Messages** (`Off`, `1 hour`, `1 day`, `1 week`, `4 weeks`, + custom; enabled if `canEdit`), **Privacy** (per-group 3-state Read Receipts & Typing Indicators overrides).
  - **Members**:
    - Place the `Invite people` / `Add members` button (if `canManageUsers`) opposite the `Members` section heading on the same horizontal row. Show a **one-time Group History-Sharing Warning** dialog (`group_info_history_warning_title` / `group_info_history_warning_body` with `Don't show again` and `Continue`, persisted in local UI prefs) before opening the Invite People picker.
    - Sorted admins-first, then alphabetically (`Admin` badge, `You` label for self). Resolve the local user's own display name/avatar from `Profile` (not only the contacts map, which may not include `self` when a group is newly created).
    - Tap row → Contact Profile (except self).
    - Inline per-member `⋮` / context menu (only shown when actions apply): `Promote to admin` (admins, or any member when 0 admins remain), `Remove admin` (admins only), `Remove from group` (`canManageUsers && !isSelf` → confirm).
  - **Pending Invites** (when non-empty): Invitee rows with `Revoke` (`canManageUsers` → confirm).
  - **Permissions**: 3 restriction toggles (admins only).
  - **Advanced (collapsible)**: Labeled raw **Group ID** (`<group_info_group_id>:` non-selectable prefix ahead of the selectable ID, with **Copy** copying only the raw ID).
  - **Danger Zone**: `Clear history` (if `canEdit` → confirm), `Block group` (confirm), `Leave group` (confirm), `Delete group for everyone` (admins only → confirm).

### 6.7 My Devices & Encrypted Devices *(All)*

- **My Devices**:
  - Disabled when local device is revoked.
  - `Link a device` action → **Link a Device**.
  - Sorted list (local device first, then online, then most recent `LastSeen`): status dot (local/online/offline), device name (fallback address), encrypted badge/icon if `device.Encrypted`, subtitle (`devices_this_device`, `devices_online`, `devices_never_seen`, `devices_last_seen`).
  - Tap device → **Edit Device** dialog: inline-editable `Device name` with icon **Save** (left, checkmark) / **Cancel** (right, cross) buttons, read-only `Address`, `Last seen` & `Created` dates, and (for non-local devices) `Revoke` → **Confirm Revoke**.
- **Link a Device**:
  - Two tabs in a **horizontally centered** tab switcher above the centered content column: **Standard** (`RequestSyncString` → QR + copyable code + `NewSyncDeviceAdded` confirmation) and **Encrypted** (`devices_encrypted_explainer` + embedded live camera QR viewfinder / paste-a-code input directly on the tab — no intermediate "Open camera" button — calling `RequestToManageEncryptedDevice` → `EncryptedDeviceAdded` / `EncryptedDeviceRejected`).
- **Unmanageable Encrypted Device Warning *(All)***:
  - Shown globally on `EncryptedDeviceUnmanageable(ID)` (deduplicated per device ID): modal (`devices_unmanageable_title` / `devices_unmanageable_body`) with `Remove device` (`RevokeDevice`) and `Keep device`.
  - Auto-dismissed if `EncryptedDeviceManageable(ID)` arrives.

### 6.8 Settings *(All)*

All controls write immediately. Separate sections with consistent horizontal dividers (matching Contact Profile and Group Info). Sections in order:

1. **Profile edit section** *(top of screen, no section heading)*: Large clickable hero avatar (`~180px` on desktop) with a lower-right circular pencil edit badge to pick a profile photo (`UpdateProfileImage`; no separate Change Photo button) + inline-editable display name (`UpdateProfileName`).
2. **Disappearing Messages**: Default retention pickers (`Off`, `1 hour`, `1 day`, `1 week`, `4 weeks`) for **New direct messages** and **New groups**.
3. **Privacy**: `Send read receipts`, `Send typing indicators`, `Accept group invites automatically` (`OnlyAutoJoinGroupsWithNoNewUsers`, `NeverAutoJoinGroups`, `AlwaysAutoJoinGroups`).
4. **New Group Defaults**: 3 restriction toggles.
5. **Security**:
   - Protection status (`security_status_*`) + explanation (`security_help_unprotected` whenever `!KeystoreUsed && !PasswordSet`; otherwise `security_help_desktop` on desktop or `security_help_mobile` on mobile).
   - `Set password` / `Change password` → **Set Password** dialog → **Password Set** dialog (offers immediate recovery code creation if none exists).
   - `Remove password` (when password set) → **Remove Password** dialog.
   - Recovery code status (`security_recovery_none` / `security_recovery_created` / `security_recovery_unavailable`) + `Create recovery code` / `Create new recovery code` → **Create Recovery Code** dialog → non-dismissible **Your Recovery Code** one-time dialog (monospace grouped display, selectable for manual copy but with initial focus moved off the code label and selection cleared on open so the code is not pre-selected, sensitive clipboard copy, `I have written it down`).
6. **Appearance**:
   - 3-way **Theme** picker (`Follow system`, `Light`, `Dark` — `settings_theme_system`, `settings_theme_light`, `settings_theme_dark`).
   - **Language** picker (`settings_language`) listing every bundled translation as `<flag emoji> <native name>` (derived from `locale_flag` and `locale_name` in each locale JSON; stored locally per device, defaulting to English `"en"`).
7. **Platform Settings** *(Platform-optional)*:
   - *(Desktop)*: System tray toggle (`settings_system_tray`, applies immediately — no restart required).
   - *(Mobile)*: Background sync toggle & interval picker (disabled when password is set).
8. **About**: `engine.VersionString()` (which already includes the release version and VCS build revision; pair with the platform app version when packaged separately).

---

## 7. Shared Internationalization (`ui/i18n/`)

All user-visible strings live in a single source of truth:

- **Source catalog:** `ui/i18n/locales/en.json` plus 30 bundled `<lang>.json` translations (31 locales total, covering Western/Central/Eastern European, East/South/Southeast Asian, Irish 5-form plurals, and RTL locales `ar`, `fa`, `he`)
- **Generator:** `ui/i18n/gen.go` invoked via `go generate ./ui/i18n`
- **Current outputs:**
  - `ui/i18n/catalog_gen.go` — typed Go accessors (`i18n.GroupInviteBy(name)`) and `AvailableLocales` registry for Go UIs
  - `ui/android/app/src/main/res/values*/strings.xml` — Android string, `<plurals>`, and `available_locale_*` resources (note: maps legacy Android resource qualifiers `he` → `values-iw`, `id` → `values-in`, `yi` → `values-ji` so lookups work across all Android versions)
  - `ui/windows/Bounce/I18n/Strings.g.cs` — typed C# accessors, full CLDR plural rules, `AvailableLocales` registry, and single-pass `{arg}` substitution for WinUI 3 (enabling instant in-app switching across all 31 locales without MSIX `Resources.resw` packaging)
- **RTL, flags & in-app locale switching:** When the user picks a language in-app, update both the active string catalog and the UI layout direction (RTL for `ar`, `fa`, `he`) rather than relying solely on the OS locale. Note that Windows' `Segoe UI Emoji` font intentionally omits Regional Indicator country flag glyphs (rendering two-letter codes instead), so the Windows UI bundles MIT-licensed flag PNGs (`ui/windows/Bounce/Assets/Flags/`) keyed by ISO country code derived from `locale_flag` — follow the same pattern on any platform whose system emoji font lacks country flags.
- **Drift verification:** `go test ./ui/i18n/...` validates JSON syntax, argument/placeholder matching, per-locale CLDR plural forms, and asserts that `catalog_gen.go`, every locale's generated Android `strings.xml`, and `ui/windows/Bounce/I18n/Strings.g.cs` are up to date.

### Catalog Entry Format

```json
{
  "group_removed_body": {
    "comment": "Dialog body when someone removes you from a group.",
    "args": ["actor:string", "group:string"],
    "text": "{actor} removed you from {group}."
  },
  "conv_member_count": {
    "comment": "Subtitle in a group header and Group Info showing member count.",
    "args": ["count:int"],
    "one": "{count} member",
    "other": "{count} members"
  }
}
```

- Keys are `snake_case`, grouped by screen/feature prefix.
- Every entry has a `comment` giving translators context (translation files only need to provide translated text/plural forms; `args` and `comment` are inherited from `en.json`).
- Ordered typed `"args"` (`name:string` or `name:int`) allow each target emitter to generate safe positional format specifiers (`%1$s`, `%1$d`, `%1$@`, etc.) without translators breaking argument order.
- Plurals use flat CLDR cardinal keys (`zero`, `one`, `two`, `few`, `many`, `other`) directly on the entry. `gen.go` enforces the CLDR-required forms per locale (e.g. `other` for CJK, `one`/`other` for English/Romance/Germanic, `one`/`few`/`many`/`other` for Russian/Ukrainian/Polish, all 6 for Arabic) and emits only non-empty forms into Android `<plurals>` resources; `i18n.PluralCategoryFor` evaluates CLDR integer rules at runtime in Go.

### Adding a New UI Platform to `ui/i18n/gen.go`

When starting a new native UI in another language/framework, add an emitter to `ui/i18n/gen.go` rather than copying strings by hand:

- **Swift / Apple (macOS & iOS):** Emit `Localizable.xcstrings` (String Catalog JSON) or a generated typed Swift catalog (mirroring `Strings.g.cs` if instant in-app language switching across all 31 locales is desired without restarting), mapping `{arg}` (`string` → `%1$@`, `int` → `%1$lld`).
- **GTK / Linux (Rust, C, Vala, Python):** Emit GNU gettext `.po` / `.pot` files or a generated typed module in your target language.
- **WinUI 3 / Windows (C#):** Already emitted at `ui/windows/Bounce/I18n/Strings.g.cs` (preferred over `Resources.resw` for instant unpackaged in-app switching across all 31 locales and full CLDR plural evaluation).

Update `ui/i18n/i18n_test.go` to check drift for the new generated output, and add any new platform-specific keys (e.g. macOS menu items or Windows tray labels) to `ui/i18n/locales/en.json` before regenerating.

---

## 8. Reference Implementations & Verification Checklist

### Reference Files in This Repo
- **Engine interface & events:** `chat/engine.go`, `chat/events.go`, `chat/platform.go`, `chat/ui.go`, `chat/security.go`
- **Reference mobile UI (Android / Jetpack Compose):** `ui/android/` (with FFI bridge in `ui/android/goengine/`)
- **Reference desktop UI (Linux / FreeBSD / OpenBSD — pure GTK4 via cgo):** `ui/gtk/` (respects native desktop themes without `libadwaita`; build-tagged entrypoint in `ui/ui_gtk.go`)
- **Reference desktop UI (Windows 10/11 — C# / WinUI 3 + in-process Go DLL):** `ui/windows/` (with C-ABI bridge in `ui/windows/goengine/`)
- **Legacy desktop Go UI (Fyne — fallback via `-tags fyne`, being superseded by native UIs):** `ui/fyneui/` (build-tagged entrypoint in `ui/ui_fyne.go`)
- **Shared i18n catalog & generator:** `ui/i18n/locales/*.json`, `ui/i18n/gen.go`, `ui/i18n/i18n.go`, `ui/i18n/plural.go`

### Verification Checklist for a New UI

Before considering a new Bounce UI feature-complete, verify:

- [ ] **Startup & Locking:** Cold start waits for `InitialState`; all 6 `chat.Open` error paths (`ErrPasswordRequired`, `ErrWrongPassword`, `ErrKeystoreSecretMissing`, `ErrKeyFileMissing`, `ErrKeyFileDamaged`, `ErrKeystoreUnavailable` + generic) render cleanly; `Recover` and `Reset` work end-to-end.
- [ ] **Onboarding:** Both **Create Profile** and **Link Existing Profile** (keeps threads hidden on the full-screen Sync Progress screen until `InitialSyncComplete` when `References == true` including across mobile Activity recreation; hides Cancel upon `SyncDeviceRequestAccepted`; shows phase label + right-aligned `X.X% (N/M)` + indeterminate-to-determinate progress bar + `onboarding_keep_app_open`; handles rejection, version refusal, and post-sync `RenameDevice`; Main Shell fallback sync banner renders the same phase label, `X.X% (N/M)`, and progress bar if restarted mid-sync).
- [ ] **Navigation, Windowing & Banners:** Exact 5 top-level destinations (`Add Contact`, `Contacts`, `New Group`, `My Devices`, `Settings` with Profile at top and About at bottom); on desktop, non-thread destinations and detail views take over the full main view below the banners (hiding the thread list while keeping split-view state underneath), all Bounce modals/alerts/viewers stay inside the single main window (only OS file pickers open an OS dialog), a subview back-stack unwinds cycles, skips stale/deleted/revoked entries, and clears on explicit jump-out to a thread, and a bottom bar sits below the thread list with the Bounce icon on the left and borderless search + upward-opening menu buttons on the right (clicking search or `Ctrl+F` swaps the Bounce icon for the search box, clicking the search clear icon focuses it, clicking dead space outside collapses it when empty, `Escape` clears & collapses; dead-space clicks also blur settings/detail inputs while leaving the conversation composer focused, and opening/switching to a conversation or returning from a subview focuses the enabled message composer once visible; no `"Chats"` header or `+` New Chat picker, while mobile keeps `+` FAB and omits Block user/group from thread long-press menus); subtle active-thread highlight; Device Revoked (disables Add Contact / My Devices and redirects back to Thread List if currently on them), Connecting/Offline, Syncing, and (desktop-only) Recovery Code banners spanning full app width when wide and above only the thread list when narrow.
- [ ] **Thread List State:** Hide chat (`SetOpenDM(false)`) removes DM regardless of cached history and reopens on new activity; pending group invites match `InvitedAt != 0 && AcceptedAt == 0` (never `AcceptedAt == 0` alone); unread badges count only unread incoming chat messages (never system status events); returning to Thread List after sending or typing a draft scrolls cleanly to top, while backing out without sending/drafting preserves scroll position.
- [ ] **Note to Self:** Included in Thread List across restarts even though `InitialState.Users` excludes `Profile`; titled with localized `contacts_note_to_self` (`"Note to self"`, never the user's profile name) and rendered with the dedicated solid `#3685E3` circular avatar with centered white pencil icon (never user photo, initials, online dot, or overhanging emoji badge) in Thread List, Conversation header, Contacts, share targets, and OS shortcuts; no Contact Profile / `View info`; no `Mute` or `Block`; `Disappearing messages`, `Clear history`, and `Hide chat` work.
- [ ] **Real-Time Reactivity & Extreme Inputs:** Every open screen, header, detail view, and modal updates live on incoming engine events without losing composer drafts or inline edits; 128-rune user/group names ellipsize cleanly across headers, list rows, detail pages, and pickers without widening containers; 15,000-character unbroken messages and private notes word/char-wrap inside horizontally clamped vertical scroll containers; borderless thread-header overflow menu follows canonical `View info` → `Mute`/`Unmute` → `Clear history` order.
- [ ] **Group Invite, Avatars & User Lists:** Dedicated Group Invite screen (not inline thread-list buttons) with `Join`, `Reject` + `Permanently block group` confirmation, members, and pending invites; large hero avatars (`~180px` on desktop) on Settings, Contact Profile (with capped rim-anchored online dot), Group Info, and New Group (starting in the `NilID` color and live-updating its initial as the group name is typed), where editable avatars open the image picker directly on click with a lower-right pencil badge and no separate Change/Add Photo button; New Group uses the `+`/`-` member picker with selected members listed above the search box; every user list outside Contacts converts to a bounded scrollable box with a search filter once it exceeds 7 users.
- [ ] **Conversation Baseline & Scalability:** Virtualized timeline and thread list backed by lightweight data models and true container recycling (never pre-built `UIElement` lists, no eager measurement or height-cache file, O(1) neighbor merge + incremental/in-place updates, smooth at 100k messages); windowed `InitialState`/`DMHistory` (`ThreadStates` `HasMore` + `unloadedUnread` badge math) with `LoadThreadHistory`/`ThreadHistoryPage` cursor paging (`(Timestamp, SavedAt, ID)`), immediate on-open prefetch for `< 100`-item older threads, proactive scroll-ahead prefetch within 200 items of the oldest loaded row, and zero-jump head prepends; date separator pills plus calendar-day date+time bubble timestamps (`now` / clock / `Mon 4:04 PM` / `Mar 2, 3:04 PM` / `Mar 10, 2025 3:04 PM`, with full-timestamp hover tooltip on desktop and 60s live rollover); all 20 system rows (whole-sentence i18n); Android-matching merged runs (collapsed metadata on `lastInRun`, tightened joined corners, bottom-aligned group avatar with tight spacing, bold incoming group sender name in the canonical cross-client HSV user color, generous opposite-side bubble margin); bundled `chat_bubble` icons for 5 delivery states and disappearing timer (matching light/dark theme surface); `http`/`https`-only linkifier (`SA2-49`) supporting known-TLD bare domains and balanced parentheses/brackets (Wikipedia URLs); Read More dialog (clamped & word/char-wrapped); bubble context menu (`Copy text`, `Save attachment(s)`); `SA2-02` bounded image decode (PNG/JPEG/GIF/WebP), narrower image-bubble max width, true-aspect single images with center-square crop beyond `1:3`/`3:1`, BlurHash + Image Viewer, live `FileCompleted` avatar/header refreshes without resetting composer drafts; downloaded videos render as async-generated clickable thumbnails with Play overlay (no bubble Save button) opening a Video Player with click-to-pause/resume and fullscreen mode; large file download + cancel; desktop 1-to-5 line growing composer (always visible unfocused, no Send button, direct `+` multi-file picker on right); character counter near limit; drafts; typing indicators; jump-to-bottom using `icons/thread/jump_to_bottom.png` rendered flat/borderless with a transparent background (appears past 1 viewport height scrolled up, passes scroll-wheel events through on desktop, auto-jumps and pins cleanly on send without flashing).
- [ ] **Edge Cases:** `AddContact` (`UserAdded` navigates to DM if on Add Contact, notifies otherwise), Group History-Sharing Warning (one-time before inviting; `Add members` opposite the `Members` heading on the same row), `EncryptedDeviceUnmanageable` / `Manageable` modal, uniform `RemovedFromGroup` / `GroupDeleted` / `RollbackGroup` handling, `1 hour` retention preset everywhere, 3-way Theme picker, `security_help_unprotected` shown whenever `!KeystoreUsed && !PasswordSet`, Your Recovery Code dialog opens without pre-selecting the code, Private Notes checkmark save button enabled only when dirty with 2s auto-save, always-visible compact icon Save (checkmark, left) / Cancel (cross, right) inline name buttons (enabled when dirty), Contact Profile omits self-named subtitle when unaliased, collapsible `Advanced` sections prefix raw User ID / Group ID with localized non-copied labels, camera QR viewfinder preserves 1:1 square pixels in a bounded aspect-preserving preview.
- [ ] **Notifications & Presence:** `PostNotification` localized by `Kind` (no engine English), `ClearNotification`, deep-link routing, `SetForeground`, `SetActiveThread`, `SetScrolledDown`, and periodic `CurrentDeviceActive()`.
- [ ] **i18n & RTL Hygiene:** Zero hardcoded user-visible English strings in UI code; language picker works on Welcome and Settings (default English); RTL mirroring follows selected locale (`ar`, `fa`, `he`); CLDR plurals work across all bundled locales; `go generate ./ui/i18n && go test ./ui/i18n/...` passes with zero diff.
