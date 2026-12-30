<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="ui/assets/logo_dark.png">
    <source media="(prefers-color-scheme: light)" srcset="ui/assets/logo.png">
    <img width=50% src="ui/assets/logo.png"/>
  </picture>
</p>

<p align="center">
Bounce is a distributed group chat application that protects metadata, with a familiar look and feel.
</p>

<p align="center">
  <img src="docs/mockup.png"/>
</p>

## Design Overview

Each instance of Bounce includes a Tor hidden service, and all connections between devices occur over Tor.  Users can own multiple devices, including encrypted devices that do not have access to the message contents.  Users add contacts by scanning a code on the other person's device, or by meeting them in a group, there is no global namespace of all users.  Messages are scoped to their user or group, and gossiped between devices that are in scope and online.  Devices coming online have an efficient way to catch up.  Group states (name, admin status, etc) can survive a bad actor attempting to mess with history, so long as the majority of users are honest.  For more details, see the [goals](docs/goals.md) and [design document](docs/design.md).

## Status

Bounce is under active development, and some breaking changes are still expected.  Clients should all be on the latest release to communicate, and upgrade paths are not yet guaranteed.  Bounce has been thoroughly audited by Fable 5.2 and Gemini Neon and uses post-quantum cryptography in the protocol, though the Tor network is not post-quantum.  Please open an issue if a feature in the UI is not behaving as expected.

|Platform|Status|UI|Notes|
|---|:-:|---|---|
|Linux|✅|GTK 4|Fully supported|
|macOS|✅|Fyne|Fully supported|
|Windows|✅|WinUI 3|Fully supported|
|Android|✅|Jetpack&nbsp;Compose|Fully supported, always online or periodic syncing|
|FreeBSD|✅|GTK 4|Fully supported|
|OpenBSD|✅|GTK 4|Fully supported|
|iOS|⚠️||Support is planned with periodic syncing|

## Installation

### Binary Releases

* Visit the [Releases](https://github.com/bounce-chat/bounce/releases/) page to download the latest binaries.
* Arch users can install [bounce](https://aur.archlinux.org/packages/bounce) or [bounce-bin](https://aur.archlinux.org/packages/bounce-bin) from the AUR.
* The best way to install Bounce on Android is with [Obtainium](https://github.com/ImranR98/Obtainium).

### Building from source

Bounce uses submodules, and should be cloned with:

`git clone --recurse-submodules https://github.com/bounce-chat/bounce`

#### Linux / BSD / macOS

Build the two static native libraries for your platform from the repository root (`gmake` on BSD systems):

```bash
make -C network/tor/go-arti lib   # Arti (requires a Rust toolchain)
make -C encryption/oqs lib        # liboqs minimal build: HQC-5 + MAYO-5 (requires cmake + C compiler)
```

For cross-compiling `liboqs` from Linux/macOS: `make oqs-windows` (MinGW) or `make oqs-android` (Android NDK).

Development builds of the desktop app can be built with `go build`.  Pass `-tags fyne` to build the Fyne UI.

#### Windows

The `make.ps1` script provides functions to build bounce on Windows.

```
.\make.ps1 doctor   # Verify toolchains and submodules exist
.\make.ps1 arti     # Build arti
.\make.ps1 oqs      # Build liboqs (HQC-5 + MAYO-5)
.\make.ps1 test     # Run binding, i18n, and UI tests
.\make.ps1 build    # Build debug version in ui\windows\Bounce\bin\
.\make.ps1 run      # Build debug version and immediately run it
.\make.ps1 release  # Build an installer executable in releases\
```

Using `make.ps1` might first require `Set-ExecutionPolicy -Scope CurrentUser RemoteSigned` on some systems.

#### Android

Android is built on linux and requires `gomobile` and `gradle`.  Current build scripts have opinions about the location of the Android SDK that might not be appropriate for all environments.

First run `make -C network/tor/go-arti android` and `make oqs-android` to generate the native static libraries for each Android ABI, then run `make android` to create `Bounce.apk`, a debuggable development build.

## License

Copyright 2026 Hayden Parker.  Bounce is licensed under the MIT license unless otherwise specified.  Design assets are licensed under CC BY-NC-ND.
