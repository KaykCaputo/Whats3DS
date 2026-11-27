#!/bin/sh
set -eu
root=$(pwd)
rom=${1:-build/whats3ds.3dsx}
case "$rom" in
    /*) ;;
    *) rom="$root/$rom" ;;
esac
test -f "$rom" || { echo "Application not found: $rom" >&2; exit 1; }
profile="$root/build/azahar-old"
config="$profile/config/azahar-emu"
mkdir -p "$config" "$profile/data"
# Keep this lock held by the shell until Azahar exits. Never open the same
# profile manually while this launcher is running.
exec 9>"$profile/instance.lock"
flock -n 9 || { echo "Whats3DS Azahar profile is already in use." >&2; exit 1; }

# Start with the user's keyboard mappings, keeping project settings and SD data separate.
ini="$config/qt-config.ini"
defaults="$HOME/.var/app/org.azahar_emu.Azahar/config/azahar-emu/qt-config.ini"
if [ ! -e "$ini" ] && [ -f "$defaults" ]; then
    cp "$defaults" "$ini"
fi
python3 - "$ini" "${NEW_3DS:-0}" <<'PY'
import configparser
import sys
from pathlib import Path

path = Path(sys.argv[1])
config = configparser.RawConfigParser(strict=False, delimiters=("=",))
config.optionxform = str
config.read(path)
if not config.has_section("System"):
    config.add_section("System")
config["System"]["is_new_3ds"] = "true" if sys.argv[2] == "1" else "false"
config["System"][r"is_new_3ds\default"] = "false"
with path.open("w") as out:
    config.write(out, space_around_delimiters=False)
PY

flatpak run --filesystem="$root/build" --command=env org.azahar_emu.Azahar \
    XDG_CONFIG_HOME="$profile/config" XDG_DATA_HOME="$profile/data" \
    azahar "$rom"
