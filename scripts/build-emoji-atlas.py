"""Generate the 3DS glyph data from the Unicode emoji test list and Noto Color Emoji."""

import argparse
import struct
from pathlib import Path

from PIL import Image, ImageDraw, ImageFont


ROOT = Path(__file__).resolve().parents[1]
TILE = 16


def generate(font_path, emoji_path):
    font = ImageFont.truetype(str(font_path), 109, layout_engine=ImageFont.LAYOUT_RAQM)
    sequences = {}
    for line in emoji_path.read_text(encoding="utf-8").splitlines():
        record = line.partition("#")[0].strip()
        if not record:
            continue
        points, status = record.split(";")
        if status.strip() not in ("fully-qualified", "component"):
            continue
        text = "".join(chr(int(point, 16)) for point in points.split())
        sequences[text.replace("\ufe0f", "").encode("utf-8")] = text

    data = bytearray()
    with (ROOT / "native/link/emoji_codes.h").open("w") as header:
        header.write("#pragma once\n/* Generated from Unicode Emoji 18.0. */\n")
        header.write(f"enum {{ emoji_key_bytes = {max(map(len, sequences))} }};\n")
        header.write("static const char *const emoji_keys[] = {\n")
        for key, text in sorted(sequences.items()):
            header.write('    "' + "".join(f"\\x{value:02x}" for value in key) + '",\n')
            data.extend(rasterize(font, text))
        header.write("};\n")
        header.write("static const char *const emoji_sequences[] = {\n")
        for _, text in sorted(sequences.items()):
            header.write('    "' + "".join(f"\\x{value:02x}" for value in text.encode("utf-8")) + '",\n')
        header.write("};\n")
    (ROOT / "assets/emoji/atlas.rgba4").write_bytes(data)


def rasterize(font, text):
    left, top, right, bottom = font.getbbox(text)
    glyph = Image.new("RGBA", (right - left, bottom - top))
    ImageDraw.Draw(glyph).text((-left, -top), text, font=font, embedded_color=True)
    bounds = glyph.getbbox()
    if bounds is None:
        raise ValueError(f"{text!r} has no rendered glyph")
    glyph = glyph.crop(bounds)
    glyph.thumbnail((TILE - 2, TILE - 2), Image.LANCZOS)
    tile = Image.new("RGBA", (TILE, TILE))
    tile.paste(glyph, ((TILE - glyph.width) // 2, (TILE - glyph.height) // 2))
    data = bytearray(TILE * TILE * 2)
    for y in range(TILE):
        for x in range(TILE):
            r, g, b, a = (component >> 4 for component in tile.getpixel((x, y)))
            morton = sum((((x >> bit) & 1) | (((y >> bit) & 1) << 1)) << (2 * bit) for bit in range(3))
            block = (y // 8) * 2 + x // 8
            struct.pack_into("<H", data, (block * 64 + morton) * 2, (r << 12) | (g << 8) | (b << 4) | a)
    return data


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("font", type=Path)
    parser.add_argument("emoji_test", type=Path)
    args = parser.parse_args()
    generate(args.font, args.emoji_test)
