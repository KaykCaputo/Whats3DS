# Working on Whats3DS

Whats3DS targets the original 3DS and 3DS XL. The chat screen is native C, while the WhatsApp session runs in Go. If you're changing how something feels to use, start with the original 3DS profile in Azahar.

## Build and run

The local scripts are written for Linux. You'll need Go 1.26, Docker, Git, Make, CMake, a C compiler, Python 3, `patch`, and `flock`. Docker supplies devkitARM and the 3DS libraries. The first build takes a while because it also builds the WebAssembly translator.

```sh
make build    # Build build/whats3ds.3dsx for the Homebrew Launcher
make run      # Build and launch it with the Azahar Flatpak
make cia      # Also build build/whats3ds.cia for the HOME Menu
```

Both builds use the highest stable `vMAJOR.MINOR.MICRO` tag reachable from the current commit. To override it or build from a source archive without Git history, run `CIA_VERSION=0.2.2 make cia` with the desired version. The app and its HOME Menu package use the same value.

The launcher expects the `org.azahar_emu.Azahar` Flatpak. It keeps its SD card and settings in `build/azahar-old/`, so you can reopen the same session between builds. On Linux x86-64, CIA packaging uses `curl` and `unzip` to fetch makerom on the first run.

## Add a language

Open [assets/translations.csv](assets/translations.csv) in a spreadsheet. Keep the `source` column unchanged. The app uses it to find each label. Edit `en` to change the English wording or `pt-BR` to change the Brazilian Portuguese.

To add Spanish, for example, append an `es` column and enter `Español` in the `language_name` row. Fill in the labels you want to translate. Empty cells use English. Keep `%d` and `%08X` in the same order as the source, and keep each cell on one line within 120 UTF-8 bytes.

Save as UTF-8 CSV with commas. Run `python3 -B scripts/test-translations.py` for a quick check, then `make build` or `make cia`. Open **⋮ → Settings → Language** and tap the language name to cycle through the columns. The app saves the language code in `/3ds/whats3ds/language.txt` on the SD card.

Check short buttons and status messages on the console. The graphical UI uses the system font. The startup console drops accents and falls back to English for scripts it can't display.

## Find your way around

- `native/main.c` draws both screens and handles touch and button input.
- `cmd/consolelink/` connects the UI to the session and schedules history and media work.
- `internal/whatsapp/` handles Whatsmeow events and downloads. `internal/inbox/` stores the conversations and prepares the data shown on screen.
- `native/link/` handles the console side of SQLite, TLS, and photo decoding. Changes to Whatsmeow itself go in `scripts/whatsmeow-console.patch`. The build applies it to a fresh dependency copy.

## Check your change

For a chat UI change, open a conversation, try the action you changed, then switch chats and come back. For sync work, mention whether you tested pairing a new device or restoring a saved session. For memory issues or HOME Menu behavior, a result from an original 3DS is especially helpful.

After `make build` or `make cia`, run `make test-stress` to replay duplicate history batches and live messages while a mocked CDN stalls a photo download. The suite also checks inbox state, retries and cancellation, and repeated camera, gallery, microphone, sticker and update actions with mocked console services. Run `make test` for the regular Go and WASI tests.

The mocks leave actual WhatsApp pairing and delivery, CIA installation, and native camera, audio and HOME Menu behavior to emulator or hardware testing.

If the app crashes, copy `/3ds/whats3ds/runtime.log` from the SD card before relaunching. In a pull request, tell us what you tried, where you tried it, and what happened. Blur contact details in screenshots.
