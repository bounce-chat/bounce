# android

A native Kotlin + Jetpack Compose Android client for Bounce, replacing the Fyne
UI that used to live in `ui/fyne/`.

## Why this exists

The Fyne Android build ran the app as **two Go runtimes in two processes**:

```
Fyne UI (activity process)  --AIDL-->  chat engine (:service process)
   aidlBounce shim                        eval.go 77-arm string switch
   msgpack -> base64 -> Java String        500ms poll for events
```

Every call was encoded as `map[int][]byte` -> msgpack -> base64 -> a Java
`String`, dispatched by a stringly-typed switch with no `default` arm, and every
UI update waited on a 500 ms polling tick. Errors and successful results shared
one `String` channel, where `""` meant success — so a misspelled command was
indistinguishable from a working one. (`SetDMLastOpened` and
`SetGroupLastOpened` shipped broken for exactly this reason: the arguments were
written into the wrong slots, and nothing could catch it.)

A native UI removes the reason for all of it. There is no second Go runtime, so
the Activity and the Service share one process and Kotlin calls the engine
directly.

## Architecture

```
                    one process, one Go runtime
  ┌──────────────────────────────────────────────────────────────┐
  │  Compose UI  ──►  ChatRepository  ──►  EngineClient (suspend) │
  │       ▲                  ▲                     │              │
  │       │            EngineEventPump             │ JNI          │
  │       │                  ▲                     ▼              │
  │       │           EngineBridge  ◄────  goengine.aar (Go)      │
  │       │            (EventSink)                 │              │
  │  StateFlow                                 chat.Engine        │
  │                          │                     │              │
  │                    MessageNotifier         Tor network        │
  └──────────────────────────────────────────────────────────────┘
        BounceService holds the foreground lifetime around all of it
```

- **`goengine/`** (Go) — the gomobile binding. Typed methods in, a single JSON
  event stream out. See its package doc for the type rules that shape it.
- **`EngineBridge`** implements `EventSink`. Go drains `chat.Engine.Events()`
  sequentially into Kotlin here, so `onEvent` does one `Channel.trySend` and
  returns.
- **`EngineEventPump`** is the single ordered consumer of that channel.
- **`BounceService`** is a lifetime anchor, not an IPC endpoint. It exists to
  keep the process alive so messages arrive; the UI never talks to it.

## Building

```bash
make android            # bind the engine + assembleDebug -> Bounce.apk
make android-release    # signed release build (reads keystore vars from .env)
make android-bind       # regenerate app/libs/goengine.aar only
make android-clean      # drop the .aar, the gradle build dirs and Bounce.apk
```

`make android-bind` must be re-run whenever anything under `chat/`,
`platform/`, `network/` or `goengine/` changes — the `.aar` is a compiled
artifact and is not checked in.

Overridable: `ANDROID_SDK`, `ANDROID_NDK` (defaults to the highest installed),
`NATIVE_ABIS` (default `android/arm64,android/amd64` — arm64 for phones, amd64
so it runs on an emulator), `NATIVE_API`.

Tor comes from [go-arti](../../network/tor/go-arti), which is Rust and cannot be built by the
Go toolchain, so its static library has to exist for every ABI being bound
before `make android-bind` will link:

```bash
cd network/tor/go-arti && make android      # builds libarti_ffi.a for each Android ABI
```

That needs a Rust toolchain with the Android targets installed and an NDK; run
`make doctor GOOS=android GOARCH=arm64` in `network/tor/go-arti` to see what
is missing.
It only has to be redone when Arti itself changes, not on every bind.

## Constraints worth knowing before changing anything

- **`applicationId` must stay `chat.bounce`.** `platform/directory.go` hardcodes
  the engine's data directory to `/data/data/chat.bounce/bounce`. Change the id
  and the engine writes somewhere the app cannot reach.
- **AGP 9 supplies Kotlin itself.** Applying `org.jetbrains.kotlin.android` is a
  hard build error, which is why it is absent from the version catalog.
- **Every engine call blocks.** They are synchronous JNI→cgo calls with no async
  form. `EngineClient` puts all of them on `Dispatchers.IO`; the one exception,
  `openFile`, is called by the system on a thread of its own choosing and says
  so.
- **A running engine cannot necessarily dial.** `chat.Open` starts Tor on a
  goroutine and returns immediately, so `EngineHolder.client` is non-null within
  milliseconds while the transport has no session until Tor has bootstrapped and
  the onion service exists — which can take up to three minutes. `Dial` in that
  window does not fail; it *blocks* until the session is there, and the bound
  call blocks with it. The pairing calls (`requestToSync`, `requestToAddUser`,
  `requestToManageEncryptedDevice`) dial directly, so they are the ones that
  stall. The same wait happens while the transport restarts Tor after an outage,
  where it gives up after four minutes and surfaces as a misleading "could not
  connect to device". Gate anything that dials on `awaitNetworkOnline()`, never
  on a non-null client, so the wait happens where the UI can show it and bound
  it rather than inside an engine call that cannot be cancelled.
- **Sink callbacks must never block.** They run on Go threads with the emitting
  goroutine parked. Blocking on a lock that a thread inside an engine call holds
  deadlocks across JNI, and nothing on the Kotlin side will diagnose it.
- **No Google Play Services.** Bounce is installed via Obtainium/F-Droid by
  people who often do not have them, so QR scanning uses ZXing + CameraX rather
  than ML Kit.
- **IDs are strings everywhere.** `chat.ID` is `[32]byte`, which gobind
  rejects outright; the 64-character lowercase hex form is what `chat.ParseID`
  reads and `chat.ID.String()` writes; Kotlin keeps it as an opaque String.

## A locked install

Everything the engine keeps on disk is encrypted under a key that normally needs
nothing from the user, so most starts look exactly as they did before. These are
the pieces that exist for the starts that do need something:

- **`KeystoreSecretStore`** is the keystore the engine asks for its secret. The
  Android Keystore stores nothing of ours: it holds an AES key that never leaves
  it, so the engine's secret is encrypted with that key and the ciphertext is
  kept in `keystore.bin` in the engine's directory. The key is not bound to user
  authentication, because the service has to open the install after a reboot
  with nobody there. Go calls into the store on its own thread, like the sinks.
- **Errors cross as codes.** gobind carries nothing of a Go error but its text,
  so `Engine.start`, `Goengine.recover` and the security calls throw exceptions
  whose whole message is one of the `Goengine.Error*` constants. Compare
  messages against those constants; never parse them.
- **`EngineHolder.lockReason`** holds the code of an install that did not open,
  and is the only thing that puts `LockedScreen` (unlock, recovery, reset) on
  screen. Every attempt to open clears it first, so the loading screen shows
  while an attempt runs. That is why attempts are launched on
  `BounceApplication.scope`: the lock screen's own scope is gone by then.
- **`BounceService` cannot unlock.** It is started by a reboot, an update or a
  low-memory kill with nobody there to type a password. For an install that has
  one it waits in a `LOCKED` phase, with a notification saying so, until
  `EngineHolder.awaitClient()` returns because the user unlocked it from the
  app. Nothing is received in the meantime. That is the cost of a password on
  Android, and the set-password dialog says so.
- **Passwords stay out of saved state.** The fields use `remember`, never
  `rememberSaveable`: a saved-state Bundle can be written to disk by the system.

## Attachments

Android's pickers hand out `content://` URIs, and nothing is copied when one is
attached. The URI itself is the attachment's location: it crosses to Go in the
send call, and Go asks Kotlin for a file descriptor each time it needs to read.
A large file that is received works the same way in the other direction: the
user picks where it goes, and Go writes it there through Kotlin.

- **`ContentFileStore`** is that door. `open` and `create` return a detached
  descriptor from the ContentResolver, to read or to write, which Go wraps and
  closes; `remove` deletes a download that will never finish; `release` is the
  engine saying the last message served from a location is gone. Go calls all of
  them on its own threads, several at once while chunks are on the move.
- **`takeAttachment`** decides, when a file is attached, what happens if it is
  over the engine's embed limit (`Goengine.EmbeddedFileLimit`). At or under the
  limit every file is read into the engine's `blobs/` when the message is sent.

| Over the limit, from | What happens |
| --- | --- |
| The photo picker (an item on the device), Downloads, device storage | Stays where it is. The app takes the lasting permission and the engine serves the file from its URI, including after a restart. |
| Google Drive, any other provider | Copied into `blobs/` when the message is sent, and deleted with the message. |
| Another app's share sheet | Refused, with a message to attach it from inside Bounce. A share's access ends with the share. |

A file over the limit that is received is not kept in the app's storage at all.
Tapping Download opens the system's save dialog (`CreateLocalDocument`, which
offers only places on the device), and `takeDownloadDestination` checks the
document it returns and takes the lasting permission to read and write it.

- **The download is written into that document as it arrives.** A content URI
  names one document and nothing can be made beside it, so there is no
  `.bouncedownload` file as there is on a desktop: until the last chunk lands,
  the document the user sees is the partial file.
- **Cancelling, or deleting the message first, deletes the document.** Once the
  download has finished the file is the user's and is never deleted: deleting
  the message only gives the permission back.
- **The same providers qualify as for serving in place** (`staysReadable`),
  because a finished download is served to others from where it landed.

Everything the engine keeps in `blobs/` is encrypted there, so nothing on this
side opens a blob for itself. There are two ways to read a file, and neither
takes a path:

- **`EngineClient.fileData`** hands back the whole file, decrypted. It is for
  what has to be in memory anyway: `ImageCache` decodes images and avatars from
  it.
- **`EngineClient.fileSource`** hands back a content URI to read the file from,
  which is what the video player, the thumbnail reader and "Save attachment"
  use. For a large file it is the user's own URI, opened directly. For a file in
  `blobs/` it is `content://chat.bounce.blobs/<file id>`, answered by
  `BlobProvider`: a private provider whose descriptor is seekable
  (`StorageManager.openProxyFileDescriptor`) and whose reads the engine
  answers, decrypting the part asked for. Nothing is written out decrypted.

Three things follow from all this and are easy to trip over:

- **There is no path to a file.** A blob's path leads to ciphertext, and a large
  file's location is a content URI. Anything that wants a `File` is asking for
  something that does not exist; give it the URI from `fileSource`, or bytes.
- **Android keeps at most 512 lasting permissions per app** and silently drops
  the oldest beyond that. A file whose permission is gone simply stops being
  served, the same as one the user moved or deleted.
- **The list of providers served in place is a list of what was tested.** A
  provider that is missing from it is copied, which always works. Add one only
  after checking that its files read at any offset, that the permission
  survives a restart of the phone, and that opening one takes milliseconds.

## Icons

Both are vectors hand-converted from `ui/assets/icon.svg`, with paths and
gradient stops taken verbatim, so the mark matches the desktop client.

**Launcher** (`ic_launcher_foreground.xml`, and `ic_launcher_monochrome.xml`
which must keep identical geometry). The sizing is the non-obvious part.
`ui/assets/launcher_circle.png`, which the Fyne build shipped, places the mark at
**72.4% of its canvas** — and for a legacy icon that whole canvas is visible.

An adaptive icon only reliably shows the inner 72 of its 108dp, so matching that
apparent size means `0.724 × 72 ≈ 52` units — a scale of `52.1/400 = 0.1303`
against the artwork's viewBox. `ic_launcher_monochrome.xml` (themed icons) must
keep identical geometry, and is deliberately a separate file from the status-bar
icon: that one is framed for a 24dp viewport and stretching it into this 108dp
layer reproduces the over-zoom.

**Notification** (`ic_notification.xml`). All three shapes, flat white; Android
masks it to a silhouette and tints it. The gap between the fan and the wave is
genuine empty space between two non-touching paths, not a white shape painted
over them, so the union does not merge into a blob — verified against
`ui/assets/adaptive_icon.png`, which has the same three disconnected regions.
Dropping a shape to "avoid merging" just produces a visibly incomplete mark.

This one drawable feeds two very different renderings, which is the trap: the
status bar draws it small and white in a flat 24dp box, while from Android 12
the shade draws it tinted inside a **circular badge** — and that badge is the
large colour icon beside the app name, *not* the launcher icon. Changing
`ic_launcher_foreground.xml` has no effect on it.

Size follows from the badge. The mark is 400×381.7, so a copy `w` wide has a
half-diagonal of `0.691w`; at the launcher's 72.4% (`w = 17.4`) that is exactly
12 — the inscribed circle's radius — so its corners land on the mask edge. The
launcher survives the same proportion because its mark sits on an opaque white
disc filling the mask; a bare silhouette touching the edge reads as cropped.
**62.5%** (`scale = 0.0375`) puts the corners at 86% of the radius.

## Debugging

The Go engine logs to logcat under the tag `BounceGo` (see
`goengine/log_android.go` — `gomobile bind` does not link x/mobile's
`mobileinit`, so without that shim logrus writes to a descriptor nothing on
Android reads, and the entire engine is silent).

```bash
adb logcat -s BounceGo:V BounceEngine:V BounceService:V BounceOnboarding:V
```

The engine also keeps its own rotating copy on the device, which survives a
crash and covers everything from before the app was attached:

```bash
adb exec-out run-as chat.bounce cat /data/data/chat.bounce/bounce/bounce-log.txt
```

Set `DEBUG=true` in the engine's environment for debug-level logging.

## Notifications

Built on `NotificationCompat.MessagingStyle` + `Person` + long-lived
conversation shortcuts, so conversations appear in Android's Conversations
section with per-conversation settings.

The engine's `PostNotification(id, title, content, openThread, icon)` is too
thin for this on its own: for a group message it concatenates the sender name
into the body, carries no timestamp, and does not say whether the thread is a
group. Rather than parse that back out — the body can contain a colon, and the
attachment-only fallback has no separator at all — notifications and UI events
travel the **same ordered channel**. The engine emits `DisplayGroupMessage`
with the full structured message immediately before it calls
`PostNotification` for that message, so by the time the pump handles the
notification the message is already in the repository, with its author,
timestamp and attachments intact.

That keeps the *decision* to notify in the engine, where it belongs — mute
state, foreground state and cross-device DND are all engine concerns and are
not reimplemented here.

Notification ids are keyed on the **conversation**, never the message, so
`notify()` updates a conversation in place instead of stacking one notification
per message.

## Not done yet

- **Bubbles.** They need `MainActivity` to declare `resizeableActivity`,
  `allowEmbedded` and `documentLaunchMode="always"`, which realistically means a
  separate lightweight conversation activity. The notification code deliberately
  does not set `BubbleMetadata` rather than ship a silently-dropped one.
- **Inline images in notifications.** `MessagingStyle.Message.setData` needs a
  `content://` URI the system can read, which means granting it access to
  `BlobProvider` — worth a deliberate decision about handing decrypted
  attachments to a shared surface before doing it.
- **Per-member avatars in group notifications.** The engine keys its
  notification-icon cache by thread, so a group notification currently carries
  the group avatar for every sender.
