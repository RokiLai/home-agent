import os
from pathlib import Path
import re
import subprocess
import sys
import tempfile
import unittest


BUILDER = Path(__file__).resolve().with_name("build-openwrt.sh")


class OpenWrtBuildTest(unittest.TestCase):
    def test_sdk_can_read_inputs_with_restrictive_runner_umask(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            cache = root / "cache"
            binaries = root / "bin"
            cache.mkdir()
            binaries.mkdir()
            for name in ("source.tar.gz", "packages.tar.gz", "immortal-base.tar.gz",
                         "immortal-packages.tar.gz",
                         "immortalwrt-sdk-24.10.7-mediatek-filogic_gcc-13.3.0_musl.Linux-x86_64.tar.zst"):
                archive = cache / name
                archive.write_bytes(b"test archive")
                archive.chmod(0o600)

            checksum = binaries / "shasum"
            checksum.write_text("#!/bin/sh\ncat >/dev/null\n")
            checksum.chmod(0o700)
            docker = binaries / "docker"
            docker.write_text(f"#!{sys.executable}\n" + """
from pathlib import Path
import sys

args = sys.argv[1:]
mounts = [value.split(":") for flag, value in zip(args, args[1:]) if flag == "-v"]
for source, target, *flags in mounts:
    if target == "/sources":
        assert flags == ["ro"]
        stage = Path(source)
        assert stage.stat().st_mode & 0o001, "SDK user cannot traverse /sources"
        for name in ("BASE_ARCHIVE", "PACKAGES_ARCHIVE", "SDK_ARCHIVE"):
            archive = next(arg.split("=", 1)[1] for arg in args if arg.startswith(name + "="))
            if archive:
                assert (stage / archive).stat().st_mode & 0o004, f"SDK user cannot read {archive}"
    if target == "/out":
        (Path(source) / "package.ipk").write_bytes(b"test package")
""")
            docker.chmod(0o700)
            recipe = BUILDER.parents[2] / "packaging/openwrt/homeagent-agent/Makefile"
            version = re.search(r"^PKG_VERSION:=(.+)$", recipe.read_text(), re.MULTILINE)[1]
            output = root / "out"
            env = dict(os.environ, PATH=f"{binaries}:{os.environ['PATH']}",
                       OPENWRT_SOURCE_CACHE=str(cache))
            result = subprocess.run(
                ["bash", "-c", 'umask 077; exec bash "$@"', "fixture", BUILDER, version, output],
                env=env, capture_output=True, text=True,
            )
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertEqual(len(list(output.glob("*.ipk"))), 3)
