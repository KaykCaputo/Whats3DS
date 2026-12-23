"""Compile the real native lookup code and run it against a temporary SD card."""
import csv
import ctypes
import os
import re
import subprocess
import tempfile
import unittest
from pathlib import Path

from translations import compile_sheet

ROOT = Path(__file__).resolve().parents[1]
SHEET = ROOT / "assets/translations.csv"


class Translations(unittest.TestCase):
    def setUp(self):
        with SHEET.open(encoding="utf-8-sig", newline="") as sheet:
            self.rows = list(csv.reader(sheet))
        self.rows = [row for row in self.rows if row]
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.dir = Path(self.temp.name)

    def generate(self):
        path = self.dir / "translations.csv"
        with path.open("w", encoding="utf-8", newline="") as sheet:
            csv.writer(sheet).writerows(self.rows)
        (self.dir / "translations.inc").write_text(compile_sheet(path), encoding="utf-8")

    def test_catalog(self):
        self.generate()
        keys = {row[0] for row in self.rows}
        for path in ("native/main.c", "native/link/host.c", "native/link/language.c"):
            code = (ROOT / path).read_text()
            for key in re.findall(r'\b(?:console_)?tr\("([^"]+)"\)', code):
                self.assertIn(key, keys, path)

    def test_invalid_entries(self):
        for row in self.rows:
            if row[0] == "Page %d of %d":
                row[1] = "Page %s"
                with self.assertRaisesRegex(ValueError, "placeholders"):
                    self.generate()
                row[1] = row[0]
        self.rows.append(self.rows[-1])
        with self.assertRaisesRegex(ValueError, "duplicate"):
            self.generate()

    def test_extra_language(self):
        # Add a partial translation with a comma and quotes, like a spreadsheet export.
        extra = {"source": "xx", "language_name": "Test", "Settings": 'Test, "settings"'}
        for row in self.rows:
            row.append(extra.get(row[0], ""))
        labels = {row[0]: row for row in self.rows}
        column = self.rows[0].index("pt-BR")

        def translated(key):
            return (labels[key][column] or labels[key][1]).encode()

        english = labels["language_name"][1].encode()
        self.generate()
        lib = self.dir / "language.so"
        subprocess.run(["cc", "-std=c11", "-Wall", "-Werror", "-shared", "-fPIC",
                        "-I", self.dir, ROOT / "native/link/language.c", "-o", lib], check=True)
        api = ctypes.CDLL(str(lib))
        for func in (api.tr, api.console_tr, api.language_name, api.media_text):
            func.restype = ctypes.c_char_p
        api.language_step.restype = ctypes.c_bool
        self.addCleanup(os.chdir, Path.cwd())
        os.chdir(self.dir)
        path = Path("sdmc:/3ds/whats3ds/language.txt")
        path.parent.mkdir(parents=True)
        api.language_load()
        self.assertEqual(api.language_name(), english)
        pt = column - 1
        for _ in range(pt):
            self.assertTrue(api.language_step(1))
        self.assertEqual(path.read_text(), "pt-BR")
        for key in labels:
            if key not in ("source", "language_name"):
                self.assertEqual(api.tr(key.encode()), translated(key), key)
        self.assertTrue(api.console_tr(b"Settings").isascii())
        out = ctypes.create_string_buffer(256)
        api.translate_status(out, len(out), b"Last batch received 12s ago")
        self.assertEqual(out.value, translated("Last batch received %ds ago") % 12)
        api.translate_status(out, len(out), b"Page 2 of 10")
        self.assertEqual(out.value, translated("Page %d of %d") % (2, 10))
        api.translate_status(out, len(out), b"Microphone error (ABCD1234)")
        self.assertEqual(out.value, translated("Microphone error (%08X)") % 0xABCD1234)
        self.assertEqual(api.media_text(b"[Image] Settings", out, len(out)), translated("[Image]") + b" Settings")
        self.assertEqual(api.media_text(b"Settings", out, len(out)), b"Settings")
        self.assertEqual(api.tr(b"Unknown"), b"Unknown")
        path.write_text("en")
        api.language_load()
        self.assertEqual(api.language_name(), english)
        path.write_text("pt-BR")
        api.language_load()
        self.assertEqual(api.language_name(), translated("language_name"))
        for _ in range(len(self.rows[0]) - 2 - pt):
            self.assertTrue(api.language_step(1))
        self.assertEqual(api.tr(b"Settings"), b'Test, "settings"')
        self.assertEqual(api.tr(b"Cancel"), labels["Cancel"][1].encode())
        self.assertTrue(api.language_step(1))
        self.assertEqual(api.language_name(), english)
        self.assertTrue(api.language_step(-1))
        self.assertEqual(api.language_name(), b"Test")
        path.write_text("removed-locale")
        api.language_load()
        self.assertEqual(api.language_name(), english)


if __name__ == "__main__":
    unittest.main()
