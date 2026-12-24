{
  lib,
  buildGoModule,
  installShellFiles,
  makeWrapper,
  gitMinimal,
  nix,
  openssh,
  shellcheck-minimal,
}:

buildGoModule (finalAttrs: {
  pname = "nixplore";
  version = "0.1.0";

  src = lib.fileset.toSource {
    root = ../.;
    fileset = lib.fileset.unions [
      ../cmd
      ../internal
      ../go.mod
      ../go.sum
    ];
  };
  vendorHash = "sha256-oadR665Q8TVaaj0/Nla5FqNNTSOjM8TmW5dSP2u8T68=";

  env.CGO_ENABLED = 0;
  ldflags = [
    "-s"
    "-X nixplore/internal/app.Version=${finalAttrs.version}"
  ];

  nativeBuildInputs = [
    installShellFiles
    makeWrapper
  ];

  # The tests take longer than the rest, "nix flake check" runs them.
  doCheck = false;
  nativeCheckInputs = [
    gitMinimal
    nix
    openssh
    shellcheck-minimal
  ];
  preCheck = ''
    export HOME=$TMPDIR
  '';

  postInstall = ''
    installShellCompletion --cmd nixplore \
      --bash <($out/bin/nixplore completion bash) \
      --fish <($out/bin/nixplore completion fish) \
      --zsh <($out/bin/nixplore completion zsh)
    # The programs of the system come first, they fit its Nix.
    wrapProgram $out/bin/nixplore --suffix PATH : ${
      lib.makeBinPath [
        gitMinimal
        nix
        openssh
      ]
    }
  '';

  meta = {
    description = "Make Nix configurations in the browser, on the command line and with AI agents";
    license = lib.licenses.mit;
    mainProgram = "nixplore";
    platforms = lib.platforms.unix;
  };
})
