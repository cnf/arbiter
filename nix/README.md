# Nix

The flake at the repo root builds Arbiter and ships two modules:

| Output | What it is |
|---|---|
| `packages.<system>.default` (`.arbiter`) | `arbiter` and `catalog-convert`, man pages, example configs in `share/arbiter/`, plain systemd user units in `lib/systemd/user/` |
| `overlays.default` | adds `pkgs.arbiter` |
| `nixosModules.default` | `services.arbiter` as a **system** service (socket by default, for use behind Caddy) |
| `homeManagerModules.default` (alias `homeModules.default`) | `services.arbiter` as a **user** service |

The version is the commit (`git-<shortrev>[-dirty]-<YYYYMMDD>`). A flake cannot
see tags. To set a release name, override it with
`arbiter.packages.${system}.default.override { version = "1.2.3"; }`.

## Adding the input

```nix
{
  inputs.arbiter.url = "github:cnf/arbiter";
  # Optional: build against your own nixpkgs. go.mod's `go` directive must be
  # satisfiable by that channel's Go.
  inputs.arbiter.inputs.nixpkgs.follows = "nixpkgs";
}
```

Try it without installing:

```bash
nix run github:cnf/arbiter -- -config ./arbiter.yaml
nix build github:cnf/arbiter && ls result/share/arbiter
```

## System-wide (NixOS)

```nix
{ inputs, ... }:
{
  imports = [ inputs.arbiter.nixosModules.default ];

  services.arbiter = {
    enable = true;
    environmentFile = "/run/secrets/arbiter.env";   # ANTHROPIC_API_KEY=...
    settings = {
      providers.anthropic = {
        type = "anthropic";
        endpoint = "https://api.anthropic.com";
        key = "\${ANTHROPIC_API_KEY}";   # resolved at runtime, not stored
      };
      storage = { path = "arbiter.db"; capture_content = true; };
      # ... routers, aliases: see docs/configuration.md
    };
  };

  services.caddy = {
    enable = true;
    virtualHosts."arbiter.example.com".extraConfig = ''
      # Any forward_auth backend that sets X-Webauth-User (e.g. Tailscale's
      # nginx-auth, Authelia); the address is a placeholder.
      forward_auth unix//run/tailscale-nginx-auth/tailscale-nginx-auth.sock {
        uri /auth
        copy_headers X-Webauth-User
      }
      reverse_proxy unix//run/arbiter/arbiter.sock
    '';
  };
}
```

Defaults:

- **Listener:** unix socket `/run/arbiter/arbiter.sock`, mode 0770, group
  `arbiter`. Set `socket = null;` to listen on TCP `bind:port` instead
  (default `127.0.0.1:8080`).
- **Caddy access:** `caddyAccess` defaults to `services.caddy.enable` and adds
  Caddy's user to the `arbiter` group so it can reach the socket. Another proxy
  needs its user in `group` the same way.
- **Admin gate:** `settings.admin.forward_auth_header` defaults to
  `"X-Webauth-User"`. Every `/admin` request without that header gets a 401,
  so your proxy must set it, as `copy_headers` does above. This is only a
  presence check, which is safe because nothing but the proxy can reach the
  socket. Override it with your own value, or set it to `null` to turn the
  gate off.
- **Config:** `settings` is written to `/etc/arbiter/arbiter.yaml`, owned by
  `arbiter` with mode 0440. The file is copied, not symlinked, so
  `nixos-rebuild switch` replaces it in place and Arbiter hot-reloads it with
  no restart. To manage the file by hand, point `configFile` at another path;
  `settings` is then not written.
- **Service:** runs as system user `arbiter`. State lives in
  `/var/lib/arbiter`, so a relative `storage.path` lands there.

`settings` holds only the admin block until you add providers. Arbiter will
not start with no providers configured.

Secrets: anything in `settings` ends up in the world-readable Nix store. Put
keys in `environmentFile` (sops-nix, agenix, ...) and reference them as
`${VAR}`.

### Catalog refresh

```nix
services.arbiter.catalog = {
  enable = true;
  mappingSettings = {
    sources = [ { name = "md"; path = "https://models.dev/api.json?type=all"; } ];
    providers.anthropic = { source = "md"; provider = "anthropic"; };
  };
  # schedule = "weekly";   # OnCalendar=, default "daily"
};
```

This adds an `arbiter-catalog` oneshot service and a timer. The service runs
`catalog-convert` against `catalog.mapping` (default
`/etc/arbiter/mapping.yaml`, written from `mappingSettings` when that is set)
and writes `catalog.output` (default `/var/lib/arbiter/catalog.yaml`). It then
calls `POST /admin/reload` over the socket, or over TCP when `socket = null`,
sending the forward-auth header. A failed run writes nothing and skips the
reload. Arbiter itself never fetches anything.

The catalog does not exist until the first run, and Arbiter refuses a
`model_catalog_file` that is missing. So run the job once
(`systemctl start arbiter-catalog`), then add
`model_catalog_file = "/var/lib/arbiter/catalog.yaml";` to `settings`.

### CLIProxyAPI

On NixOS, CLIProxyAPI is configured with nixpkgs' own `services.cliproxyapi`
module, not this one. Point an Arbiter provider at it and, if you want, order
the units:

```nix
services.cliproxyapi.enable = true;   # listens on 127.0.0.1:8317 by default
services.arbiter.settings.providers.claude = {
  type = "anthropic";
  endpoint = "http://127.0.0.1:8317";
  billing = "subscription";
};
systemd.services.arbiter = {
  wants = [ "cliproxyapi.service" ];
  after = [ "cliproxyapi.service" ];
};
```

### NixOS options

| Option | Default | |
|---|---|---|
| `enable` | `false` | |
| `package` | this flake's build | |
| `settings` | `{ admin.forward_auth_header = "X-Webauth-User"; }` | arbiter.yaml contents |
| `configFile` | `/etc/arbiter/arbiter.yaml` | `-config`; another path means hand-managed |
| `environmentFile` | `null` | systemd `EnvironmentFile=` |
| `socket` | `/run/arbiter/arbiter.sock` | `null` = TCP |
| `bind`, `port` | `127.0.0.1`, `8080` | TCP only |
| `user`, `group` | `arbiter` | created when left at default |
| `caddyAccess` | `services.caddy.enable` | Caddy's user joins `group` |
| `extraArgs` | `[ ]` | |
| `catalog.enable` | `false` | timer + oneshot |
| `catalog.mappingSettings` | `null` | mapping.yaml contents |
| `catalog.mapping` | `/etc/arbiter/mapping.yaml` | |
| `catalog.output` | `/var/lib/arbiter/catalog.yaml` | |
| `catalog.schedule` | `daily` | |
| `catalog.reload` | `true` | |
| `catalog.forwardAuthHeader` | `settings.admin.forward_auth_header` | |

## Per user (home-manager)

```nix
{ inputs, ... }:
{
  imports = [ inputs.arbiter.homeManagerModules.default ];

  services.arbiter = {
    enable = true;
    # socket = "%t/arbiter.sock";   # default: TCP 127.0.0.1:8080
    # settings = { ... };           # null (default) = hand-managed file
    environmentFile = "%h/.config/arbiter/env";
  };
}
```

- **Config:** with `settings = null` (the default) you manage
  `~/.config/arbiter/arbiter.yaml` yourself. On the first activation, an empty
  or missing config dir is seeded with the shipped examples; they keep their
  `.example` names, so copy `arbiter.example.yaml` to `arbiter.yaml`. Setting
  `settings` instead generates the file.
- **Service:** the user unit `arbiter.service` keeps its state in
  `~/.local/state/arbiter`. To keep it running without a login session, enable
  lingering with `loginctl enable-linger`.
- **Secrets:** `secretspec.enable = true;` wraps the service in
  `secretspec run` (`secretspec.{file,provider,profile}`). Without a desktop
  keyring, use a `file://` or `dotenv://` provider.
- **Catalog refresh:** `catalog.enable = true;` works as on NixOS, with paths
  in the config dir. Set `catalog.forwardAuthHeader` if you configured
  `forward_auth_header`.
- **CLIProxyAPI:** `cliproxyapi.enable = true;` runs it as a user service as
  well, and Arbiter's unit `Requires=` it. Its options are
  `cliproxyapi.{package,settings,configFile,environmentFile,extraArgs}`.

## Without either module

The package carries plain user units:

```bash
nix build github:cnf/arbiter
systemctl --user link ./result/lib/systemd/user/arbiter.service
systemctl --user enable --now arbiter
# optional catalog refresh
systemctl --user link ./result/lib/systemd/user/arbiter-catalog.{service,timer}
systemctl --user enable --now arbiter-catalog.timer
```

They read `~/.config/arbiter/arbiter.yaml` and `~/.config/arbiter/env`, and
listen on `127.0.0.1:8080`.

## Maintaining

`vendorHash` in `nix/package.nix` changes whenever `go.mod`/`go.sum` change.
Set it to `lib.fakeHash`, build, and paste the `got:` hash.
