"""Generate or verify the Go notices shipped with OpsCairn binaries."""
import argparse
from collections import defaultdict
from functools import lru_cache
import os
from pathlib import Path
import re
import subprocess
import tempfile


# Include copyright and additional-license notices associated with packages in
# the actual build. Some modules keep their inherited texts in a LICENSES tree.
NOTICE_NAME = re.compile(r"(?:licen[cs]es?|copying|copyright|notice|patents|authors)(?:$|[-_.])", re.I)
PROJECT_MODULES = {f"github.com/naluoxi/opscairn/{name}" for name in ("proto", "agent", "controlplane", "sandbox")}
PACKAGE_FORMAT = (
    "{{if .Module}}{{.Module.Path}}|{{.Module.Version}}|{{.Module.Dir}}|"
    "{{if .Module.Replace}}replaced{{end}}{{end}}|{{.Dir}}"
)


@lru_cache(maxsize=None)
def local_notices(directory):
    paths = set()
    for candidate in directory.iterdir():
        if not NOTICE_NAME.match(candidate.name) or candidate.suffix == ".go":
            continue
        if candidate.is_file():
            paths.add(candidate)
        elif candidate.is_dir() and candidate.name.lower() in ("licenses", "licences"):
            paths.update(path for path in candidate.rglob("*") if path.is_file())
    return paths


def source_url(module, version):
    # Go's module proxy encodes capitals as an exclamation mark + lowercase.
    def escape(value):
        return re.sub("[A-Z]", lambda match: "!" + match[0].lower(), value)
    return f"https://proxy.golang.org/{escape(module)}/@v/{escape(version)}.zip"


def go_notices(product, targets):
    package = {"agent": "agent/cmd/agent", "panel": "controlplane/cmd/controlplane",
               "sandbox": "sandbox/cmd/connector"}[product]
    go_version, go_root = subprocess.check_output(
        ["go", "env", "GOVERSION", "GOROOT"], text=True,
    ).splitlines()
    toolchain = (f"Go {go_version}", f"https://go.dev/dl/{go_version}.src.tar.gz")
    texts = defaultdict(set)
    package_records = set()
    for goos, goarch, goarm in targets:
        env = dict(os.environ, CGO_ENABLED="0", GOOS=goos, GOARCH=goarch, GOARM=goarm)
        packages = subprocess.check_output(
            ["go", "list", "-mod=readonly", "-deps", "-f", PACKAGE_FORMAT, f"./{package}",
             *(["./sandbox/cmd/egress"] if product == "sandbox" else [])],
            text=True, env=env,
        )
        package_records.update(packages.splitlines())

    for record in sorted(package_records):
        fields = record.split("|")
        if len(fields) == 2 and not fields[0]:
            owner, root = toolchain, Path(go_root)
        else:
            module, version, module_dir, replaced, _ = fields
            if module in PROJECT_MODULES:
                continue
            if replaced or not version:
                raise ValueError(f"Review the source and notices for replaced/unversioned module {module}")
            owner = (f"{module} {version}", source_url(module, version))
            root = Path(module_dir)
        directory = Path(fields[-1])
        directory.relative_to(root)
        while True:
            texts[owner].update((path.relative_to(root).as_posix(), path) for path in local_notices(directory))
            if directory == root:
                break
            directory = directory.parent

    sections = defaultdict(list)
    index = []
    for (component, source), files in sorted(texts.items()):
        if not any(re.match(r"^(licen[cs]e|copying)(?:$|[-_.])", name, re.I) for name, _ in files):
            raise ValueError(f"Missing upstream license for {component}")
        index.extend([component, "Source: " + source])
        for name, path in sorted(files):
            content = path.read_text(encoding="utf-8-sig").rstrip()
            if not content:
                raise ValueError(f"Empty notice in {component}: {name}")
            sections[content].append(f"{component} — {name}")

    lines = [
        f"OpsCairn {product} | Go third-party notices",
        "Compiled package dependencies across the supported build targets (CGO_ENABLED=0).",
        "Targets: " + ", ".join(f"{system}/{arch}{'v' + arm if arm else ''}" for system, arch, arm in targets),
        "Source archives are identified by the toolchain version or the exact Go module version.",
        "Identical license/attribution texts are printed once, with every corresponding component named.",
        "", "Components and source archives", "------------------------------", *index,
    ]
    for content, labels in sorted(sections.items(), key=lambda item: item[1][0]):
        lines.extend(["", "=" * 72, *labels, "", content])
    return "\n".join(lines) + "\n"


def write_notices(product, targets, output_directory, *, check=False):
    destination = output_directory / f"{product}.txt"
    result = go_notices(product, targets).encode("utf-8")
    if check:
        if not destination.is_file() or destination.read_bytes() != result:
            raise ValueError(f"Missing or outdated Go notices: {destination}")
        return destination
    output_directory.mkdir(parents=True, exist_ok=True)
    with tempfile.TemporaryDirectory(dir=output_directory) as temporary:
        staged = Path(temporary) / destination.name
        staged.write_bytes(result)
        staged.chmod(0o644)
        staged.replace(destination)
    return destination


def main():
    from agent_package import AGENT_TARGETS, PANEL_TARGETS

    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--product", choices=("agent", "panel", "sandbox", "all"), default="all")
    parser.add_argument("--output", type=Path, default=Path("dist/licenses"))
    parser.add_argument("--check", action="store_true", help="compare the output with the current build inputs")
    args = parser.parse_args()
    for product, targets in [("agent", AGENT_TARGETS), ("panel", PANEL_TARGETS), ("sandbox", PANEL_TARGETS)]:
        if args.product in (product, "all"):
            try:
                destination = write_notices(product, targets, args.output, check=args.check)
            except ValueError as err:
                parser.exit(1, f"{err}\n")
            print(f"{destination}: {len(targets)} target(s)")


if __name__ == "__main__":
    main()
