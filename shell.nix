{ pkgs ? import <nixpkgs> {} }:

pkgs.mkShell {
  buildInputs = with pkgs; [
    # Go toolchain
    go
    gotools
    gopls
    
    # Build tools
    gcc
    pkg-config
    
    # Database
    sqlite
    
    # Reverse proxy
    caddy
    
    # Development tools
    git
    curl
    sqlite-interactive
    
    # Optional: code editor support
    delve  # Go debugger
  ];

  shellHook = ''
    echo "🐴 Horse Staple Scheduler - NixOS Development Environment"
    echo "Go version: $(go version)"
    echo "SQLite version: $(sqlite3 --version)"
    echo "Caddy version: $(caddy version)"
    echo ""
    echo "Quick start:"
    echo "  go build -o staple-scheduler"
    echo "  ./staple-scheduler"
    echo ""
    echo "Or with custom port:"
    echo "  PORT=3000 ./staple-scheduler"
  '';
}
