#!/bin/sh
set -eu
resolver=$(dirname "$(realpath "$0")")/build-version.sh
repo=$(mktemp -d)
trap 'rm -rf "$repo"' EXIT
cd "$repo"
unset CIA_VERSION
resolve() {
    sh -eu -c '. "$1"; echo "$CIA_VERSION"' sh "$resolver"
}

git init -q
git config user.name Test
git config user.email test@example.invalid
git config commit.gpgSign false
git config tag.gpgSign false
git commit -q --allow-empty -m base
if resolve 2>/dev/null; then
    echo "Expected a missing-tag error" >&2
    exit 1
fi
test "$(CIA_VERSION=1.2.3 resolve)" = 1.2.3
git tag v0.2.9
git tag v0.2.10
git tag v1.0.0-rc1
git tag v2.0.0.extra
git commit -q --allow-empty -m future
git tag v1.0.0
git checkout -q --detach HEAD^
test "$(resolve)" = 0.2.10
test "$(CIA_VERSION=1.0.0 resolve)" = 1.0.0
if CIA_VERSION=bad resolve 2>/dev/null; then
    echo "Expected an invalid override error" >&2
    exit 1
fi
