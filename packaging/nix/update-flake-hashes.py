#!/usr/bin/env python3
"""Update Nix flake.nix binary release version and SRI SHA-256 hashes from checksums.txt."""

from __future__ import annotations

import argparse
import base64
import re
from pathlib import Path

SYSTEM_ASSETS = {
    "x86_64-linux": ("linux", "amd64"),
    "aarch64-linux": ("linux", "arm64"),
    "x86_64-darwin": ("darwin", "amd64"),
    "aarch64-darwin": ("darwin", "arm64"),
}


def hex_to_sri(digest_hex: str) -> str:
    raw = bytes.fromhex(digest_hex.strip())
    if len(raw) != 32:
        raise ValueError(f"expected 32-byte sha256 hex digest, got {len(raw)} bytes")
    return "sha256-" + base64.b64encode(raw).decode("ascii")


def parse_checksums(text: str) -> dict[str, str]:
    out: dict[str, str] = {}
    for line in text.splitlines():
        line = line.strip()
        if not line:
            continue
        parts = line.split()
        if len(parts) != 2:
            continue
        digest, filename = parts[0], parts[1].removeprefix("*")
        if re.fullmatch(r"[0-9a-fA-F]{64}", digest):
            if filename in out:
                raise ValueError(f"duplicate checksum for {filename}")
            out[filename] = digest.lower()
    return out


def render_flake(version: str, checksums: dict[str, str]) -> str:
    version = version.lstrip("v").strip()
    entries = []
    for nix_sys, (goos, goarch) in SYSTEM_ASSETS.items():
        filename = f"reflect_{version}_{goos}_{goarch}.tar.gz"
        if filename not in checksums:
            raise ValueError(f"missing {filename} in checksums.txt")
        sri = hex_to_sri(checksums[filename])
        entries.append(
            f'        "{nix_sys}" = {{\n'
            f'          file = "{filename}";\n'
            f'          hash = "{sri}";\n'
            f"        }};"
        )
    assets_block = "\n".join(entries)
    return f'''{{
  description = "Reflect — terminal coding agent by GrayCode AI";

  inputs = {{
    nixpkgs.url = "github:NixOS/nixpkgs/nixos-unstable";
  }};

  outputs = {{ self, nixpkgs }}:
    let
      binaryVersion = "{version}";
      releaseAssets = {{
{assets_block}
      }};
      systems = builtins.attrNames releaseAssets;
      forAllSystems = f: nixpkgs.lib.genAttrs systems (system: f system nixpkgs.legacyPackages.${{system}});
    in
    {{
      packages = forAllSystems (system: pkgs:
        let
          asset = releaseAssets.${{system}};
          reflect = pkgs.stdenvNoCC.mkDerivation {{
            pname = "reflect";
            version = binaryVersion;
            src = pkgs.fetchurl {{
              url = "https://github.com/GrayCodeAI/reflect/releases/download/v${{binaryVersion}}/${{asset.file}}";
              hash = asset.hash;
            }};
            sourceRoot = ".";
            dontConfigure = true;
            dontBuild = true;
            installPhase = ''
              runHook preInstall
              install -Dm755 reflect "$out/bin/reflect"
              runHook postInstall
            '';
            meta = with pkgs.lib; {{
              description = "Terminal coding agent with spec-driven workflows, interactive HTML mockups, and isolated worktree child sessions";
              homepage = "https://graycodeai.com";
              changelog = "https://github.com/GrayCodeAI/reflect/releases/tag/v${{binaryVersion}}";
              license = licenses.mit;
              mainProgram = "reflect";
              platforms = systems;
            }};
          }};
        in
        {{
          default = reflect;
          inherit reflect;
        }}
      );

      apps = forAllSystems (system: _pkgs: {{
        default = {{
          type = "app";
          program = "${{self.packages.${{system}}.reflect}}/bin/reflect";
        }};
      }});

      devShells = forAllSystems (_system: pkgs: {{
        default = pkgs.mkShell {{
          packages = with pkgs; [
            go
            git
            golangci-lint
            nodejs_22
            python3
            cosign
          ];
        }};
      }});
    }};
}}
'''


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--version", required=True, help="Release SemVer without leading v")
    parser.add_argument("--checksums", required=True, help="Path to GoReleaser checksums.txt")
    parser.add_argument("--output", default="flake.nix", help="Output flake.nix path")
    args = parser.parse_args()

    checksums = parse_checksums(Path(args.checksums).read_text(encoding="utf-8"))
    rendered = render_flake(args.version, checksums)
    Path(args.output).write_text(rendered, encoding="utf-8")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
