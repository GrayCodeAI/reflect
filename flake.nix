{
  description = "Reflect — terminal coding agent by GrayCode AI";

  inputs = {
    nixpkgs.url = "github:NixOS/nixpkgs/nixos-unstable";
  };

  outputs = { self, nixpkgs }:
    let
      binaryVersion = "1.3.0";
      releaseAssets = {
        "x86_64-linux" = {
          file = "reflect_1.3.0_linux_amd64.tar.gz";
          hash = "sha256-LFZ9lcWL7mNek1RHvqKBe5JrNZ3s9bb+QB5U5qNOObg=";
        };
        "aarch64-linux" = {
          file = "reflect_1.3.0_linux_arm64.tar.gz";
          hash = "sha256-w3TyM4Lsl3VbFpP9pzEjFZjUegmKWVj/LT0VHP85hZE=";
        };
        "x86_64-darwin" = {
          file = "reflect_1.3.0_darwin_amd64.tar.gz";
          hash = "sha256-1RQoeegmsIcRGD3hDgxXLY7UYEomMm3+m1zWzETazEs=";
        };
        "aarch64-darwin" = {
          file = "reflect_1.3.0_darwin_arm64.tar.gz";
          hash = "sha256-BWYV0mBKcJkHLPEIgYSdvEdP5HdnIX4qIBB/zADpaJI=";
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
