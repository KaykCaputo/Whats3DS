# Whats3DS

A small, unofficial WhatsApp Web client for the original Nintendo 3DS and 3DS XL.

Thanks to [devkitPro](https://github.com/devkitPro) and [Whatsmeow](https://github.com/tulir/whatsmeow) for doing all the hard work so I didn't have to.

![Whats3DS running in Azahar with the conversation and chat list visible](assets/screenshots/whats3ds.png)

> Contact names and profile photos have been blurred and pixelated for privacy.

## Install

To install or update from the HOME Menu on a console with custom firmware and FBI, open **FBI → Remote Install → Scan QR Code** and scan the code below.

This QR code always installs the latest stable release.

<a href="assets/whats3ds-fbi-qr.png"><img src="assets/whats3ds-fbi-qr.png" alt="FBI installation QR code" width="341"></a>

[Download the latest CIA](https://github.com/KaykCaputo/Whats3DS/releases/latest/download/whats3ds.cia)

### Homebrew Launcher

1. Download `whats3ds.3dsx` from **Releases** on GitHub.
2. Copy it to `/3ds/Whats3DS/Whats3DS.3dsx` on your SD card and open it from the Homebrew Launcher.

In either version, open **WhatsApp → Linked devices → Link a device** on your phone and scan the pairing QR shown in the app.

To build locally, run `make build` with Go 1.26 and Docker. The file is saved to `build/whats3ds.3dsx`. Run `make run` to launch it in Azahar.

Run `make cia` to also build `build/whats3ds.cia`.

To disconnect, open **⋮ → Settings → Unlink device**.

## Updates

Whats3DS checks GitHub for updates when you open your chats. Settings shows the installed version and an **Update** button when a new release is available. Tap it to download and install the update, then reopen Whats3DS. If the console can't install the CIA from the app, you can install `/3ds/whats3ds/update.cia` with FBI.

## Disclosure

Bans seem rare, but the risk is not zero. WhatsApp warns that linking an account to an unofficial client can lead to a temporary or permanent ban. Use Whats3DS at your own risk. [WhatsApp Help Center](https://faq.whatsapp.com/378279804439436/)
