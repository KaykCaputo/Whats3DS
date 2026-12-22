"""Compile the UTF-8 translation sheet into read-only native tables."""
import csv
import json
import re
import sys
import unicodedata
from pathlib import Path


def compile_sheet(path):
    with path.open(encoding="utf-8-sig", newline="") as sheet:
        reader = csv.reader(sheet, strict=True)
        header = next(reader, [])
        if header[:2] != ["source", "en"]:
            raise ValueError("expected source,en followed by language codes")
        codes = header[1:]
        if len(set(c.lower() for c in codes)) != len(codes) or any(
            not re.fullmatch(r"[a-zA-Z][a-zA-Z0-9-]{0,30}", c) for c in codes
        ):
            raise ValueError("use distinct language codes such as en or pt-BR")
        rows = {}
        for row in reader:
            if not row:
                continue
            where = f"{path}:{reader.line_num}"
            if len(row) != len(header):
                raise ValueError(f"{where}: expected {len(header)} columns, got {len(row)}")
            key, *values = row
            if not key or key in rows or not values[0]:
                raise ValueError(f"{where}: missing source or English text, or duplicate source")
            if any(not cell.isprintable() or len(cell.encode()) > 120 for cell in row):
                raise ValueError(f"{where}: use a single line of up to 120 UTF-8 bytes per cell")
            if key in ("Page %d of %d", "Microphone error (%08X)"):
                tokens = re.findall(r"%08X|%d|%", key)
                if any(v and re.findall(r"%08X|%d|%", v) != tokens for v in values):
                    raise ValueError(f"{where}: preserve the placeholders in {key}")
            rows[key] = values
    names = rows.pop("language_name", [])
    if not names or not all(names):
        raise ValueError("fill in language_name for every language")

    def strings(values):
        return ", ".join(json.dumps(s, ensure_ascii=False) if s else "NULL" for s in values)

    # libctru's startup console uses a single-byte font. Keep accents in
    # the graphical UI. Fall back to English for unsupported scripts.
    def console(text):
        plain = "".join(c for c in unicodedata.normalize("NFD", text) if not unicodedata.combining(c))
        return plain if plain.isascii() else ""

    lines = [
        f"static const char *const codes[] = {{{strings(codes)}}};",
        f"static const char *const names[] = {{{strings(names)}}};",
        f"typedef struct {{ const char *source, *value[{len(codes)}], *console[{len(codes)}]; }} Translation;",
        "static const Translation translations[] = {",
    ]
    for key, values in sorted(rows.items()):
        ascii_values = [console(v) for v in values]
        lines.append(f"    {{{strings([key])}, {{{strings(values)}}}, {{{strings(ascii_values)}}}}},")
    return "\n".join(lines + ["};", ""])


if __name__ == "__main__":
    try:
        data = compile_sheet(Path(sys.argv[1]))
        Path(sys.argv[2]).write_text(data, encoding="utf-8")
    except (ValueError, csv.Error) as error:
        sys.exit(str(error))
