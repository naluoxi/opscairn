"""Embedded console staging checks for D109."""

import tempfile
import unittest
from pathlib import Path

from web_assets import clean, embedded_web_console, sync


def make_build(root):
    build = root / "dist"
    (build / "assets").mkdir(parents=True)
    (build / "index.html").write_text("<!doctype html><div id=\"app\"></div>")
    (build / "assets" / "index-abc.js").write_text("console.log('console')")
    (build / "assets" / "font.woff2").write_bytes(b"wOF2")
    return build


class WebAssetsTest(unittest.TestCase):
    def test_sync_copies_build_and_keeps_placeholder(self):
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary)
            build = make_build(root)
            target = root / "webconsole"
            target.mkdir()
            (target / ".gitkeep").write_text("")

            sync(build, target)

            self.assertTrue((target / "index.html").is_file())
            self.assertEqual((target / "assets" / "font.woff2").read_bytes(), b"wOF2")
            self.assertTrue((target / ".gitkeep").is_file())

            clean(target)

            self.assertEqual(sorted(path.name for path in target.iterdir()), [".gitkeep"])

    def test_sync_replaces_stale_assets(self):
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary)
            build = make_build(root)
            target = root / "webconsole"
            target.mkdir()
            (target / "assets").mkdir()
            (target / "assets" / "index-old.js").write_text("stale")

            sync(build, target)

            names = sorted(path.name for path in (target / "assets").iterdir())
            self.assertEqual(names, ["font.woff2", "index-abc.js"])

    def test_sync_requires_built_index(self):
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary)
            (root / "dist" / "assets").mkdir(parents=True)
            with self.assertRaises(FileNotFoundError):
                sync(root / "dist", root / "webconsole")
            self.assertFalse((root / "webconsole").exists())

    def test_context_manager_restores_previous_state(self):
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary)
            build = make_build(root)
            target = root / "webconsole"
            target.mkdir()
            (target / ".gitkeep").write_text("")

            with embedded_web_console(build, target):
                self.assertTrue((target / "index.html").is_file())

            self.assertEqual(sorted(path.name for path in target.iterdir()), [".gitkeep"])


if __name__ == "__main__":
    unittest.main()
