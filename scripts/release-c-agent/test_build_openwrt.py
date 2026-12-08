import hashlib
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import tempfile
import unittest


BUILDER = Path(__file__).resolve().with_name("build-openwrt.sh")
RECIPE = BUILDER.parents[2] / "packaging/openwrt/homeagent-agent/Makefile"
SDK_ARCHIVE = "immortalwrt-sdk-24.10.7-mediatek-filogic_gcc-13.3.0_musl.Linux-x86_64.tar.zst"


def recipe_version():
    return re.search(r"^PKG_VERSION:=(.+)$", RECIPE.read_text(), re.MULTILINE)[1]


class OpenWrtBuildTest(unittest.TestCase):
    def test_sdk_can_read_inputs_with_restrictive_runner_umask(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            cache = root / "cache"
            binaries = root / "bin"
            cache.mkdir()
            binaries.mkdir()
            for name in ("source.tar.gz", "packages.tar.gz", "immortal-base.tar.gz",
                         "immortal-packages.tar.gz", SDK_ARCHIVE):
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
            output = root / "out"
            env = dict(os.environ, PATH=f"{binaries}:{os.environ['PATH']}",
                       OPENWRT_SOURCE_CACHE=str(cache))
            result = subprocess.run(
                ["bash", "-c", 'umask 077; exec bash "$@"', "fixture", BUILDER, recipe_version(), output],
                env=env, capture_output=True, text=True,
            )
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertEqual(len(list(output.glob("*.ipk"))), 3)

    def test_cache_key_returns_distinct_deterministic_keys(self):
        keys = {}
        for arch in ("mips_24kc", "mipsel_24kc", "aarch64_cortex-a53"):
            first = subprocess.run(
                ["bash", str(BUILDER), "--cache-key", arch],
                capture_output=True, text=True, check=True,
            )
            second = subprocess.run(
                ["bash", str(BUILDER), "--cache-key", arch],
                capture_output=True, text=True, check=True,
            )
            key = first.stdout.strip()
            self.assertRegex(key, rf"^openwrt-sysroot-v1-{re.escape(arch)}-[0-9a-f]{{16}}$")
            self.assertEqual(key, second.stdout.strip())
            keys[arch] = key
        self.assertEqual(len(set(keys.values())), 3)

        for invalid in ("all", "unknown"):
            bad = subprocess.run(
                ["bash", str(BUILDER), "--cache-key", invalid],
                capture_output=True, text=True,
            )
            self.assertNotEqual(bad.returncode, 0)

    def test_test_only_runs_only_alpine_integration_container(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            binaries = root / "bin"
            binaries.mkdir()
            log_file = root / "docker.log"
            curl = binaries / "curl"
            curl.write_text("#!/bin/sh\necho 'curl must not run' >&2\nexit 99\n")
            curl.chmod(0o700)
            docker = binaries / "docker"
            docker.write_text(f"#!{sys.executable}\n" + f"""
import json
from pathlib import Path
import sys
with Path({str(log_file)!r}).open("a") as stream:
    stream.write(json.dumps(sys.argv[1:]) + "\\n")
""")
            docker.chmod(0o700)

            env = dict(os.environ, PATH=f"{binaries}:{os.environ['PATH']}")
            result = subprocess.run(
                ["bash", str(BUILDER), "--test-only", recipe_version()],
                env=env, capture_output=True, text=True,
            )
            self.assertEqual(result.returncode, 0, result.stderr)
            calls = [json.loads(line) for line in log_file.read_text().splitlines()]
            self.assertEqual(len(calls), 1)
            self.assertIn("alpine:3.22", calls[0])
            self.assertIn("/source/tests/integration.py", calls[0][-1])

    def test_skip_tests_single_arch_cold_build_writes_sysroot_cache(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            source_cache = root / "src"
            deps_cache = root / "deps"
            binaries = root / "bin"
            source_cache.mkdir()
            binaries.mkdir()
            for name in ("source.tar.gz", "packages.tar.gz"):
                (source_cache / name).write_bytes(b"archive")

            checksum = binaries / "shasum"
            checksum.write_text("#!/bin/sh\ncat >/dev/null\n")
            checksum.chmod(0o700)
            docker_calls = root / "docker.log"
            docker = binaries / "docker"
            docker.write_text(f"#!{sys.executable}\n" + f"""
from pathlib import Path
import sys

args = sys.argv[1:]
Path({str(docker_calls)!r}).write_text("\\n".join(args))
script = args[-1]
assert "package/homeagent-deps" in script
assert "ca-certificates" not in script and "libubox" not in script and "/lua" not in script
assert "network/services/dropbear" not in script and "/ubus" not in script
assert any(arg == "SYSROOT_ARCHIVE=" for arg in args)
assert any(arg == "SAVE_SYSROOT=1" for arg in args)
out_dir = next(value.split(":")[0] for flag, value in zip(args, args[1:]) if flag == "-v" and value.endswith(":/out"))
(Path(out_dir) / "package.ipk").write_bytes(b"cold-ipk")
(Path(out_dir) / "sysroot.tar.zst").write_bytes(b"cold-sysroot")
""")
            docker.chmod(0o700)

            out = root / "out"
            env = dict(os.environ, PATH=f"{binaries}:{os.environ['PATH']}",
                       OPENWRT_SOURCE_CACHE=str(source_cache),
                       OPENWRT_DEPS_CACHE=str(deps_cache))
            result = subprocess.run(
                ["bash", "-c", 'umask 077; exec bash "$@"', "fixture",
                 BUILDER, "--skip-tests", "--arch", "mips_24kc", recipe_version(), out],
                env=env, capture_output=True, text=True,
            )
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertEqual([p.name for p in out.iterdir()], ["homeagent-agent-openwrt-mips_24kc.ipk"])
            cached_sysroot = deps_cache / "sysroot-mips_24kc.tar.zst"
            self.assertTrue(cached_sysroot.is_file())
            self.assertEqual(cached_sysroot.read_bytes(), b"cold-sysroot")
            self.assertTrue(cached_sysroot.stat().st_mode & 0o004)
            self.assertNotIn("alpine:3.22", docker_calls.read_text())

    def test_skip_tests_single_arch_cache_hit_mounts_sysroot_without_curl(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            source_cache = root / "src"
            deps_cache = root / "deps"
            binaries = root / "bin"
            source_cache.mkdir()
            deps_cache.mkdir()
            binaries.mkdir()
            sysroot = deps_cache / "sysroot-mips_24kc.tar.zst"
            sysroot.write_bytes(b"cached-sysroot")
            sysroot.chmod(0o600)

            curl = binaries / "curl"
            curl.write_text("#!/bin/sh\necho 'curl must not run on cache hit' >&2\nexit 99\n")
            curl.chmod(0o700)
            docker = binaries / "docker"
            docker.write_text(f"#!{sys.executable}\n" + """
from pathlib import Path
import sys

args = sys.argv[1:]
assert any(arg == "SYSROOT_ARCHIVE=sysroot-mips_24kc.tar.zst" for arg in args)
assert any(arg == "SAVE_SYSROOT=0" for arg in args)
sources = next(value.split(":")[0] for flag, value in zip(args, args[1:]) if flag == "-v" and value.endswith(":/sources:ro"))
staged = Path(sources) / "sysroot-mips_24kc.tar.zst"
assert staged.stat().st_mode & 0o004, "cached sysroot must be world-readable inside SDK container"
out_dir = next(value.split(":")[0] for flag, value in zip(args, args[1:]) if flag == "-v" and value.endswith(":/out"))
(Path(out_dir) / "package.ipk").write_bytes(b"warm-ipk")
""")
            docker.chmod(0o700)

            out = root / "out"
            env = dict(os.environ, PATH=f"{binaries}:{os.environ['PATH']}",
                       OPENWRT_SOURCE_CACHE=str(source_cache),
                       OPENWRT_DEPS_CACHE=str(deps_cache))
            result = subprocess.run(
                ["bash", "-c", 'umask 077; exec bash "$@"', "fixture",
                 BUILDER, "--skip-tests", "--arch", "mips_24kc", recipe_version(), out],
                env=env, capture_output=True, text=True,
            )
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertEqual((out / "homeagent-agent-openwrt-mips_24kc.ipk").read_bytes(), b"warm-ipk")

    def test_fetch_fallback_and_corrupted_source_cache_recovery(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            source_cache = root / "src"
            deps_cache = root / "deps"
            binaries = root / "bin"
            source_cache.mkdir()
            deps_cache.mkdir()
            binaries.mkdir()
            (deps_cache / "sysroot-aarch64_cortex-a53.tar.zst").write_bytes(b"cached-arm64-sysroot")
            cached_sdk = source_cache / SDK_ARCHIVE
            cached_sdk.write_bytes(b"corrupted-sdk")
            cached_sdk.chmod(0o600)

            valid_payload = b"valid-sdk-archive"
            valid_digest = hashlib.sha256(valid_payload).hexdigest()
            curl_urls = root / "curl.log"
            curl = binaries / "curl"
            curl.write_text(f"#!{sys.executable}\n" + f"""
from pathlib import Path
import sys

args = sys.argv[1:]
url = next(arg for arg in args if arg.startswith("http"))
out = args[args.index("-o") + 1]
with Path({str(curl_urls)!r}).open("a") as stream:
    stream.write(url + "\\n")
if url.startswith("https://downloads.immortalwrt.org/"):
    sys.exit(22)
Path(out).write_bytes({valid_payload!r})
""")
            curl.chmod(0o700)

            shasum = binaries / "shasum"
            shasum.write_text(f"#!{sys.executable}\n" + f"""
import hashlib
from pathlib import Path
import sys

if "-c" in sys.argv[1:]:
    line = sys.stdin.read().strip()
    _, filename = line.split(None, 1)
    actual = hashlib.sha256(Path(filename).read_bytes()).hexdigest()
    sys.exit(0 if actual == {valid_digest!r} else 1)
sys.exit(0)
""")
            shasum.chmod(0o700)

            docker = binaries / "docker"
            docker.write_text(f"#!{sys.executable}\n" + """
from pathlib import Path
import sys
args = sys.argv[1:]
out_dir = next(value.split(":")[0] for flag, value in zip(args, args[1:]) if flag == "-v" and value.endswith(":/out"))
(Path(out_dir) / "package.ipk").write_bytes(b"arm64-ipk")
""")
            docker.chmod(0o700)

            out = root / "out"
            env = dict(os.environ, PATH=f"{binaries}:{os.environ['PATH']}",
                       OPENWRT_SOURCE_CACHE=str(source_cache),
                       OPENWRT_DEPS_CACHE=str(deps_cache))
            result = subprocess.run(
                ["bash", "-c", 'umask 077; exec bash "$@"', "fixture",
                 BUILDER, "--skip-tests", "--arch", "aarch64_cortex-a53", recipe_version(), out],
                env=env, capture_output=True, text=True,
            )
            self.assertEqual(result.returncode, 0, result.stderr)
            urls = curl_urls.read_text().splitlines()
            self.assertEqual(len(urls), 2)
            self.assertTrue(urls[0].startswith("https://downloads.immortalwrt.org/"))
            self.assertTrue(urls[1].startswith("https://mirror.nju.edu.cn/"))
            self.assertEqual(cached_sdk.read_bytes(), valid_payload)
            self.assertTrue(cached_sdk.stat().st_mode & 0o004)
