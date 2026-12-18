import importlib.util
import json
from pathlib import Path
import tempfile
import unittest


ROOT = Path(__file__).resolve().parent
spec = importlib.util.spec_from_file_location(
    "generate_fuwu_manifest", ROOT / "generate_fuwu_manifest.py"
)
fuwu = importlib.util.module_from_spec(spec)
assert spec.loader is not None
spec.loader.exec_module(fuwu)


class FuwuManifestTest(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.root = Path(self.temp.name)
        self.input_dir = self.root / "release-input"
        self.output_dir = self.root / "fuwu-release"
        self.input_dir.mkdir()
        (self.input_dir / "sub2api_1.2.3_linux_amd64.tar.gz").write_bytes(b"linux")
        (self.input_dir / "sub2api_1.2.3_windows_amd64.zip").write_bytes(b"windows")
        (self.input_dir / "manifest-linux-amd64.json").write_text("metadata")
        (self.input_dir / "checksums.txt").write_text("unrelated")

    def tearDown(self):
        self.temp.cleanup()

    def test_generates_fuwu_manifest_and_matching_sums(self):
        manifest, sums = fuwu.generate(
            input_dir=self.input_dir,
            output_dir=self.output_dir,
            version="1.2.3",
            tag="v1.2.3",
            revision="A" * 40,
            repository="shiyi-log/sub2api",
        )

        written = json.loads((self.output_dir / "manifest.json").read_text())
        self.assertEqual(written, manifest)
        self.assertEqual(written["schemaVersion"], 1)
        self.assertEqual(written["releaseId"], "shiyi-log/sub2api@v1.2.3")
        self.assertFalse(written["draft"])
        self.assertFalse(written["prerelease"])
        entries = written["assets"]["python"]
        self.assertEqual([item["path"] for item in entries], [
            "sub2api_1.2.3_linux_amd64.tar.gz",
            "sub2api_1.2.3_windows_amd64.zip",
        ])
        self.assertEqual(sums, (self.output_dir / "SHA256SUMS").read_bytes())
        checksum_lines = (self.output_dir / "SHA256SUMS").read_text().splitlines()
        self.assertEqual(
            {line.split(maxsplit=1)[1] for line in checksum_lines},
            {item["path"] for item in entries},
        )
        for entry in entries:
            digest, name = next(line.split(maxsplit=1) for line in checksum_lines if line.endswith(entry["path"]))
            self.assertEqual(name, entry["path"])
            self.assertEqual(digest, entry["sha256"])
            self.assertEqual(entry["size"], (self.input_dir / entry["path"]).stat().st_size)

    def test_rejects_invalid_release_identity(self):
        cases = [
            {"version": "1.2", "tag": "v1.2", "revision": "a" * 40, "repository": "shiyi-log/sub2api"},
            {"version": "1.2.3", "tag": "release-1.2.3", "revision": "a" * 40, "repository": "shiyi-log/sub2api"},
            {"version": "1.2.3", "tag": "v1.2.3", "revision": "a" * 39, "repository": "shiyi-log/sub2api"},
            {"version": "1.2.3", "tag": "v1.2.3", "revision": "a" * 40, "repository": "https://github.com/shiyi-log/sub2api"},
        ]
        for case in cases:
            with self.subTest(case=case):
                with self.assertRaises(ValueError):
                    fuwu.generate(input_dir=self.input_dir, output_dir=self.output_dir, **case)

    def test_rejects_missing_archives(self):
        for path in self.input_dir.glob("sub2api_*"):
            path.unlink()
        with self.assertRaisesRegex(ValueError, "no Sub2API archives"):
            fuwu.generate(
                input_dir=self.input_dir,
                output_dir=self.output_dir,
                version="1.2.3",
                tag="v1.2.3",
                revision="a" * 40,
                repository="shiyi-log/sub2api",
            )


if __name__ == "__main__":
    unittest.main()
