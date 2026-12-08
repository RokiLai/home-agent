import json
from pathlib import Path
import os
import subprocess
import tempfile
import unittest

from release import CATALOG, plan, validate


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
