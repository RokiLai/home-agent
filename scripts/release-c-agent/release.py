#!/usr/bin/env python3
"""Plan independent C agent releases and validate their assets."""
import hashlib
import json
import os
from pathlib import Path, PurePosixPath
import re
import subprocess
import sys

CATALOG = "scripts/release-c-agent/targets.json"
PLATFORM = re.compile(r"[a-z0-9][a-z0-9-]*")
VERSION = re.compile(r"[0-9]+\.[0-9]+\.[0-9]+")
ASSET = re.compile(r"[A-Za-z0-9][A-Za-z0-9_.-]*")


def git(*args):
    return subprocess.check_output(["git", *args], text=True)


def read_version(config, read):
    path = PurePosixPath(config["version_file"])
    if path.is_absolute() or ".." in path.parts:
        raise ValueError(f"invalid version file: {path}")
    matches = re.findall(config["version_pattern"], read(str(path)), flags=re.MULTILINE)
    if len(matches) != 1 or not isinstance(matches[0], str) or not VERSION.fullmatch(matches[0]):
        raise ValueError(f"expected a single semantic version in {path}")
    return matches[0]


def asset_names(config):
    names = config["assets"]
    if not names or len(names) != len(set(names)) or any(
        not ASSET.fullmatch(name) or name.endswith(".sha256") for name in names
    ):
        raise ValueError("expected unique release asset filenames")
    return names


def plan(base):
    base = git("rev-parse", "--verify", "--end-of-options", f"{base}^{{commit}}").strip()
    previous = {}
    if git("ls-tree", "--name-only", base, "--", CATALOG).strip():
        previous = json.loads(git("show", f"{base}:{CATALOG}"))
    current = json.loads(Path(CATALOG).read_text(encoding="utf-8"))
    matrix = []
    for platform, config in sorted(current.items()):
        if not PLATFORM.fullmatch(platform):
            raise ValueError(f"invalid platform: {platform}")
        asset_names(config)
        builder = PurePosixPath(config["builder"])
        if builder.is_absolute() or ".." in builder.parts or not Path(builder).is_file():
            raise ValueError(f"invalid builder: {builder}")
        version = read_version(config, lambda path: Path(path).read_text(encoding="utf-8"))
        if platform in previous:
            old = read_version(previous[platform], lambda path: git("show", f"{base}:{path}"))
            if version == old:
                continue
        matrix.append(dict(config, platform=platform, version=version, tag=f"agent-{platform}-v{version}"))
    return {"include": matrix}


def validate(directory, config, seal):
    names = asset_names(config)
    checksums = {f"{name}.sha256" for name in names}
    expected = set(names) if seal else set(names) | checksums
    if {path.name for path in directory.iterdir()} != expected:
        raise ValueError("release directory does not contain exactly the expected assets")
    for name in names:
        asset = directory / name
        checksum = directory / f"{name}.sha256"
        if not asset.is_file() or asset.is_symlink() or asset.stat().st_size == 0:
            raise ValueError(f"invalid release asset: {asset}")
        digest = hashlib.sha256()
        with asset.open("rb") as stream:
            for block in iter(lambda: stream.read(1024 * 1024), b""):
                digest.update(block)
        line = f"{digest.hexdigest()}  {name}\n"
        if seal:
            checksum.write_bytes(line.encode("ascii"))
        elif not checksum.is_file() or checksum.is_symlink() or checksum.read_bytes() != line.encode("ascii"):
            raise ValueError(f"invalid checksum: {checksum}")


def main():
    command, argument = sys.argv[1:]
    if command == "plan":
        print(json.dumps(plan(argument), separators=(",", ":")))
    elif command in {"seal", "verify"}:
        validate(Path(argument), json.loads(os.environ["C_AGENT_TARGET"]), seal=command == "seal")
    else:
        raise ValueError(f"unknown command: {command}")


if __name__ == "__main__":
    try:
        main()
    except (KeyError, OSError, ValueError, subprocess.CalledProcessError) as error:
        sys.exit(str(error))
