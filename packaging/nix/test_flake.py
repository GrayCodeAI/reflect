#!/usr/bin/env python3
"""Unit tests for packaging/nix/update-flake-hashes.py and committed flake.nix."""

from __future__ import annotations

import importlib.util
import re
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
SCRIPT = ROOT / "packaging" / "nix" / "update-flake-hashes.py"

spec = importlib.util.spec_from_file_location("update_flake_hashes", SCRIPT)
mod = importlib.util.module_from_spec(spec)
assert spec and spec.loader
spec.loader.exec_module(mod)


class FlakeTest(unittest.TestCase):
    def test_hex_to_sri_and_render(self) -> None:
        sample = "\n".join(
            [
                f"{'1' * 64}  reflect_1.3.0_linux_amd64.tar.gz",
                f"{'2' * 64}  reflect_1.3.0_linux_arm64.tar.gz",
                f"{'3' * 64}  reflect_1.3.0_darwin_amd64.tar.gz",
                f"{'4' * 64}  reflect_1.3.0_darwin_arm64.tar.gz",
            ]
        )
        checksums = mod.parse_checksums(sample)
        rendered = mod.render_flake("1.3.0", checksums)
        self.assertIn('binaryVersion = "1.3.0";', rendered)
        self.assertIn("pkgs.stdenvNoCC.mkDerivation", rendered)
        self.assertNotIn("vendorHash = null", rendered)
        self.assertEqual(len(re.findall(r'hash = "sha256-[A-Za-z0-9+/=]{43,44}";', rendered)), 4)

    def test_committed_flake_has_real_sri_hashes_for_all_four_targets(self) -> None:
        flake = (ROOT / "flake.nix").read_text(encoding="utf-8")
        self.assertNotIn("vendorHash = null", flake)
        self.assertNotIn("fakeHash", flake)
        for target in ("x86_64-linux", "aarch64-linux", "x86_64-darwin", "aarch64-darwin"):
            self.assertIn(f'"{target}"', flake)
        hashes = re.findall(r'hash = "sha256-[A-Za-z0-9+/=]{43,44}";', flake)
        self.assertEqual(len(hashes), 4)

    def test_rejects_ambiguous_checksums(self) -> None:
        files = [f"reflect_1.3.0_{os}_{arch}.tar.gz" for os in ("darwin", "linux") for arch in ("arm64", "amd64")]
        lines = [f"{'a' * 64}  {name}" for name in files]
        text = "\n".join([*lines, f"{'b' * 64}  {files[0]}"])
        with self.assertRaisesRegex(ValueError, "duplicate"):
            mod.parse_checksums(text)

    def test_accepts_binary_checksum_marker(self) -> None:
        text = "\n".join(
            f"{'A' * 64} *reflect_1.3.0_{os}_{arch}.tar.gz"
            for os in ("darwin", "linux") for arch in ("arm64", "amd64")
        )
        checksums = mod.parse_checksums(text)
        self.assertEqual(len(checksums), 4)
        self.assertEqual(set(checksums.values()), {"a" * 64})


if __name__ == "__main__":
    unittest.main()
