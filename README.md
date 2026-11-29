# Whats3DS

A small, unofficial WhatsApp Web client for the original Nintendo 3DS and 3DS XL.

Thanks to [devkitPro](https://github.com/devkitPro) and [Whatsmeow](https://github.com/tulir/whatsmeow) for doing all the hard work so I didn't have to.

![Whats3DS running in Azahar with the conversation and chat list visible](assets/screenshots/whats3ds.png)

> Contact names and profile photos have been blurred and pixelated for privacy.

## Install

1. Download `whats3ds.3dsx` from **Releases** on GitHub.
2. Copy it to `/3ds/Whats3DS/Whats3DS.3dsx` on your SD card and open it from the Homebrew Launcher.
3. On your phone, open **WhatsApp → Linked devices → Link a device** and scan the QR shown on the lower screen.

To build locally, run `make build` with Go 1.26 and Docker. The file is saved to `build/whats3ds.3dsx`. Run `make run` to launch it in Azahar.

To disconnect, open **⋮ → Settings → Unlink device**.
