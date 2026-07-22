{
  description = "Cloud-Slides: Markdown-based presentation server with Web (Reveal.js) and Terminal (SSH) engines";

  inputs = {
    nixpkgs.url = "github:NixOS/nixpkgs/nixpkgs-unstable";
    devenv.url = "github:cachix/devenv";
    systems.url = "github:nix-systems/default";
  };

  outputs = { self, nixpkgs, devenv, systems, ... } @ inputs:
    let
      forEachSystem = nixpkgs.lib.genAttrs (import systems);
    in
    {
      packages = forEachSystem (system:
        let
          pkgs = import nixpkgs { inherit system; };
        in
        {
          default = pkgs.buildGoModule {
            pname = "cloud-slides";
            version = "1.0.0";
            src = ./.;

            # To be populated by running a build and replacing this hash
            vendorHash = "sha256-e78E/9vtuqzTux0AVgFZm/RoV3+yvJH2n5ZgqTN1EkE=";

            # Build-time dependencies
            nativeBuildInputs = [ pkgs.go ];

            meta = with pkgs.lib; {
              description = "Dionysus: Markdown presentation server (Web, Terminal, MCP)";
              homepage = "https://github.com/olafkfreund/dionysus";
              license = licenses.mit;
              mainProgram = "cloud-slides";
            };
          };
        });

      devShells = forEachSystem (system:
        let
          pkgs = import nixpkgs { inherit system; };
        in
        {
          default = devenv.lib.mkShell {
            inherit inputs pkgs;
            modules = [
              ./devenv.nix
            ];
          };
        });
    };
}
