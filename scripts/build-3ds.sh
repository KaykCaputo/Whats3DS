#!/bin/sh
set -eu
cd "$(dirname "$0")/.."
root=$(pwd)
jobs=${JOBS:-4}
package=${1:-3dsx}
. ./scripts/build-version.sh
echo "Building Whats3DS v$CIA_VERSION"
rev=ff9178509f278e7e958fb0850adabd1bdac1fc2a
tools=build/tools
mkdir -p "$tools" build/sqlite3
# Keep the generated C sources and their ARM objects from the same WASM build.
exec 9>build/link-build.lock
flock 9
go mod download
if [ ! -d "$tools/w2c2/.git" ]; then
    git clone --quiet https://github.com/turbolent/w2c2 "$tools/w2c2"
    git -C "$tools/w2c2" checkout --quiet "$rev"
fi
[ "$(git -C "$tools/w2c2" rev-parse HEAD)" = "$rev" ] || {
    echo "Expected w2c2 revision $rev in $tools/w2c2." >&2
    exit 1
}
cmake -S "$tools/w2c2/w2c2" -B build/w2c2-host
cmake --build build/w2c2-host --target w2c2 -j "$jobs"

# WASI Preview 1 defines EHOSTUNREACH but has no EHOSTDOWN errno.
util=$(go list -m -f '{{.Dir}}' go.mau.fi/util)
compat="$root/build/tools/$(basename "$util")-wasip1"
if [ ! -f "$compat/.ready" ]; then
    mkdir -p "$compat"
    cp -R "$util/." "$compat/"
    chmod -R u+w "$compat"
    sed -i '/errno == syscall.EHOSTDOWN ||/d' "$compat/exhttp/networkerror.go"
    touch "$compat/.ready"
fi
# Apply the console's receive and history budgets without editing the Go cache.
meow=$(go list -m -f '{{.Dir}}' go.mau.fi/whatsmeow)
meow_console="$root/build/tools/$(basename "$meow")-console"
meow_patch="$root/scripts/whatsmeow-console.patch"
if [ ! -f "$meow_console/.console.patch" ] || ! cmp -s "$meow_patch" "$meow_console/.console.patch"; then
    meow_stage=$(mktemp -d "$root/build/tools/whatsmeow-console.XXXXXX")
    cp -R "$meow/." "$meow_stage/"
    chmod -R u+w "$meow_stage"
    patch -d "$meow_stage" -p1 --batch < "$meow_patch"
    cp "$meow_patch" "$meow_stage/.console.patch"
    rm -rf "$meow_console"
    mv "$meow_stage" "$meow_console"
fi
signal=$(go list -m -f '{{.Dir}}' go.mau.fi/libsignal)
signal_console="$root/build/tools/$(basename "$signal")-console"
signal_patch="$root/scripts/libsignal-console.patch"
if [ ! -f "$signal_console/.console.patch" ] || ! cmp -s "$signal_patch" "$signal_console/.console.patch"; then
    signal_stage=$(mktemp -d "$root/build/tools/libsignal-console.XXXXXX")
    cp -R "$signal/." "$signal_stage/"
    chmod -R u+w "$signal_stage"
    patch -d "$signal_stage" -p1 --batch < "$signal_patch"
    cp "$signal_patch" "$signal_stage/.console.patch"
    rm -rf "$signal_console"
    mv "$signal_stage" "$signal_console"
fi
cp go.mod build/wasi.mod
cp go.sum build/wasi.sum
go mod edit -modfile=build/wasi.mod "-replace=go.mau.fi/util=$compat" "-replace=go.mau.fi/whatsmeow=$meow_console" "-replace=go.mau.fi/libsignal=$signal_console"
GOFIPS140=v1.0.0 GOOS=wasip1 GOARCH=wasm CGO_ENABLED=0 go build -modfile=build/wasi.mod \
    -gcflags='go.mau.fi/whatsmeow/...=-l' -gcflags='google.golang.org/protobuf/...=-l' \
    -trimpath -ldflags="-s -w -X main.appVersion=$CIA_VERSION" -o build/link-next.wasm ./cmd/consolelink
if ! cmp -s build/link-next.wasm build/link.wasm || [ ! -f build/link-c/.packed ] || [ scripts/pack-link.py -nt build/link-c/.packed ]; then
    rm -rf build/link-c-next
    mkdir -p build/link-c-next
    # w2c2 derives C identifiers and data filenames from the input basename.
    # Keep the stable module name "link" even in the staging directory.
    mv build/link-next.wasm build/link-c-next/link.wasm
    build/w2c2-host/w2c2 -t "$jobs" -f 150 -d gnu-ld build/link-c-next/link.wasm build/link-c-next/link.c
    python3 scripts/pack-link.py build/link-c-next
    mv build/link-c-next/link.wasm build/link.wasm
    rm -rf build/link-c
    mv build/link-c-next build/link-c
    touch build/link-c/.packed
else
    rm build/link-next.wasm
fi
sqlite=$(go list -m -f '{{.Dir}}' github.com/mattn/go-sqlite3)
for ext in c h; do
    cmp -s "$sqlite/sqlite3-binding.$ext" "build/sqlite3/sqlite3-binding.$ext" || cp "$sqlite/sqlite3-binding.$ext" "build/sqlite3/sqlite3-binding.$ext"
done
image=${SDK_IMAGE:-devkitpro/devkitarm@sha256:116afba8df8453961de2936ffab20dd441edf4d682856c1ec8b0e53d7ed0bbf5}
webp="$tools/libwebp-1.6.0"
if [ ! -f "$webp/configure" ]; then
    if [ ! -f "$webp.tar.gz" ]; then
        curl -fsSL https://storage.googleapis.com/downloads.webmproject.org/releases/webp/libwebp-1.6.0.tar.gz -o "$webp.tar.gz.next"
        mv "$webp.tar.gz.next" "$webp.tar.gz"
    fi
    printf '%s  %s\n' e4ab7009bf0629fd11982d4c2aa83964cf244cffba7347ecd39019a9e38c4564 "$webp.tar.gz" | sha256sum -c -
    tar -xzf "$webp.tar.gz" -C "$tools"
fi
ffmpeg="$tools/ffmpeg-8.1.4"
if ! cmp -s scripts/ffmpeg-console.patch "$ffmpeg/.console.patch"; then
    if [ ! -f "$ffmpeg.tar.xz" ]; then
        curl -fsSL https://ffmpeg.org/releases/ffmpeg-8.1.4.tar.xz -o "$ffmpeg.tar.xz.next"
        mv "$ffmpeg.tar.xz.next" "$ffmpeg.tar.xz"
    fi
    printf '%s  %s\n' 8155bdaf6640bfcec206d543a152832d1737a225eb64edf7d9e4f912f0f04bac "$ffmpeg.tar.xz" | sha256sum -c -
    tar -xJf "$ffmpeg.tar.xz" -C "$tools"
    patch -d "$ffmpeg" -p1 --batch < scripts/ffmpeg-console.patch
    cp scripts/ffmpeg-console.patch "$ffmpeg/.console.patch"
fi
if [ "${DOCKER_SUDO:-0}" = 1 ]; then
    set -- sudo docker
else
    set -- docker
fi
"$@" run --rm -u "$(id -u):$(id -g)" -v "$root:/src" -w /src "$image" make -j"$jobs" -f native/link/Makefile package

if [ "$package" = cia ]; then
    ./scripts/package-cia.sh
fi
