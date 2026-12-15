{
  lib,
  buildGoModule,
  installShellFiles,
  stdenv,
  version ? "dev",
}:

buildGoModule {
  pname = "dbc";
  inherit version;

  src = lib.fileset.toSource {
    root = ../.;
    fileset = lib.fileset.unions [
      ../go.mod
      ../go.sum
      ../main.go
      ../internal
    ];
  };

  # Update after changing dependencies: set to lib.fakeHash, run
  # `nix build`, and copy the hash from the error message.
  vendorHash = "sha256-nq+QI5//NDU5BGHO6wq8PK49327gnI4BmVxdQ5SoqIs=";

  env.CGO_ENABLED = 0;
  ldflags = [
    "-s"
    "-w"
    "-X main.version=${version}"
  ];

  nativeBuildInputs = [ installShellFiles ];

  postInstall = lib.optionalString (stdenv.buildPlatform.canExecute stdenv.hostPlatform) ''
    installShellCompletion --cmd dbc \
      --bash <($out/bin/dbc completion bash) \
      --fish <($out/bin/dbc completion fish) \
      --zsh <($out/bin/dbc completion zsh)
  '';

  meta = {
    description = "Query databases through named connections kept open by a background daemon";
    mainProgram = "dbc";
    license = lib.licenses.mit;
    platforms = lib.platforms.unix;
  };
}
