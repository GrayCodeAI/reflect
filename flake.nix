{
  description = "Reflect — terminal coding agent by GrayCode AI";

  inputs = {
    nixpkgs.url = "github:NixOS/nixpkgs/nixos-unstable";
  };

  outputs = { self, nixpkgs }:
    let
      binaryVersion = "1.3.1";
      releaseAssets = {
        "x86_64-linux" = {
          file = "reflect_1.3.1_linux_amd64.tar.gz";
          hash = "sha256-jiL3xMSEIzZk07JallAWQh78IjYQAkkVdVeAATVdSUQ=";
        };
        "aarch64-linux" = {
          file = "reflect_1.3.1_linux_arm64.tar.gz";
          hash = "sha256-1ScjmL0YPHxJKR9eAenHgGQw9rSBhtx6wETQE9nWsPg=";
        };
        "x86_64-darwin" = {
          file = "reflect_1.3.1_darwin_amd64.tar.gz";
          hash = "sha256-8shGLRYG3P66Pk8qI7g/UtETdiUlD8NdvjuOuuQz4I0=";
        };
        "aarch64-darwin" = {
          file = "reflect_1.3.1_darwin_arm64.tar.gz";
          hash = "sha256-TpectLcNyMdkObnwyvd6IwaLqdeenOq5hpN1KNPHUYg=";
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
