#!/usr/bin/env python3
"""Collect notices from the Go modules and frontend packages embedded in Foreman."""
import json
import pathlib
import re
import shutil
import subprocess
import sys

destination = pathlib.Path(sys.argv[1])
destination.mkdir(parents=True, exist_ok=True)
notice_names = re.compile(r"^(licen[cs]e|copying|notice|copyright)([._-].*)?$", re.I)
entries = []


def collect(name, directory):
    safe = name.replace("/", "_").replace("@", "_")
    files = [p for p in directory.iterdir() if p.is_file() and notice_names.match(p.name)]
    if not files:
        return
    target = destination / safe
    target.mkdir(exist_ok=True)
    for file in files:
        output = target / file.name
        if output.exists():
            output.chmod(0o644)
        shutil.copyfile(file, output)
        output.chmod(0o644)
    entries.append(name + " (" + safe + ")")


output = subprocess.check_output(["go", "list", "-m", "-json", "all"], text=True)
decoder = json.JSONDecoder()
while output.strip():
    output = output.lstrip()
    module, offset = decoder.raw_decode(output)
    output = output[offset:]
    if module.get("Main") or not module.get("Dir"):
        continue
    collect(module["Path"] + "@" + module.get("Version", ""), pathlib.Path(module["Dir"]))
go_root = pathlib.Path(subprocess.check_output(["go", "env", "GOROOT"], text=True).strip())
collect("Go standard library", go_root)
lock = pathlib.Path("web/package-lock.json")
if lock.is_file():
    for relative, package in json.loads(lock.read_text()).get("packages", {}).items():
        if not relative.startswith("node_modules/"):
            continue
        directory = pathlib.Path("web") / relative
        if not directory.is_dir() or not (directory / "package.json").is_file():
            continue
        data = json.loads((directory / "package.json").read_text())
        collect(data.get("name", directory.name) + "@" + data.get("version", ""), directory)
(destination.parent / "THIRD_PARTY_NOTICES").write_text(
    "Notices collected from dependencies included in the Foreman build.\n"
    "Foreman 3 licensing remains pending; this list does not grant rights to Foreman.\n\n"
    + "\n".join(sorted(entries))
    + "\n"
)
