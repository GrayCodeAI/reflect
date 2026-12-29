{
  description = "Reflect — terminal coding agent by GrayCode AI";

  inputs = {
    nixpkgs.url = "github:NixOS/nixpkgs/nixos-unstable";
  };

  outputs = { self, nixpkgs }:
    let
      binaryVersion = "0.0.2";
      releaseAssets = {
        "x86_64-linux" = {
          file = "reflect_0.0.2_linux_amd64.tar.gz";
          hash = "sha256-0UcKp7UnfzppC64jY0CRGzU/SqQEKRV4C9pZNbbdAY8=";
        };
        "aarch64-linux" = {
          file = "reflect_0.0.2_linux_arm64.tar.gz";
          hash = "sha256-3L//F7J3ORCqVw0SnBDCL0QRUmJK/DkNjBxOMkaHUhM=";
        };
        "x86_64-darwin" = {
          file = "reflect_0.0.2_darwin_amd64.tar.gz";
          hash = "sha256-WhpddHJqMoIR4z1lBNEw8WhjqMRg7LCRSY5QoxhkulY=";
        };
        "aarch64-darwin" = {
          file = "reflect_0.0.2_darwin_arm64.tar.gz";
          hash = "sha256-cx/Nw+x0uxUvM1wvHqAo8ZvPjx3SKBrOIpS0fRZOM3M=";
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
