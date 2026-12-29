{
  description = "Reflect — terminal coding agent by GrayCode AI";

  inputs = {
    nixpkgs.url = "github:NixOS/nixpkgs/nixos-unstable";
  };

  outputs = { self, nixpkgs }:
    let
      binaryVersion = "0.0.1";
      releaseAssets = {
        "x86_64-linux" = {
          file = "reflect_0.0.1_linux_amd64.tar.gz";
          hash = "sha256-PJzi6KpMnMjoRP4PY/m/XpSXD4pKLkDW90Imj401Ock=";
        };
        "aarch64-linux" = {
          file = "reflect_0.0.1_linux_arm64.tar.gz";
          hash = "sha256-ouoUZvYVHov9vLwR5J/+4f0SUzOlkmkvwPSgt5n0KQs=";
        };
        "x86_64-darwin" = {
          file = "reflect_0.0.1_darwin_amd64.tar.gz";
          hash = "sha256-gFH6LX/9bXQeOaA3BdCZoo/coPr6h/XWcFc+KsgicxM=";
        };
        "aarch64-darwin" = {
          file = "reflect_0.0.1_darwin_arm64.tar.gz";
          hash = "sha256-l4lg6KuSfqlgLlFcWKIv2ZxN5nTAvvmlcKrhV5IF5RE=";
        };
      };
      systems = builtins.attrNames releaseAssets;
      forAllSystems = f: nixpkgs.lib.genAttrs systems (system: f system nixpkgs.legacyPackages.${system});
    in
    {
      packages = forAllSystems (system: pkgs:
        let
          asset = releaseAssets.${system};
          reflect = pkgs.stdenvNoCC.mkDerivation {
            pname = "reflect";
            version = binaryVersion;
            src = pkgs.fetchurl {
              url = "https://github.com/GrayCodeAI/reflect/releases/download/v${binaryVersion}/${asset.file}";
              hash = asset.hash;
            };
            sourceRoot = ".";
            dontConfigure = true;
            dontBuild = true;
            installPhase = ''
              runHook preInstall
              install -Dm755 reflect "$out/bin/reflect"
              runHook postInstall
            '';
            meta = with pkgs.lib; {
              description = "Terminal coding agent with spec-driven workflows, interactive HTML mockups, and isolated worktree child sessions";
              homepage = "https://graycodeai.com";
              changelog = "https://github.com/GrayCodeAI/reflect/releases/tag/v${binaryVersion}";
              license = licenses.mit;
              mainProgram = "reflect";
              platforms = systems;
            };
          };
        in
        {
          default = reflect;
          inherit reflect;
        }
      );

      apps = forAllSystems (system: _pkgs: {
        default = {
          type = "app";
          program = "${self.packages.${system}.reflect}/bin/reflect";
        };
      });

      devShells = forAllSystems (_system: pkgs: {
        default = pkgs.mkShell {
          packages = with pkgs; [
            go
            git
            golangci-lint
            nodejs_22
            python3
            cosign
          ];
        };
      });
    };
}
