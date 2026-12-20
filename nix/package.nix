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

    # Man pages for both binaries (docs/man/*.1):
    #   man arbiter, man catalog-convert
    install -Dm644 docs/man/arbiter.1 $out/share/man/man1/arbiter.1
    install -Dm644 docs/man/catalog-convert.1 $out/share/man/man1/catalog-convert.1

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

    # Optional catalog refresh (#66), same linking. Arbiter never fetches;
    # this oneshot regenerates the catalog from the mapping's sources (URLs
    # included) and asks the running instance to reload. Enable the timer:
    #   systemctl --user enable --now arbiter-catalog.timer
    cat > $out/lib/systemd/user/arbiter-catalog.service <<EOF
    [Unit]
    Description=Regenerate Arbiter's model catalog
    After=network-online.target
    Wants=network-online.target

    [Service]
    Type=oneshot
    WorkingDirectory=%E/arbiter
    ExecStart=$out/bin/catalog-convert -mapping %E/arbiter/mapping.yaml -config %E/arbiter/arbiter.yaml -out %E/arbiter/catalog.yaml
    ExecStartPost=-/usr/bin/env curl -fsS -X POST http://127.0.0.1:8080/admin/reload
    EOF

    cat > $out/lib/systemd/user/arbiter-catalog.timer <<EOF
    [Unit]
    Description=Regenerate Arbiter's model catalog on a schedule

    [Timer]
    OnCalendar=daily
    Persistent=true
    RandomizedDelaySec=10m

    [Install]
    WantedBy=timers.target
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
