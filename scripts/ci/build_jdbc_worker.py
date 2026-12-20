#!/usr/bin/env python3
"""Compile our Java protocol worker; do not resolve POMs or download drivers."""

import argparse
import hashlib
import json
import os
from pathlib import Path
import shutil
import subprocess
import tempfile


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--output", type=Path, required=True)
    parser.add_argument("--java-home", type=Path)
    parser.add_argument("--test", action="store_true", help="Run application-only Java lifecycle tests")
    args = parser.parse_args()
    repository = Path(__file__).resolve().parents[2]
    sources = sorted((repository / "controlplane/jdbc-worker/src/main/java").rglob("*.java"))
    javac = str(args.java_home / "bin/javac") if args.java_home else shutil.which("javac")
    jar = str(args.java_home / "bin/jar") if args.java_home else shutil.which("jar")
    if not javac or not jar:
        parser.error("A JDK 11 or newer is required to build the worker")
    output = args.output.resolve()
    output.parent.mkdir(parents=True, exist_ok=True)
    with tempfile.TemporaryDirectory(prefix="opscairn-jdbc-build-") as temporary:
        classes = Path(temporary) / "classes"
        classes.mkdir()
        subprocess.run([javac, "--release", "11", "-Xlint:all", "-d", str(classes), *map(str, sources)], check=True)
        pending = Path(temporary) / "worker.jar"
        subprocess.run([jar, "--create", "--file", str(pending), "-C", str(classes), "."], check=True)
        if args.test:
            java = str(args.java_home / "bin/java") if args.java_home else shutil.which("java")
            if not java:
                parser.error("Java is required to run worker tests")
            tests = sorted((repository / "controlplane/jdbc-worker/src/test/java").rglob("*.java"))
            test_classes = Path(temporary) / "test-classes"
            test_classes.mkdir()
            subprocess.run([javac, "--release", "11", "-Xlint:all", "-cp", str(classes), "-d", str(test_classes), *map(str, tests)], check=True)
            subprocess.run([java, "-cp", str(classes) + os.pathsep + str(test_classes), "io.github.naluoxi.opscairn.jdbc.WorkerTests"], check=True)
        shutil.copyfile(pending, output)
    checksum = hashlib.sha256(output.read_bytes()).hexdigest()
    output.with_suffix(output.suffix + ".sha256").write_text(checksum + "\n")
    print(json.dumps({"artifact": str(output), "sha256": checksum}))


if __name__ == "__main__":
    main()
