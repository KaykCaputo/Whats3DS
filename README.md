# Whats3DS

[![Universal-DB](https://img.shields.io/badge/Universal--DB-Available-4c923e)](https://db.universal-team.net/3ds/whats3ds)

A small, unofficial WhatsApp Web client for the original Nintendo 3DS and 3DS XL.

Thanks to [devkitPro](https://github.com/devkitPro) and [Whatsmeow](https://github.com/tulir/whatsmeow) for doing all the hard work so I didn't have to.

![Whats3DS running in Azahar with the conversation and chat list visible](assets/screenshots/whats3ds.png)

> Contact names and profile photos have been blurred and pixelated for privacy.

## What changed in 0.3.0

- Press **Right** to reply to a message. Choose a larger font in Settings.
- Press **Y** on a video to download and verify the MP4. Use the touch screen to seek, adjust the volume or save a copy. Demanding videos may play as a sequence of keyframes or as audio only.
- Browse saved chats while Whats3DS reconnects. After you link the same account again, Whats3DS looks for up to 30 days of local history.
- Choose when to request HOME Menu notifications and a green LED flash. Lid-closed delivery keeps the console awake. Delivery pauses when the system suspends Whats3DS.

## Install

### Universal-Updater

Whats3DS is now available on [Universal-DB](https://db.universal-team.net/3ds/whats3ds), so you can install it directly from Universal-Updater.

1. Open Universal-Updater on your 3DS.
2. Search for `Whats3DS`.
3. Pick the CIA or 3DSX version and install it.

You can get future updates through Universal-Updater too.

### FBI / 3DSL

To install or update from the HOME Menu on a console with custom firmware and FBI, open **FBI → Remote Install → Scan QR Code** and scan the code below.

This QR code always installs the latest stable release.

<a href="assets/whats3ds-fbi-qr.png"><img src="assets/whats3ds-fbi-qr.png" alt="FBI installation QR code" width="341"></a>

[Download the latest CIA](https://github.com/KaykCaputo/Whats3DS/releases/latest/download/whats3ds.cia)

### Homebrew Launcher

1. Download [whats3ds.3dsx](https://github.com/KaykCaputo/Whats3DS/releases/latest/download/whats3ds.3dsx).
2. Copy it to `/3ds/Whats3DS/Whats3DS.3dsx` on your SD card and open it from the Homebrew Launcher.

### Linking your phone

Open **WhatsApp → Linked devices → Link a device** on your phone and scan the pairing QR shown in Whats3DS.

To disconnect, open **⋮ → Settings → Unlink device**.

### Language

Whats3DS starts in the language of the HOME Menu when it can. To change it, open **⋮ → Settings → Language** and tap the language name or press left or right on the D-pad. Choose **Português (Brasil)** for Brazilian Portuguese. The change takes effect right away and stays on the SD card. To switch back, open **⋮ → Configurações → Idioma** and choose **English**.

To add a language, [edit the translation CSV and rebuild](CONTRIBUTING.md#add-a-language).

### Theme

Tap **⋮ → Settings → Theme** to switch between **Dark** and **Light**. Whats3DS starts in dark mode and saves your choice on the SD card.

### Font size

Open **⋮ → Settings → Font size** and choose **Default**, **Large**, or **Extra large**. You can also use **Up/Down** to select a setting and **Left/Right** to change it. Both screens update immediately. Whats3DS saves the size on the SD card.

### Notifications

Open **⋮ → Settings → Notifications**. The default is **Off**. Choose **While open** for alerts while using the app or **With the lid closed** to keep Whats3DS running with both screens dark. This uses more battery. Whats3DS allows sleep again when the battery runs low and the console isn't charging.

You can switch HOME Menu notifications and the green LED on or off separately. The notification shows the chat name and unread count. **Show message text** is off by default. If you turn it on, a short preview may stay visible in the system notification list. Whats3DS groups messages from each chat, skips muted and archived chats and leaves messages unread when you return from sleep.

The app needs to be running to receive messages. Delivery pauses during HOME suspension and system sleep. On return, Whats3DS checks the connection and wakes any pending reconnect. Closing the app stops delivery. System notification and LED behavior still needs confirmation on physical consoles.

### Keyboard

The Whats3DS keyboard has **ñ**, comma, period and question mark next to the letters. Tap **áé** to type an accented letter. Tap the arrow for uppercase, **¿** and **¡**. After you pick a letter, the regular keys return. Hold the delete key to clear text quickly.

To use the console keyboard for messages and searches, tap **⋮ → Settings → Keyboard** and select **3DS system**. Your choice is saved on the SD card. **Done** returns to the chat with your draft ready to review. Tap the send arrow to send it.

## Controls

Use the Touch Screen to pick a chat and the D-pad to read it on the top screen.

| Where | Control | What it does |
| --- | --- | --- |
| Chat list | Drag up or down or use the **Circle Pad**, then tap a chat | Scroll through your chats and open one. |
| Chat list | **Archived** | See the chats you archived on your phone. They stay out of the other lists. |
| Chat list | **Search** → **Name or phone number** | Find a chat by name or phone number. |
| Open chat | **Search** → **Search this chat** | Search messages saved on the SD card. Tap a match to jump to it, use **L** / **R** to change pages or **B** to go back. |
| Chat | **D-pad Up / Down** | Read older or newer messages, or scroll through a long message. |
| Chat | **D-pad Right** | Reply to the bottom message on the top screen. **B** cancels the reply and keeps your text as a draft. |
| Chat | **D-pad Left / L + D-pad Right** | Jump back or forward six messages at a time. |
| Chat | **SELECT** | Ask your phone for older messages in this chat. |
| Chat | **X** | Refresh your chats and retry missing photos. |
| Chat | **Star** | Star the bottom message on the top screen. If it's a sticker, it also goes into Favorites. |
| Chat | **A** or tap the message field | Open the keyboard. |
| Whats3DS keyboard | **A** | Send your message or run your search. |
| Whats3DS keyboard | **B** | Close the keyboard and keep your draft, or cancel a search. |
| Chat | **R** | Play or pause a visible voice message or a sticker with sound. |
| Chat | **Y** | Open a visible photo or video. Press **Y** or **B** to close it. |
| Video viewer | **A** | Pause, resume, replay or retry. |
| Video viewer | **Left / Right**, **L** | Skip five seconds back or forward. **L** restarts the video. |
| Video viewer | **Up / Down**, **SELECT** | Adjust volume or toggle mute. |
| Video viewer | **R**, **X** | Switch between fit and fill, or save the original to SD. |
| Photo viewer | **A** | Save the original to your SD card when **Save to SD** is available. |
| Camera | **A** | Take a photo. Press **A** again to send it. |
| Voice message | **A** | Stop recording. Press **Y** to listen back or **A** again to send it. |
| Sticker picker | **D-pad**, **L / R**, **A** | Move between stickers, switch pages and send the selected sticker. |
| Settings or attachments | **B** | Go back or cancel. |
| In the app | **START** | Exit Whats3DS. |

## Attachments

Tap the face next to the message field to pick an emoji or sticker. The sticker picker has **Recent**, **Favorites**, and **SD** pages.

Tap **Chat** to reuse up to 24 different stickers from the open conversation. **SD** also picks up WebP files one folder deep, so you can keep each pack in its own folder.

Sent and received stickers show up in Recent. To add a sticker to Favorites, scroll until it's the bottom message on the top screen and tap **Star**. Favorite sticker files are saved under `/3ds/whats3ds/stickers/favorites`.

Put WebP stickers in `/3ds/whats3ds/stickers` to browse them from SD. Animated stickers play while selected, and stickers with sound keep their audio when sent again.

Tap the camera icon to open the viewfinder. Choose the front or rear camera, then tap **Take photo** or press **A**. You can take a picture and send it without leaving the app.

To send a Nintendo 3DS Sound recording, save it to an SD card page in Nintendo 3DS Sound. In a chat, tap the smiley face, then **3DS Sound**. Use **Left/Right** to browse newest first, **A** to send, or **B** to cancel. The picker shows the page, filename, and duration. Whats3DS sends the original M4A as an audio file. Local playback is limited to Opus voice messages.

Tap **SD** to browse JPEGs in `DCIM` or `/3ds/whats3ds/photos`. Photos over 96 KB are sent as a smaller copy of up to 1024 pixels, without their location data. The file on the SD card stays as it is. Photos upload in the background, so you can keep reading and writing. When the message field is empty, the send button becomes a microphone for recording a voice message.

Press **Y** to open a visible photo. In the photo viewer, **Save to SD** saves the original to `/3ds/whats3ds/photos`.

Video messages show a play icon and a thumbnail when available. Press **Y** to download the video and start playback. **B** or **Y** cancels the download or closes the viewer and deletes the temporary video. **Save to SD** keeps a separate copy in `/3ds/whats3ds/videos`. The chat thumbnail stays in your history.

The viewer downloads up to 8 MiB to a temporary file on the SD card. It supports H.264 MP4 with optional mono or stereo AAC. Tap or drag the timeline to seek. Tap the speaker to mute, drag the volume slider, or tap **Fill** to crop the image to the top screen.

Whats3DS checks the video stream and available memory. The decoder still needs full-size reference frames even though the top screen is 400×240. If playback falls behind or memory runs low, the viewer can skip frames, show only keyframes or continue with audio only. In keyframe mode the picture may stay still for several seconds. If playback fails, you can retry or save a verified file. View-once and disappearing videos are excluded.

## Updates

Whats3DS checks GitHub for updates before linking your phone. Once linked, it opens your chats first and checks a few minutes later.

If a new release is available before linking, choose **Update** to download and install it or **Skip** to keep going. Later on, update from Settings or through Universal-Updater.

Reopen Whats3DS after installing. If the console can't install the CIA from the app, use FBI to install `/3ds/whats3ds/update.cia`.

## Building from source

To build locally, run `make build` with Go 1.26 and Docker. The file is saved to `build/whats3ds.3dsx`.

The build compiles [FFmpeg 8.1.4](https://ffmpeg.org/releases/ffmpeg-8.1.4.tar.xz) under LGPL 2.1 or later using `scripts/build-video.sh`. The license is included in RomFS. After building, run `sh scripts/test-video.sh` with a host C compiler and FFmpeg with libx264 to test decoding.

Run `make run` to launch it in Azahar.

Run `make cia` to also build `build/whats3ds.cia`.

## Privacy and security

Everything runs on the 3DS itself. Whats3DS uses Whatsmeow to connect directly to WhatsApp as a linked device, with end-to-end encryption for messages. There's no server of mine sitting between your console and WhatsApp.

Whats3DS keeps the latest 300 cached thumbnails per account and rebuilds older ones when you scroll back. Video previews without an embedded copy are kept. Chat history is stored unencrypted on your SD card so the app can read it locally. Anyone with access to the card may be able to read your stored messages.

The inbox, audio and notification improvements were adapted from [Pollinor1’s Whats3DS fork](https://github.com/Pollinor1/Whats3DS), including its [lid and group name changes](https://github.com/Pollinor1/Whats3DS/commit/f5f8ac15212e7df93f7194f8d39a5d30cec6a51d) under MPL 2.0.

## Troubleshooting

| What you see | What to try |
| --- | --- |
| `Could not verify the server certificate. (TLS 60)` | Close Whats3DS and open **System Settings → Other Settings → Date & Time** on your 3DS. Check the date, including the year, and the time. Correct them if needed, then reopen Whats3DS. |
| `Could not reach WhatsApp. Check the Wi-Fi connection.` | Open **System Settings → Internet Settings → Connection Settings** on your 3DS, pick your Wi-Fi connection and run **Connection Test**. Once it passes, reopen Whats3DS. |

## Bugs and suggestions

If something breaks or there's a feature you'd like to see, open an [issue](https://github.com/KaykCaputo/Whats3DS/issues).

If you're reporting a bug, please mention which 3DS model you're using and what you were doing when it happened.

## Disclosure

Bans seem rare, but the risk is not zero. WhatsApp warns that linking an account to an unofficial client can lead to a temporary or permanent ban. Use Whats3DS at your own risk. [WhatsApp Help Center](https://faq.whatsapp.com/378279804439436/)
