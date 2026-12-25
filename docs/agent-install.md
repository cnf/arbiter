# Arbiter agent instructions — setting Arbiter up for someone

This is a decision procedure for setting up Arbiter (the LLM proxy/gateway) for a human operator. It is terse and imperative by design: an agent following it should never need to guess where a file goes, what a config key means, or which classifier goes first.

## 0. Ask before acting

Arbiter has no authentication inside the app. Access is external (tailnet + reverse proxy doing `forward_auth`). Before touching anything, confirm with the operator:

1. **Deployment shape**: release binary or container image (`ghcr.io/cnf/arbiter`)? Do not mix them in one walkthrough. `devenv` is the development environment for working *on* Arbiter, not a way to deploy it — never use it for an install.
2. **Providers**: which upstream(s) — OpenAI, Anthropic, Ollama/OpenAI-compatible? Any decision models (jeV, listed under a provider's `decisions:`) or embedding models (`embeddings:`)? Real endpoints and model names only; no placeholders.
3. **Clients**: which clients will point at Arbiter (Hermes, opencode, Claude Code, hand-rolled)? The operator hands you their client base URL; you do not edit their client config without being asked.
4. **Persistence**: do they want the event store (`storage.path`) on? Off by default.

Never guess API keys, model names, or endpoints. If the operator hasn't supplied them, stop and ask.

## 1. Pick exactly one install path

**Release binary:**

Every release publishes zips for linux/darwin (amd64, arm64) and windows (amd64). Each holds `arbiter`, `catalog-convert` and `arbiter.example.yaml` in an `arbiter-<os>-<arch>/` directory.

```bash
curl -LO https://github.com/cnf/arbiter/releases/latest/download/arbiter-linux-amd64.zip
unzip arbiter-linux-amd64.zip && cd arbiter-linux-amd64
cp arbiter.example.yaml arbiter.yaml
# edit arbiter.yaml for your providers/routing
./arbiter --config arbiter.yaml          # foreground; binds 127.0.0.1:8080
```

Pick the zip matching the operator's OS/arch. The binary binds loopback by default (`--bind 127.0.0.1`, `--port 8080`); `--socket <path>` listens on a unix socket instead.

**Container:**

```bash
docker compose pull
docker compose run --rm arbiter sh -c 'exit'   # copies bundled examples into arbiter-data/
cp arbiter-data/examples/arbiter.example.yaml arbiter.yaml
# edit arbiter.yaml for your providers/routing
# uncomment the ./arbiter.yaml:/config/arbiter.yaml volume mount in compose.yaml
docker compose up -d
curl http://localhost:8080/health
```

Notes: the container binds `0.0.0.0` inside (`BINDHOST`); publish `PORT` (default 8080). `localhost` inside the container means the container. To reach a provider on the host use `host.docker.internal` — on Linux that name only exists if you add `extra_hosts: ["host.docker.internal:host-gateway"]` to the service in `compose.yaml`. `${VAR}` in config expands from the container env; pass credentials explicitly via Compose environment / `.env`. The working directory is `/app`, which is not a volume: set `storage.path: "/data/arbiter.db"` so the event store lands in the mounted `arbiter-data/`.

Building from source is for development on Arbiter itself (`docs/getting-started.md`, inside `devenv`); it is not an install path.

## 2. Write a minimal config first

One provider, one pinned alias, one catch-all policy rule, optional `storage.path`. Features (classifiers, guardrails, groups, catalog) are added *after* the smoke test passes.

```yaml
version: "1.0"
providers:
  local:
    type: "openai-chat"
    endpoint: "http://localhost:11434/v1"
    models: ["llama3.2"]
aliases:
  cheap-local:
    type: "pinned"
    provider: "local"
    model: "llama3.2"
routers:
  - name: "primary"
    type: "policy"
    config:
      rules:
        - when: {}
          target: "cheap-local"
storage:
  path: "arbiter.db"   # container: "/data/arbiter.db"; omit the block for no persistence
```

Rules before you go further:

- Unknown fields are **hard errors** — read the config error (it names the field and line), never ignore it.
- A provider with no `key:` is fine for local runtimes; cloud providers read `${VAR}` from the environment.
- An alias may **not** share a name with a provider. Name them differently.
- A rule routes to a pinned/group alias (`target:`) or straight to a provider (`provider:`) — never to a force-alias like `auto: {force: {}}`. Force-aliases fill axes and hand the decision back to the rules; they are entry points for clients, never destinations. A rule targeting one loads cleanly and fails **per request**, not at startup.
- An unset `${VAR}` is left in place as the literal text `${VAR}` — config load succeeds, and the upstream later rejects the request (typically an auth error, because the key sent is the string `${VAR}`). Check every referenced variable is set in the environment Arbiter runs in before starting it.

Copy the per-feature examples rather than assembling config from prose. Container: they are in `arbiter-data/examples/` after the first run. Release binary: the zip only ships `arbiter.example.yaml`; the per-feature files are at `https://github.com/cnf/arbiter/tree/main/docs/examples`. `arbiter.example.yaml` is the annotated everything-in-one reference.

## 3. Classifier ordering — the most common mistake

Classifiers run in declared order, and `only_if_unset` gates a model-backed classifier (llm/decisions): it is skipped — no upstream call, no cost — when every axis it fills is already non-empty.

**Correct shape: cheap heuristic first, expensive model-backed classifier gated after.**

```yaml
classifiers:
  - name: "domain-heuristic"
    type: "heuristic"
    axis: "domain"
    config:
      keywords:
        code_generation: ["write", "refactor"]
        reasoning: ["explain", "analyze", "debug"]
  - name: "routing-decisions"
    type: "decisions"
    only_if_unset: true   # skip unless its axes are still empty
    config:
      alias: "jev"        # must land on a model under a provider's decisions: — required
      questions:
        domain:
          axis: "domain"
          type: "choice"
          labels:
            code_generation: "..."
            reasoning: "..."
            chat: "..."
            none: "..."
          escape: "none"
      fallback: "domain-heuristic"
```

Do **not** put the decisions classifier before the heuristic — if it runs first it fills `domain`, and nothing below it matters; worse, you pay for a model call on every request.

Do **not** tell the operator a decisions (jeV) model "can't answer queries." That is the point: it answers **typed questions** (choice / noul / score) in one call, each with a real probability, and nothing is parsed so off-list answers are impossible. It is not a chat model — do not prompt it like one.

## 4. Run and verify — do not declare done on faith

Start Arbiter first and leave it running (binary: its own terminal or as a service; container: `docker compose up -d`, logs via `docker compose logs arbiter`). The checks below run from a second shell — the binary runs in the foreground, so commands chained after it never execute.

```bash
# 1. Health
curl -s http://127.0.0.1:8080/health
# {"status":"ok"}

# 2. One real request per client type, using the alias you configured
curl -s http://127.0.0.1:8080/chat/completions \
  -H 'Content-Type: application/json' \
  -d '{"model":"cheap-local","messages":[{"role":"user","content":"write a function to sort a list"}]}'

# 3. Why it went where it went (needs storage.path)
curl -s http://127.0.0.1:8080/admin/requests
```

Verification checklist, all must pass:

- Startup log has no `failed to load config` (the loader is strict; the error names the field and line).
- Startup log shows `listening addr=...` and, if `storage.path` set, `event store enabled`.
- `GET /health` returns `{"status":"ok"}`.
- A real request returns a completion, not an error.
- `GET /admin/requests` returns a row with the `provider`/`model` it actually went to; read `routing_rationale` — it is the answer to "why did this go there."
- If the UI is empty or `/admin/requests` errors with `event store disabled`, `storage.path` was unset; set it.

If a rule targeted a force-alias, each request fails with `alias "auto" is a force-alias and selects no provider/model; rules must target a pinned or group alias` — change the rule target to a pinned/group alias or a provider.

## 5. Hand back, don't edit

When the smoke test passes, give the operator:

- The exact `arbiter.yaml` you wrote (or the diff against `arbiter.example.yaml`).
- The client base URL: `http://127.0.0.1:8080` (loopback default — do not change `--bind` without putting a reverse proxy in front).
- The exact client config snippet for their client (base URL + model alias name), so they paste it themselves.

You do not edit their client config, their shell profile, or their reverse proxy unless asked.
