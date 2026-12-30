{
  pkgs,
  lib,
  config,
  inputs,
  ...
}:

{
  env.GREET = "Arbiter";
  env.LITELLM_URL = config.secretspec.secrets.LITELLM_URL or "";
  env.LITELLM_API_KEY = config.secretspec.secrets.LITELLM_API_KEY or "";

  packages = [
    pkgs.git
    pkgs.gh
    pkgs.gitleaks
    pkgs.httpie
    pkgs.go
    pkgs.air
    pkgs.gopls
    pkgs.gotools
    pkgs.golangci-lint
    pkgs.sqlite
    pkgs.logdy
    pkgs.govulncheck
  ];

  languages.go = {
    enable = true;
    delve.enable = true;
  };

  languages.python = {
    enable = true;
    venv = {
      enable = true;
      requirements = ''
        fakellm
        lizard
      '';
    };
};

  git-hooks.hooks = {
    golangci-lint.enable = true;
    ripsecrets.enable = true;
    gitleaks = {
      enable = true;
      #entry = "${lib.getExe pkgs.gitleaks} git --pre-commit --redact --staged --verbose";
      pass_filenames = false;
    };
  };

  enterTest = ''
    go test -race ./...
  '';


  scripts = {
    docs.exec = "go doc -http";
    dev.exec = "air";
    test.exec = "devenv test";
    lint.exec = "golangci-lint run";
    # Import rules from pitlord.json. Pitlord reads the last index, so refresh
    # it first. Arcana 0.7.0 can fail to update its own state after repeated
    # edits; that state is derived, so drop it and build it again.
    arch-check.exec = ''
      set -e
      cd "$DEVENV_ROOT"
      if [ ! -d .warlock/lexicon ]; then
        lexicon init --repo .
      fi
      refresh() { lexicon scan --repo . && arcana sync; }
      if ! refresh; then
        echo "arch-check: refresh failed, retrying with a new Arcana state"
        rm -rf .warlock/arcana
        refresh || exit 1
      fi
      pitlord check --policy pitlord.json
    '';
    mock.exec = ''
      http --check-status -S POST :5665/chat/completions model="mock-llm" messages[0]["role"]="user" messages[0]["content"]="what color is the sky?" stream:=true
      http --check-status -S POST :8080/chat/completions model="mock-llm" messages[0]["role"]="user" messages[0]["content"]="what color is the sky?" stream:=true

    '';
    make.exec = ''
      GOOS=linux GOARCH=amd64 go build -o build/linux/ ./...

      GOOS=darwin GOARCH=arm64 go build -o build/osx/ ./...

    '';
  };


  processes.arbiter = {
    ports.logdy.allocate = 8312;
    ports.http.allocate = 8080;
    exec = "secretspec run -- go run ./cmd/arbiter --port ${toString config.processes.arbiter.ports.http.value} |logdy --no-analytics -t -p ${toString config.processes.arbiter.ports.logdy.value}";
    ready = {
      http.get = {
        port = config.processes.arbiter.ports.http.value;
        path = "/health";
        # host = "127.0.0.1";  # default
        # scheme = "http";     # default
      };
    };
  };

  processes.mockllm = {
    ports.openai.allocate = 5665;
    exec = "fakellm serve --port 5665 --config support/fakellm.yaml";
    before = ["devenv:processes:arbiter"];
#    ready = {
#      http.get = {
#        port = 5665;
#        path = "/health";
#        # host = "127.0.0.1";  # default
#        # scheme = "http";     # default
#      };
#    };
  };

  tasks."devenv:git-hooks:run".before = lib.mkForce [];
  tasks."devenv:git-hooks:run".after = lib.mkForce [];
  tasks = {
    "arbiter:stop" = {
      exec = "devenv processes down";
      #before = [ "devenv:enterTest" ];
    };
  };

  ## mockllm
  
}
