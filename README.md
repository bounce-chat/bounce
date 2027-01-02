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

* Users have cryptographically generated identities and can own multiple devices.
* Each device embeds Tor and I2P routers, and traffic is load balanced across both networks.
* Users meet by scanning a QR code while both are online, or by being introduced in a group; there is no global user namespace.
* Devices peer and gossip frames to other devices whose owners are in the frame's scope, and have an efficient way to catch up when coming back online.
* Offline delivery is not supported in the network architecture, but leaving a device online effectively acts as a private server for yourself and all of your groups.
* Bounce supports encrypted devices that only ever receive and store ciphertext, enabling hosting in less trusted environments like a VPS.
* Group states (name, admin status, etc.) can survive a bad actor attempting to mess with history, so long as the majority of users are honest.
* Bounce uses hybrid post-quantum cryptography everywhere (two post-quantum algorithms for each cryptographic primitive, based on different assumptions) and is crypto-agile; see [encryption](encryption/) for details.
* For more information, see the [goals](docs/goals.md) and [design document](docs/design.md).

## Status

Bounce is under active development, and some breaking changes are still expected.  Clients should all be on the latest release to communicate, and upgrade paths are not yet guaranteed.  Bounce has been thoroughly audited by Fable 5.2 and Gemini Neon.  Please open an issue if a feature in the UI is not behaving as expected.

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

Build the static native libraries for your platform (`gmake` on BSD systems):

```bash
make arti
make i2pd
make oqs
```

Development builds of the desktop app can be built with `go build`.

#### Windows

The `make.ps1` script provides functions to build bounce on Windows.

```
.\make.ps1 doctor   # Verify toolchains and submodules exist
.\make.ps1 arti     # Build arti
.\make.ps1 i2pd     # Build i2p
.\make.ps1 oqs      # Build liboqs
.\make.ps1 test     # Run binding, i18n, and UI tests
.\make.ps1 build    # Build debug version in ui\windows\Bounce\bin\
.\make.ps1 run      # Build debug version and immediately run it
.\make.ps1 release  # Build an installer executable in releases\
```

Using `make.ps1` might first require `Set-ExecutionPolicy -Scope CurrentUser RemoteSigned` on some systems.

#### Android

Android is built on linux and requires `gomobile` and `gradle`.  Current build scripts have opinions about the location of the Android SDK that might not be appropriate for all environments.

First, build the static native libraries for each Android ABI:

```bash
make arti-android
make i2pd-android
make oqs-android
```

Then run `make android` to create `Bounce.apk`, a debuggable development build.

## License

Copyright 2027 Hayden Parker.  Bounce is licensed under the MIT license unless otherwise specified.  Design assets are licensed under CC BY-NC-ND.
