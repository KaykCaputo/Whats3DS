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

## Attachments

Tap the face next to the message field to pick an emoji or sticker. The sticker picker has **Recent**, **Favorites**, and **SD** pages. Sent and received stickers show up in Recent. Use the left arrow on a sticker message to star the message and add the sticker to Favorites; favorite sticker files are saved under `/3ds/whats3ds/stickers/favorites`. Put WebP stickers in `/3ds/whats3ds/stickers` to browse them from SD. Animated stickers play while selected, and stickers with sound keep their audio when sent again.

Tap the camera icon to open the viewfinder. Choose the front or rear camera, then tap **Take photo** or press **A**. Tap **SD** to browse JPEGs in `DCIM` or `/3ds/whats3ds/photos`. When the message field is empty, the send button becomes a microphone for recording a voice message.

Press **R** to play or pause audio from a visible voice message or sticker. Press **Y** to open a visible photo. In the photo viewer, **Save to SD** saves the original to `/3ds/whats3ds/photos`.

## Updates

Whats3DS checks GitHub for updates before linking your phone or opening your chats. If a new release is available, choose **Update** to download and install it or **Skip** to keep going. You can also update later from Settings. Reopen Whats3DS after installing. If the console can't install the CIA from the app, use FBI to install `/3ds/whats3ds/update.cia`.

## A few limits

This is an unofficial linked-device client, so changes to WhatsApp Web can affect linking and media. The original 3DS has a tight memory budget: a large photo or a complex sticker may not load, and some animated stickers may only show their first frame. WhatsApp can also expire or revoke media links before the console gets a chance to download them.

## Disclosure

Bans seem rare, but the risk is not zero. WhatsApp warns that linking an account to an unofficial client can lead to a temporary or permanent ban. Use Whats3DS at your own risk. [WhatsApp Help Center](https://faq.whatsapp.com/378279804439436/)
