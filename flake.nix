{
  description = "Staple Scheduler - Go/Gin scheduling app";

  inputs.nixpkgs.url = "github:NixOS/nixpkgs/nixos-26.11";

  outputs =
    { self, nixpkgs }:
    let
      systems = [
        "x86_64-linux"
        "aarch64-linux"
      ];
      forAllSystems = f: nixpkgs.lib.genAttrs systems (system: f nixpkgs.legacyPackages.${system});
    in
    {
      packages = forAllSystems (pkgs: rec {
        staple-scheduler = pkgs.buildGoModule {
          pname = "staple-scheduler";
          version = "0.1.0";
          src = self;
          vendorHash = "sha256-q23ouUNW+bJP4Jab1ow6wDbzAOQHYjasiQId8pVkcFY=";
          doCheck = true;

          postInstall = ''
            mkdir -p $out/templates $out/static
            cp -r ${self}/templates/* $out/templates/
            cp -r ${self}/static/* $out/static/
          '';

          meta = {
            description = "Scheduling web app for service groups";
            mainProgram = "staple-scheduler";
          };
        };
        default = staple-scheduler;
      });

      devShells = forAllSystems (pkgs: {
        default = pkgs.mkShell {
          packages = with pkgs; [
            go
            gotools
            gopls
            gcc
            pkg-config
            sqlite
            sqlite-interactive
            delve
            git
            curl
          ];

          shellHook = ''
            echo "Staple Scheduler dev shell"
            echo "Go version: $(go version)"
            echo "SQLite version: $(sqlite3 --version)"
            echo ""
            echo "Build:  go build -o staple-scheduler"
            echo "Run:    ./staple-scheduler"
          '';
        };
      });

      formatter = forAllSystems (pkgs: pkgs.nixfmt);
    };
}
