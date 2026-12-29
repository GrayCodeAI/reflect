#!/usr/bin/env python3
"""Unit tests for packaging/homebrew/generate-formula.py."""

from __future__ import annotations

import importlib.util
import tempfile
import unittest
from pathlib import Path

MODULE_PATH = Path(__file__).resolve().parent / "generate-formula.py"
SPEC = importlib.util.spec_from_file_location("generate_formula", MODULE_PATH)
assert SPEC is not None and SPEC.loader is not None
MOD = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(MOD)


class HomebrewFormulaTests(unittest.TestCase):
    def test_generates_multi_platform_formula_from_checksums(self) -> None:
        checksums_text = "\n".join(
            [
                f"{'a' * 64}  reflect_1.3.0_darwin_arm64.tar.gz",
                f"{'b' * 64}  reflect_1.3.0_darwin_amd64.tar.gz",
                f"{'c' * 64}  reflect_1.3.0_linux_arm64.tar.gz",
                f"{'d' * 64}  reflect_1.3.0_linux_amd64.tar.gz",
            ]
        )
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            sums = root / "checksums.txt"
            out = root / "reflect.rb"
            sums.write_text(checksums_text + "\n", encoding="utf-8")
            rc = MOD.main(["--version", "1.3.0", "--checksums", str(sums), "--output", str(out)])
            self.assertEqual(rc, 0)
            body = out.read_text(encoding="utf-8")
            self.assertIn('class Reflect < Formula', body)
            # brew audit --strict rejects an explicit version when the URL
            # already carries it, so the template must not emit one.
            self.assertNotIn('version "1.3.0"', body)
            self.assertIn('reflect_1.3.0_darwin_arm64.tar.gz', body)
            self.assertIn('  version_scheme 1\n', body)
            self.assertIn('a' * 64, body)
            self.assertIn('d' * 64, body)
            self.assertIn('shell_output("#{bin}/reflect --version")', body)
            self.assertIn('(bash_completion/"reflect").read', body)
            self.assertIn('(zsh_completion/"_reflect").read', body)
            self.assertIn('(fish_completion/"reflect.fish").read', body)

    def test_rejects_missing_platform_checksum(self) -> None:
        with self.assertRaises(ValueError):
            MOD.parse_checksums(f"{'a' * 64}  reflect_1.3.0_darwin_arm64.tar.gz\n", "1.3.0")

    def test_rejects_ambiguous_checksums(self) -> None:
        files = [f"reflect_1.3.0_{os}_{arch}.tar.gz" for os in ("darwin", "linux") for arch in ("arm64", "amd64")]
        lines = [f"{'a' * 64}  {name}" for name in files]
        text = "\n".join([*lines, f"{'b' * 64}  {files[0]}"])
        with self.assertRaisesRegex(ValueError, "duplicate"):
            MOD.parse_checksums(text, "1.3.0")

    def test_accepts_binary_checksum_marker(self) -> None:
        text = "\n".join(
            f"{'A' * 64} *reflect_1.3.0_{os}_{arch}.tar.gz"
            for os in ("darwin", "linux") for arch in ("arm64", "amd64")
        )
        checksums = MOD.parse_checksums(text, "1.3.0")
        self.assertEqual(len(checksums), 4)
        self.assertEqual(set(checksums.values()), {"a" * 64})


if __name__ == "__main__":
    unittest.main()
