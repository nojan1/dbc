{
  description = "dbc - query databases through named, persistent connections";

  inputs.nixpkgs.url = "github:NixOS/nixpkgs/nixos-unstable";

  outputs =
    { self, nixpkgs }:
    let
      systems = [
        "x86_64-linux"
        "aarch64-linux"
        "x86_64-darwin"
        "aarch64-darwin"
      ];
      forAllSystems = f: nixpkgs.lib.genAttrs systems (system: f nixpkgs.legacyPackages.${system});
      version = "0.1.0+${self.shortRev or self.dirtyShortRev or "dirty"}";
      mkDbc = pkgs: pkgs.callPackage ./nix/package.nix { inherit version; };
    in
    {
      packages = forAllSystems (pkgs: rec {
        dbc = mkDbc pkgs;
        default = dbc;
      });

      overlays.default = final: _prev: { dbc = mkDbc final; };

      # NixOS: imports = [ dbc.nixosModules.default ]; programs.dbc.enable = true;
      nixosModules.default = import ./nix/module.nix mkDbc;

      # Evaluates NixOS configurations using the module (no VM needed).
      checks.x86_64-linux = {
        nixos-module = import ./nix/module-test.nix {
          inherit nixpkgs;
          module = self.nixosModules.default;
        };

        # Runs the test suite against a throwaway PostgreSQL server.
        postgres-integration =
          let
            pkgs = nixpkgs.legacyPackages.x86_64-linux;
          in
          (mkDbc pkgs).overrideAttrs (old: {
            pname = "dbc-postgres-integration";
            nativeCheckInputs = (old.nativeCheckInputs or [ ]) ++ [
              pkgs.postgresql
              pkgs.postgresqlTestHook
            ];
            # postgresqlTestHook exports PGHOST/PGUSER/PGDATABASE (after this
            # runs); pgx fills in whatever the DSN leaves out from them.
            preCheck = (old.preCheck or "") + ''
              export DBC_TEST_POSTGRES_DSN="application_name=dbc-test"
            '';
            checkFlags = [ "-run=Postgres" ];
          });

        # Runs the test suite against a throwaway MariaDB server.
        mysql-integration =
          let
            pkgs = nixpkgs.legacyPackages.x86_64-linux;
          in
          (mkDbc pkgs).overrideAttrs (old: {
            pname = "dbc-mysql-integration";
            nativeCheckInputs = (old.nativeCheckInputs or [ ]) ++ [ pkgs.mariadb ];
            preCheck = (old.preCheck or "") + ''
              db=$NIX_BUILD_TOP/mysql
              mariadb-install-db --no-defaults --datadir=$db/data \
                --auth-root-authentication-method=normal >/dev/null
              mariadbd --no-defaults --datadir=$db/data --socket=$db/sock \
                --skip-networking --pid-file=$db/pid &
              for _ in $(seq 60); do [ -S $db/sock ] && break; sleep 0.5; done
              mariadb --no-defaults -S $db/sock -uroot -e 'CREATE DATABASE IF NOT EXISTS test'
              export DBC_TEST_MYSQL_DSN="root@unix($db/sock)/test"
            '';
            postCheck = (old.postCheck or "") + ''
              kill $(cat $db/pid)
            '';
            checkFlags = [ "-run=MySQL" ];
          });
      };

      devShells = forAllSystems (pkgs: {
        default = pkgs.mkShell {
          packages = with pkgs; [
            go
            gopls
            gotools
          ];
          env.CGO_ENABLED = "0";
        };
      });

      formatter = forAllSystems (pkgs: pkgs.nixfmt);
    };
}
