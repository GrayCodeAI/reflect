{
  description = "Reflect — terminal coding agent by GrayCode AI";

  inputs = {
    nixpkgs.url = "github:NixOS/nixpkgs/nixos-unstable";
  };

  outputs = { self, nixpkgs }:
    let
      systems = [ "x86_64-linux" "aarch64-linux" "x86_64-darwin" "aarch64-darwin" ];
      forAllSystems = f: nixpkgs.lib.genAttrs systems (system: f nixpkgs.legacyPackages.${system});
      version = builtins.replaceStrings [ "\n" "\r" " " ] [ "" "" "" ] (builtins.readFile ./VERSION);
    in
    {
      packages = forAllSystems (pkgs:
        let
          reflect = pkgs.buildGoModule {
            pname = "reflect";
            inherit version;
            src = ./.;
            subPackages = [ "cmd/reflect" ];
            # Update vendorHash when go.mod/go.sum changes:
            # nix build .#reflect (or set to pkgs.lib.fakeHash to recompute)
            vendorHash = null;
            env.CGO_ENABLED = "0";
            ldflags = [
              "-s"
              "-w"
              "-X github.com/GrayCodeAI/reflect/internal/buildinfo.Version=${version}"
            ];
            meta = with pkgs.lib; {
              description = "Terminal coding agent with spec-driven workflows, interactive HTML mockups, and isolated worktree child sessions";
              homepage = "https://graycodeai.com";
              license = licenses.mit;
              mainProgram = "reflect";
              platforms = platforms.unix;
            };
          };
        in
        {
          default = reflect;
          inherit reflect;
        }
      );

      apps = forAllSystems (pkgs: {
        default = {
          type = "app";
          program = "${self.packages.${pkgs.system}.reflect}/bin/reflect";
        };
      });

      devShells = forAllSystems (pkgs: {
        default = pkgs.mkShell {
          packages = with pkgs; [
            go
            git
            golangci-lint
            nodejs_22
            python3
          ];
        };
      });
    };
}
