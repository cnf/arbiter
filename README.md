# <img src="internal/ui/static/favicon.svg" width="28" height="28" alt="" align="center"> Arbiter

An LLM proxy/gateway with transparent routing decisions, composable classification axes, and independent observability.

Arbiter sits between LLM clients (Hermes, opencode, Claude Code, anything that
speaks the OpenAI or Anthropic API) and the providers behind them. It routes
each request wherever you have decided it should go, and it records every
request — including the ones Arbiter itself made — so what happened is
inspectable afterwards rather than reconstructed from logs.

## What Arbiter is for

Its job, in one line: **see what is actually happening.** A proxy that hides its
decisions is worse than no proxy, so nothing here is invisible by design. A
request that failed to route, a request a guardrail refused, a call Arbiter made
to a model to classify something — all of them are requests, and all of them
leave a row you can look at. `?errors` on the request list, the Discovery page,
and a session's turn-by-turn transcript are three views onto the same store.

Concretely, it gives you:

- **Every request recorded, with the reason it was routed that way.** Each row
  carries a one-line rationale (`policy router "policy": domain="code_generation" difficulty="" capabilities=[] workload="" -> alias "cheap-claude" -> claude/haiku`),
  so a routing decision never has to be guessed from the response.
- **Routing you write in config, not in code.** Classifiers turn a request into
  independent axes (`domain`, `difficulty`, `workload`, `capabilities`, `tags`); aliases
  name a target; policy rules match on the axes. Stacked conditions, not a
  bag of `if` statements.
- **One endpoint in front of many providers.** OpenAI-shaped and Anthropic-shaped
  requests both come in; either wire format can go out, to any mix of cloud
  providers and local runtimes.
- **Cross-format translation.** A Hermes conversation (OpenAI wire) can be served
  by Claude (Anthropic wire) and vice versa. Attachments survive the trip.
- **Guardrails as composable hooks.** System-prompt injection, rate limiting, and
  stripping client-injected preamble text are three instances of one mechanism.
- **A spend and latency record.** Cost, token counts, cache reads, and per-request
  latency are stored per request, aggregatable by provider, model, epoch, and
  session.

## What Arbiter deliberately is not

These are design decisions, not a backlog. Re-proposing them is re-litigating
something already settled.

- **Not multi-user.** It is built for one operator: a single-user deployment,
  single-digit concurrency at worst, about one client at a time. Machinery sized
  for multi-tenant traffic — sharding, collision guardrails, per-tenant quotas —
  is deliberately absent.
- **No authentication inside the app.** Access control belongs to the
  deployment: a tailnet plus a reverse proxy doing `forward_auth`. The one
  in-app affordance is a presence-only header check on `/admin/*` so your proxy
  can gate it. The admin surface binds to loopback by default for the same
  reason.
- **Not a router for arbitrary client metadata.** Routing keys on the request
  itself, not on client identity. Session affinity prefers a header the client
  actually sends (`X-Session-Id` by default); when there isn't one, Arbiter
  derives a stable key by hashing the conversation's own prefix — system prompt
  plus the first text-bearing user turn — rather than inventing an identifier.
  When that prefix is too short to be distinctive (a bare `"hi"` and nothing
  else) it declines to pin at all, because merging two unrelated conversations
  is worse than not grouping them.
- **Not an embedded platform.** Memory, search, and MCP hosting stay external
  services reached over HTTP. Arbiter proxies and observes; it does not become
  the thing being observed.
- **Currently out of scope:** `/v1/audio/*` (multipart file uploads — a
  different ingress shape from this pipeline's JSON-in → JSON/SSE-out),
  `/v1/images/*` (priced per image, which the catalog cannot hold),
  `/v1/moderations`, and the realtime WebSocket API. None is called by the
  clients in use today. These are "not now" rather than "never".

## Not built yet

Real gaps, tracked on the issue board rather than silently dropped. Listed so a
reader does not discover them as surprises.

- **`/v1/audio/*`** (multipart file uploads — a different ingress shape from
  this pipeline's JSON-in → JSON/SSE-out). Not called by the clients in use
  today; not now rather than never — it would be a new ingress shape, not a
  variation on an existing one.

## Where to start

- **New to this?** **[docs/getting-started.md](docs/getting-started.md)** — build
  it, give it a provider, send a request, see the row it left.
- **Running the container image:** **[CONTAINER.md](docs/CONTAINER.md)** — image
  behavior, environment variables, and the Compose quick start.
- **Installing with an LLM agent:** **[docs/agent-install.md](docs/agent-install.md)** —
  point your agent at this file; it is the step-by-step install and verify
  procedure written for agents.
- **Pointing a client at it:** **[docs/clients.md](docs/clients.md)** — endpoints,
  streaming, attachments, session affinity, prompt caching.
- **Deciding where requests go:** **[docs/routing.md](docs/routing.md)** —
  the `model` precedence, group selection, capability-aware rules, and the
  three ways a request gets classified.
- **Every config key:** **[docs/configuration.md](docs/configuration.md)** —
  the complete loadable example, and where each subsystem's docs pick up from
  there.
- **Reading what it recorded:** **[docs/observability.md](docs/observability.md)** —
  the event store, the admin UI, the live tail, grouping, discovery.
- **Controlling what goes through:** **[docs/guardrails.md](docs/guardrails.md)** —
  system-prompt injection, rate limiting, prompt rewriting.

## Screenshots

<img src="docs/screenshots/Arbiter — overview.png" width="50%" alt="Overview" align="center"><img src="docs/screenshots/Arbiter — discovery-a.png" width="50%" alt="Discovery" align="center">

<img src="docs/screenshots/Arbiter — sessions.png" width="50%" alt="Sessions" align="center"><img src="docs/screenshots/Arbiter — transscript.png" width="50%" alt="Transscript" align="center">

---

## Building

All development happens in devenv (the host is not expected to have a Go
toolchain or C compiler — cgo dependencies need devenv's toolchain):

```bash
devenv shell
go build -o arbiter ./cmd/arbiter
```

Or use the dev script:

```bash
devenv shell
dev  # runs air (hot reload)
```

`devenv shell` offers these scripts: `dev` (air, hot reload), `test`
(`devenv test`), `lint`, `arch-check` (the import rules in `pitlord.json`;
needs the Warlock toolchain installed), `docs` (`go doc -http`), and `mock`
(fire the same streaming request at fakellm and at arbiter, to compare).

Run everything through the devenv process manager (`devenv processes up/down`),
which starts fakellm (port 5665) before arbiter (port 8080). Note: builds,
tests, git commits, and anything touching secrets must run inside `devenv shell`; secrets access requires a reason (`SECRETSPEC_REASON="..."` or
`--reason`).

Two flags control where arbiter listens: `--bind` (default `127.0.0.1`) and
`--port` (default `8080`), or `--socket <path>` for a unix socket, which
overrides both. Loopback is the default on purpose — see [Admin surface and
access](docs/observability.md#admin-surface-and-access).

## Endpoints

The full endpoint surface, the streaming contract, attachments, session
affinity and prompt caching are documented in
**[docs/clients.md](docs/clients.md)**.

The short version: `POST /v1/messages` (Anthropic) and `POST /chat/completions` (OpenAI), `POST /v1/responses`, `POST /v1/embeddings`, `POST /v1/rerank`, `GET /v1/models`, `GET /health`. Both chat
endpoints stream in the wire format of the request.

## Project Structure

```
arbiter/
├── cmd/
│   ├── arbiter/          # main entry point; wires config -> pipeline
│   └── catalog-convert/  # litellm price list -> model_catalog file
├── internal/
│   ├── http/             # ingress: proxy endpoints, SSE flushing, trace IDs, /admin/* (reload + stats)
│   ├── pipeline/         # request lifecycle: normalize -> guardrails -> classify -> force -> route -> upstream
│   ├── router/           # routing: policy rules, simple default/fallback, alias resolution
│   ├── classifier/       # per-axis routing signals (domain, difficulty, cost class, capabilities)
│   ├── guardrail/        # composable pre/post hooks (system prompt, rate limit, prompt rewrite)
│   ├── quota/            # upstream quota/credit lookups (displayed on the Overview)
│   ├── translator/       # Anthropic <-> OpenAI <-> Normalized conversions (incl. SSE events)
│   ├── upstream/         # provider HTTP calls, SSE reading, response parsing
│   ├── logging/          # single structured logging path (JSON, trace-correlated)
│   ├── store/            # sqlite event store: schema, async writer, content store, Reader
│   ├── ui/               # admin web UI: embedded templates + assets, htmx fragments
│   └── config/           # arbiter.yaml loading (strict: unknown fields rejected)
├── pkg/
│   ├── types/            # Normalized* request/response/stream types (the hub)
│   └── errors/           # typed errors with HTTP status mapping
├── devenv.nix
└── go.mod
```

## Architecture

Hub-and-spoke: every wire format converts to/from a `NormalizedRequest` /
`NormalizedResponse` / `NormalizedStreamEvent` and never directly to another
wire format. Adding a provider wire format means adding one spoke (to/from
Normalized), not an N×N matrix. The HTTP layer knows the caller's format from
which endpoint was hit; routing picks a provider, and the provider's `type`
field selects the outbound wire format (`anthropic`, `openai-responses`,
`openai-chat`, `ollama` — the last being OpenAI-compatible transport, preserving provider identity).

## Configuration

`arbiter.yaml` (path configurable via `--config`), hot-reloaded, strict on
unknown fields, and documented in full — every key, the complete loadable
example, and where each subsystem's docs pick up from there — in
**[docs/configuration.md](docs/configuration.md)**. The repository root ships
`arbiter.example.yaml`, a fuller annotated worked example — copy it to
`arbiter.yaml` (or pass `--config`) to use it as a starting point.

## Testing

```bash
devenv shell
test   # go test -race ./...
```

For live end-to-end checks, `devenv processes up` runs a fake LLM
([fakellm](https://github.com/1dg618/fakellm), config at
`support/fakellm.yaml`) alongside arbiter, and the `mock` script fires the
same streaming request at both to compare:

```bash
devenv shell
mock
```

## Design Principles

- **Transparency over magic**: every routing decision explains itself in one line
- **External services stay external**: memory, search, MCP hosting → HTTP calls, not embedded
- **Hooks over special cases**: guardrails are composable pre/post hooks, not special logic
- **Composable routing**: independent axes (domain, cost tier, latency, capability) stacked together
