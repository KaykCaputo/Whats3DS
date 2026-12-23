# Sourced by both build entry points. Resolve once so the embedded app and
# HOME Menu package use the same version even if tags change during a build.
version_pattern='(0|[1-9][0-9]?)(\.(0|[1-9][0-9]?)){2}'
if [ -z "${CIA_VERSION:-}" ]; then
    tag=$(git tag --merged HEAD --sort=-version:refname --list 'v*' 2>/dev/null |
        grep -E "^v${version_pattern}$" | head -n 1)
    if [ -z "$tag" ]; then
        echo "No reachable release tag. Fetch the Git history and tags or set CIA_VERSION=major.minor.micro." >&2
        exit 1
    fi
    CIA_VERSION=${tag#v}
fi

case "$CIA_VERSION" in
    *[!0-9.]*) echo "CIA_VERSION must contain only digits and dots." >&2; exit 1 ;;
esac
if ! printf '%s\n' "$CIA_VERSION" | grep -Eq "^${version_pattern}$"; then
    echo "CIA_VERSION must be a major.minor.micro version." >&2
    exit 1
fi
export CIA_VERSION
