import json
from pathlib import Path
import os
import subprocess
import sys
import tempfile
import unittest

from release import CATALOG, expand_builds, filter_existing, plan, validate


class ReleaseTest(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        original = Path.cwd()
        os.chdir(self.temp.name)
        self.addCleanup(os.chdir, original)
        self.git("init", "-q")
        Path(CATALOG).parent.mkdir(parents=True)
        Path("builder.sh").touch()
        Path("openwrt.version").write_text("0.6.34\n")
        self.catalog = {"openwrt": self.config("openwrt", "ubuntu-latest")}
        self.commit()

    @staticmethod
    def git(*args):
        subprocess.run(["git", "-c", "user.name=Test", "-c", "user.email=test@example.invalid",
                        *args], check=True, stdout=subprocess.DEVNULL)

    def commit(self):
        self.git("add", ".")
        self.git("commit", "-qm", "Fixture")

    @staticmethod
    def config(platform, runner):
        return {"runner": runner, "version_file": f"{platform}.version",
                "version_pattern": r"^([0-9.]+)$", "builder": "builder.sh",
                "assets": [f"agent-{platform}.pkg"]}

    def write_catalog(self):
        Path(CATALOG).write_text(json.dumps(self.catalog))

    def test_first_release_and_unchanged_skip(self):
        self.write_catalog()
        self.assertEqual(plan("HEAD")["include"][0]["tag"], "agent-openwrt-v0.6.34")
        self.commit()
        self.assertEqual(plan("HEAD"), {"include": []})

    def test_platforms_release_independently(self):
        self.write_catalog()
        self.commit()
        self.catalog["windows"] = self.config("windows", "windows-latest")
        Path("windows.version").write_text("1.2.3\n")
        self.write_catalog()
        targets = plan("HEAD")["include"]
        self.assertEqual([(t["tag"], t["runner"]) for t in targets],
                         [("agent-windows-v1.2.3", "windows-latest")])
        Path("openwrt.version").write_text("0.6.35\n")
        self.assertEqual([t["tag"] for t in plan("HEAD")["include"]],
                         ["agent-openwrt-v0.6.35", "agent-windows-v1.2.3"])

    def test_malformed_version_fails(self):
        self.write_catalog()
        Path("openwrt.version").write_text("0.6.34\n0.6.35\n")
        with self.assertRaisesRegex(ValueError, "single semantic version"):
            plan("HEAD")

    def test_leading_zero_version_rejected(self):
        self.write_catalog()
        Path("openwrt.version").write_text("0.6.08\n")
        with self.assertRaisesRegex(ValueError, "single semantic version"):
            plan("HEAD")

    def test_expand_builds_with_explicit_shards_and_default(self):
        self.catalog["linux"] = self.config("linux", "ubuntu-latest")
        Path("linux.version").write_text("1.0.0\n")
        self.catalog["openwrt"]["assets"] = ["agent-mips.ipk", "agent-arm64.ipk"]
        self.catalog["openwrt"]["builds"] = [
            {"id": "mips", "assets": ["agent-mips.ipk"]},
            {"id": "arm64", "assets": ["agent-arm64.ipk"]},
        ]
        self.write_catalog()
        matrix = plan("HEAD")
        expanded = expand_builds(matrix)["include"]
        self.assertEqual(
            [(item["platform"], item["build"], item["assets"], "builds" in item) for item in expanded],
            [
                ("linux", "all", ["agent-linux.pkg"], False),
                ("openwrt", "mips", ["agent-mips.ipk"], False),
                ("openwrt", "arm64", ["agent-arm64.ipk"], False),
            ],
        )

    def test_rejects_invalid_build_shards(self):
        base = self.config("openwrt", "ubuntu-latest")
        base["assets"] = ["a.ipk", "b.ipk"]
        cases = [
            ([], "non-empty builds"),
            ([{"id": "a", "assets": ["a.ipk"]}, {"id": "a", "assets": ["b.ipk"]}], "duplicate build shard id"),
            ([{"id": "a", "assets": ["a.ipk"]}, {"id": "b", "assets": ["a.ipk"]}], "overlapping build shard"),
            ([{"id": "a", "assets": ["a.ipk"]}], "exactly match platform assets"),
        ]
        for builds, pattern in cases:
            self.catalog["openwrt"] = dict(base, builds=builds)
            self.write_catalog()
            with self.assertRaisesRegex(ValueError, pattern):
                plan("HEAD")

    def test_filter_existing_skips_published_tags(self):
        matrix = {
            "include": [
                {"platform": "openwrt", "tag": "agent-openwrt-v0.6.36"},
                {"platform": "linux", "tag": "agent-linux-v1.0.0"},
            ]
        }
        filtered = filter_existing(matrix, {"agent-openwrt-v0.6.36"})
        self.assertEqual([item["tag"] for item in filtered["include"]], ["agent-linux-v1.0.0"])

    def test_cli_shards_and_filter(self):
        script = Path(__file__).resolve().with_name("release.py")
        matrix = {
            "include": [
                {
                    "platform": "openwrt",
                    "version": "0.6.36",
                    "tag": "agent-openwrt-v0.6.36",
                    "assets": ["a.ipk", "b.ipk"],
                    "builds": [
                        {"id": "a", "assets": ["a.ipk"]},
                        {"id": "b", "assets": ["b.ipk"]},
                    ],
                },
                {
                    "platform": "linux",
                    "version": "1.0.0",
                    "tag": "agent-linux-v1.0.0",
                    "assets": ["c.tar.gz"],
                },
            ]
        }
        filtered = subprocess.run(
            [sys.executable, str(script), "filter"],
            input=json.dumps(matrix),
            env=dict(os.environ, SKIP_TAGS="agent-linux-v1.0.0\n"),
            text=True,
            capture_output=True,
            check=True,
        )
        shards = subprocess.run(
            [sys.executable, str(script), "shards"],
            input=filtered.stdout,
            text=True,
            capture_output=True,
            check=True,
        )
        parsed = json.loads(shards.stdout)["include"]
        self.assertEqual([(item["platform"], item["build"], item["assets"]) for item in parsed],
                         [("openwrt", "a", ["a.ipk"]), ("openwrt", "b", ["b.ipk"])])

    def test_exact_assets_and_checksum_round_trip(self):
        directory = Path("out")
        directory.mkdir()
        target = self.catalog["openwrt"]
        asset = directory / target["assets"][0]
        with self.assertRaisesRegex(ValueError, "expected assets"):
            validate(directory, target, seal=True)
        asset.write_bytes(b"test payload")
        validate(directory, target, seal=True)
        validate(directory, target, seal=False)
        asset.write_bytes(b"corrupted")
        with self.assertRaisesRegex(ValueError, "invalid checksum"):
            validate(directory, target, seal=False)
        (directory / "extra.pkg").touch()
        with self.assertRaisesRegex(ValueError, "expected assets"):
            validate(directory, target, seal=False)


if __name__ == "__main__":
    unittest.main()
