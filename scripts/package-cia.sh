#!/bin/sh
set -eu

version=${CIA_VERSION:-0.1.5}
if ! printf '%s\n' "$version" | grep -Eq '^(0|[1-9][0-9]?)(\.(0|[1-9][0-9]?)){2}$'; then
    echo "CIA_VERSION must be a major.minor.micro version." >&2
    exit 1
fi
major=${version%%.*}
micro=${version##*.}
minor=${version%.*}
minor=${minor#*.}
if [ "$major" -gt 63 ] || [ "$minor" -gt 63 ] || [ "$micro" -gt 15 ]; then
    echo "CIA version components must fit in 6, 6 and 4 bits." >&2
    exit 1
fi

makerom=${MAKEROM:-build/tools/makerom-v0.18.3}
if [ ! -x "$makerom" ] && [ -z "${MAKEROM:-}" ]; then
    if [ "$(uname -s)/$(uname -m)" != Linux/x86_64 ]; then
        echo "Set MAKEROM to the path of a native Project CTR makerom executable." >&2
        exit 1
    fi
    mkdir -p "$(dirname "$makerom")"
    stage=$(mktemp -d build/tools/makerom.XXXXXX)
    trap 'rm -f "$stage/makerom.zip" "$stage/makerom"; rmdir "$stage"' EXIT
    curl -fsSL https://github.com/3DSGuy/Project_CTR/releases/download/makerom-v0.18.3/makerom-v0.18.3-ubuntu_x86_64.zip -o "$stage/makerom.zip"
    printf '%s  %s\n' 6f36f77946742d2b8286a92d887e845e06d430998ed4a9c4856d8ea2d4eebd6f "$stage/makerom.zip" | sha256sum -c -
    unzip -p "$stage/makerom.zip" makerom > "$stage/makerom"
    chmod +x "$stage/makerom"
    mv "$stage/makerom" "$makerom"
fi

# Bannertool packs assets/home-menu-banner.png and a silent WAV into this
# CBMD so the HOME Menu can load the title's banner before launching it.
"$makerom" -f cia -o build/whats3ds-next.cia -target t \
    -rsf native/whats3ds.rsf -DROMFS=build/link-c/romfs \
    -elf build/whats3ds.elf -icon build/whats3ds.smdh \
    -banner assets/home-menu-banner.bnr \
    -major "$major" -minor "$minor" -micro "$micro"
mv build/whats3ds-next.cia build/whats3ds.cia
