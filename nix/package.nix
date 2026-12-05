{
  lib,
  buildGoModule,
  version ? "dev",
  # Commit stamp for the binary's startup log: { rev; modified; time (RFC 3339) }.
  vcs ? {
    rev = "";
    modified = false;
    time = "";
  },
}:

buildGoModule {
  pname = "arbiter";
  inherit version;

  src = lib.fileset.toSource {
    root = ../.;
    fileset = lib.fileset.unions [
      ../go.mod
      ../go.sum
      ../cmd
      ../internal
      ../pkg
      # Read by tests (doc examples are validated against the config loader).
      ../docs
      ../arbiter.example.yaml
    ];
  };

  vendorHash = "sha256-oCdIeZSmPh0aTFZ3F5jrQCM6HNWRNLBPHUWExYKN/l4=";

  subPackages = [
    "cmd/arbiter"
    "cmd/catalog-convert"
  ];

  env.CGO_ENABLED = 0;
  ldflags = [
    "-s"
    "-w"
    "-X main.vcsRevision=${vcs.rev}"
    "-X main.vcsModified=${lib.boolToString vcs.modified}"
    "-X main.vcsTime=${vcs.time}"
  ];

  postInstall = ''
    install -Dm644 arbiter.example.yaml $out/share/arbiter/arbiter.example.yaml
    install -Dm644 cmd/catalog-convert/mapping.example.yaml $out/share/arbiter/mapping.example.yaml
    cp -r docs/examples $out/share/arbiter/examples

    # Plain user unit for non-home-manager setups:
    #   systemctl --user link $out/lib/systemd/user/arbiter.service
    mkdir -p $out/lib/systemd/user
    cat > $out/lib/systemd/user/arbiter.service <<EOF
    [Unit]
    Description=Arbiter LLM gateway
    After=network-online.target
    Wants=network-online.target

    [Service]
    ExecStart=$out/bin/arbiter -config %E/arbiter/arbiter.yaml -bind 127.0.0.1 -port 8080
    EnvironmentFile=-%E/arbiter/env
    StateDirectory=arbiter
    WorkingDirectory=%S/arbiter
    Restart=on-failure
    RestartSec=5

    [Install]
    WantedBy=default.target
    EOF
  '';

  meta = {
    description = "LLM proxy/gateway with transparent routing decisions";
    homepage = "https://github.com/cnf/arbiter";
    license = lib.licenses.gpl3Only;
    platforms = lib.platforms.unix;
    mainProgram = "arbiter";
  };
}
