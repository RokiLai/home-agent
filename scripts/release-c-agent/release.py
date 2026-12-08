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
VERSION = re.compile(r"(?:0|[1-9][0-9]*)\.(?:0|[1-9][0-9]*)\.(?:0|[1-9][0-9]*)")
ASSET = re.compile(r"[A-Za-z0-9][A-Za-z0-9_.-]*")
BUILD_ID = re.compile(r"[A-Za-z0-9][A-Za-z0-9_.-]*")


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
    if (
        not isinstance(names, list)
        or not names
        or len(names) != len(set(names))
        or any(not isinstance(name, str) or not ASSET.fullmatch(name) or name.endswith(".sha256") for name in names)
    ):
        raise ValueError("expected unique release asset filenames")
    return names


def build_shards(config):
    assets = asset_names(config)
    if "builds" not in config:
        return [{"id": "all", "assets": list(assets)}]
    raw = config["builds"]
    if not isinstance(raw, list) or not raw:
        raise ValueError("expected non-empty builds list")
    seen_ids = set()
    seen_assets = set()
    shards = []
    for item in raw:
        if not isinstance(item, dict):
            raise ValueError("expected build shard object")
        shard_id = item.get("id")
        if not isinstance(shard_id, str) or not BUILD_ID.fullmatch(shard_id):
            raise ValueError(f"invalid build shard id: {shard_id!r}")
        if shard_id in seen_ids:
            raise ValueError(f"duplicate build shard id: {shard_id}")
        seen_ids.add(shard_id)
        shard_assets = asset_names(item)
        overlap = seen_assets & set(shard_assets)
        if overlap:
            raise ValueError(f"overlapping build shard assets: {sorted(overlap)}")
        seen_assets.update(shard_assets)
        shards.append({"id": shard_id, "assets": list(shard_assets)})
    if seen_assets != set(assets):
        raise ValueError("build shard assets must exactly match platform assets")
    return shards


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
        build_shards(config)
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


def expand_builds(matrix):
    shards = []
    for entry in matrix.get("include", []):
        for shard in build_shards(entry):
            item = {key: value for key, value in entry.items() if key != "builds"}
            item["build"] = shard["id"]
            item["assets"] = shard["assets"]
            shards.append(item)
    return {"include": shards}


def filter_existing(matrix, existing_tags):
    existing = set(existing_tags)
    return {
        "include": [
            entry for entry in matrix.get("include", [])
            if entry.get("tag") not in existing
        ]
    }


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
    if len(sys.argv) < 2:
        raise ValueError("missing subcommand")
    command, *args = sys.argv[1:]
    if command == "plan":
        if len(args) != 1:
            raise ValueError("usage: plan <base_sha>")
        print(json.dumps(plan(args[0]), separators=(",", ":")))
    elif command in {"seal", "verify"}:
        if len(args) != 1:
            raise ValueError(f"usage: {command} <directory>")
        validate(Path(args[0]), json.loads(os.environ["C_AGENT_TARGET"]), seal=command == "seal")
    elif command == "shards":
        if args:
            raise ValueError("usage: shards")
        raw_matrix = os.environ.get("C_AGENT_MATRIX") or sys.stdin.read()
        print(json.dumps(expand_builds(json.loads(raw_matrix)), separators=(",", ":")))
    elif command == "filter":
        if len(args) > 1:
            raise ValueError("usage: filter [tags]")
        raw_tags = args[0] if args else os.environ.get("SKIP_TAGS", "")
        existing_tags = {tag.strip() for tag in re.split(r"[\s,]+", raw_tags) if tag.strip()}
        raw_matrix = os.environ.get("C_AGENT_MATRIX") or sys.stdin.read()
        print(json.dumps(filter_existing(json.loads(raw_matrix), existing_tags), separators=(",", ":")))
    else:
        raise ValueError(f"unknown command: {command}")


if __name__ == "__main__":
    try:
        main()
    except (KeyError, OSError, TypeError, ValueError, subprocess.CalledProcessError) as error:
        sys.exit(str(error))
