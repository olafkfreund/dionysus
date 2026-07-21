{ pkgs, lib, config, ... }:

{
  # 1. Packages required for development
  packages = with pkgs; [
    git
    sqlite
  ];

  # 2. Configure languages
  languages.go = {
    enable = true;
    # Let devenv use the stable Go version from nixpkgs
  };

  # 3. Environment variables
  env = {
    GITHUB_CLIENT_ID = "";
    GITHUB_CLIENT_SECRET = "";
    GITHUB_REDIRECT_URL = "http://localhost:8080/auth/github/callback";
  };

  # 4. Custom scripts for development ease
  scripts.run-server.exec = "go run ./cmd/cloud-slides/main.go --http=:8080 --ssh=:2222 --db=data/cloud-slides.db";
  scripts.run-tests.exec = "go test -v ./...";

  # 5. Greeting on shell entry
  enterShell = ''
    echo "🌌 Welcome to the Cloud-Slides development environment!"
    echo "Available commands:"
    echo "  - run-server : Launch the HTTP (port 8080) and SSH (port 2222) servers"
    echo "  - run-tests  : Run the full Go test suite"
  '';
}
