"""Run the documented quick starts with local stand-ins for Docker and the network."""
from pathlib import Path
import re
import subprocess
import tempfile
import unittest


ROOT = Path(__file__).resolve().parents[2]
HARNESS = r"""
if [ "$fault" = cd ]; then cd() { return 1; }; fi
curl() {
    case "$fault" in
        download) return 22 ;;
        .env|config.yaml) echo original > "$fault" ;;
    esac
    echo ok
}
openssl() { [ "$fault" != "$2" ] && echo fixture; }
docker() {
    echo "$PWD $*"
    case "$2" in
        config) [ "$fault" != config ] ;;
        logs) echo admin ;;
    esac
}
"""


class InstallDocsTest(unittest.TestCase):
    def test_quick_start(self):
        for path in ("README.md", "README.zh-CN.md", "docs/install.md", "docs/zh-CN/install.md"):
            blocks = re.findall(r"^```sh\n(.*?)^```", (ROOT / path).read_text(), re.M | re.S)
            install, = [block for block in blocks if "mkdir opscairn" in block]
            for fault in ("mkdir", "cd", "download", "-hex", "-base64", ".env", "config.yaml", "config", "none"):
                with self.subTest(path=path, fault=fault), tempfile.TemporaryDirectory() as tmp:
                    root = Path(tmp).resolve()
                    dest = root / "opscairn"
                    if fault == "mkdir":
                        dest.mkdir()
                    run = subprocess.run(["sh", "-c", HARNESS + install], cwd=root,
                                         env={"fault": fault}, capture_output=True, text=True)
                    self.assertEqual(list(root.iterdir()), [dest])
                    if fault in (".env", "config.yaml"):
                        self.assertEqual((dest / fault).read_text(), "original\n")
                    if fault == "none":
                        self.assertEqual(run.returncode, 0, run.stderr)
                        self.assertIn(f"{dest} compose up -d", run.stdout)
                        self.assertEqual((dest / ".env").stat().st_mode & 0o777, 0o600)
                    else:
                        self.assertNotEqual(run.returncode, 0)
                        self.assertNotIn("compose up", run.stdout)
