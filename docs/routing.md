# Routing

Deciding where a request goes: the precedence a `model` field is resolved
through, how a `group` alias picks a member, capability-aware rules, and the
three ways a request gets classified (heuristic keywords, an LLM call, a
decision model) when nothing else already settled it.

Session affinity — how a conversation is pinned to a provider once a route is
picked — is documented in
**[docs/clients.md](clients.md#session-affinity)**, not here: it's a
client-facing property (what a client can rely on across turns), while this
document is about how a route is chosen in the first place.

## Precedence: how `model` selects a route

The `model` field a client sends selects how a request is routed, in this
precedence order:

1. **A real model name.** If it exactly matches a configured provider's
   declared `models`, the request goes straight to that provider/model. It may
   also carry upstream variant suffixes (see
   [Model variant suffixes](#model-variant-suffixes)).
2. **A session-affinity pin**, if the conversation is already pinned and the
   client is still requesting the same `model` value.
3. **A pinned, latest or group alias.** A client naming a `pinned` or
   [`latest`](#following-the-newest-model-type-latest) alias routes to it
   directly; naming a `group` alias selects a member (its unselected members
   become that route's fallback chain, tried before the global
   `routing.fallback_providers`).
4. **Classify + rules.** Signals are classified per axis (each `heuristic`
   classifier fills the one axis it declares, merged per axis so a
   high-confidence domain match can't starve difficulty), a **force alias** named
   by the client overrides only the axes it declares (`coding` sets domain but
   leaves difficulty to classify), then the first matching policy rule wins. A
   policy router errors when nothing matches, so chain a `simple` router after
   it (or write a catch-all rule) to degrade instead of failing.

A complete, loadable config showing the alias shapes (`force`,
`pinned`, `latest`, `group`) side by side is in
**[docs/examples/router-alias-shapes.yaml](examples/router-alias-shapes.yaml)**.

A force alias may also declare `request_kind:` (see [Declaring what an alias's
traffic IS](#declaring-what-an-aliass-traffic-is-request_kind) below), which
stamps what a request naming it IS onto its stored row, including on the
session-affinity pin that serves turn 2+ of the same conversation. On a pinned
or group alias it is rejected at config load.

A rule's `when` clause can also match `request_kind` — a request's **kind**
(`"title"`, later `"subagent"`) rather than what it's about. It is not a
classification axis (no confidence, no force-alias target — see
`types.Signals.RequestKind`), but it is still a legitimate thing to route on:
a title-generation call is identified by the `request-kind` classifier
(see "Matching a request's own text" below) and a rule like
`when: { request_kind: "title" }` sends it to a cheap/fast alias instead of
whatever model the client happened to name.

A rule's `when` clause can also match `effort` — the reasoning-effort knob the
**client itself sent**, matched verbatim against `types.Signals.ClientEffort`.
The wire spelling depends on the format the client spoke: Anthropic clients
send it as `output_config.effort`, OpenAI clients as `reasoning_effort`. Both
are read into the same signal, so a rule matches regardless of which format
the request arrived in. Like `request_kind` it is a request fact rather than
a classification axis (no confidence, no classifier fills it, no
force-alias targets it), and it is stamped on every path before routing, so a
rule like `when: { effort: "high" }` can send a request that asked for high
effort to the strong model *without* having to override what the client asked
for. Note the value is matched by equality against whatever vocabulary the
client uses (Anthropic's `low`/`medium`/`high`, another client's longer scale)
— there is no cross-vocabulary ordering, only an exact string match.

**When the request crosses wire formats** (an OpenAI-format client served by an
Anthropic-format provider, or the reverse), the reasoning request is mapped,
because the two formats don't express it the same way:

| client sent | upstream wire | sent upstream |
|---|---|---|
| `reasoning_effort: none` | Anthropic | `thinking: {type: disabled}`, no effort |
| `reasoning_effort: <other>` | Anthropic | `output_config.effort: <other>` |
| `thinking: disabled` (no effort) | OpenAI | `reasoning_effort: none` |
| any other `thinking` block | OpenAI | dropped (no thinking field on this wire) |

Effort *values* are never translated between vocabularies. Every mapping is
logged (`reasoning_mapped`) and recorded on the request (`sent_effort`,
`sent_thinking`, `reasoning_note`); the transcript inspector shows the sent
values, marked as changed, next to the client's own. Same format in and out is
passed through untouched.

### Shaping reasoning with `set:`

A rule can also **change** the reasoning request sent upstream, with `set:`
beside (or instead of) its target:

```yaml
rules:
  - when: { request_kind: "title" }
    set: { effort: clear, thinking: disabled }   # shape only, keep matching
  - when: { difficulty: "easy" }
    target: "cheap"
    set: { effort: low }                         # route and shape
```

- `effort`: any value, sent verbatim (no vocabulary translation), or `clear`
  to send no effort field.
- `thinking`: `disabled`, `adaptive`, `between_tools`, or `clear`. (`enabled`
  needs a budget; budgets are pass-through only.)
- Unset knobs pass the client's value through. Unknown keys or values fail at
  load time.
- A rule with only `set:` applies its values and matching **continues**; a rule
  with a target applies its own `set:` with its route. Where two matched rules
  set the same knob, the earlier wins. If a policy router only shaped and then
  falls through to the next router in the chain, the shaping goes with it.
- `set:` is not allowed on a `stop` rule.
- `no_pin: true` on a rule opts the request out of session pinning (see
  docs/clients.md). With a target it applies to that rule's route; on its own
  (or with only `set:`) it opts out and matching **continues**, like a
  `set:`-only rule, and it carries across a fall-through to the next router.
  That is how a classifier's label opts a request out: the classifier labels,
  a rule decides.
- Shaping is applied before the wire-format mapping above, so `thinking:
  disabled` on an OpenAI-format upstream is sent as `reasoning_effort: none`.
- Only requests that reach the rules are shaped: a concrete model name or a
  pinned/group alias goes out as the client sent it.
- An `llm` classifier takes the same `set:` in its `config:` for its own
  classification call (rules never see that call). Its reply budget is 16
  tokens, so a model that thinks by default needs `set: { thinking: disabled,
  effort: low }` or it can spend the budget thinking and return no label.
- The shaping is decided on a conversation's first turn and **frozen on its
  session pin**: later turns skip routing and reuse it, so effort/thinking stay
  stable for the whole conversation (no prompt-cache invalidation). A config
  edit reaches new pins only.
- Every change is recorded with the rule that made it (`router "policy" rule
  0 set effort high → low`) and shown in the transcript inspector.

A rule's target is exactly one of: a named alias (`target: "…"`), a literal
provider/model (`provider:`/`model:`), or a **terminal refusal**. A refusal rule
matches like any other and then stops the request outright instead of routing
it:

```yaml
- when: { domain: "unmatched" }
  target:
    stop:
      error: 406
      message: "requests in this domain are not supported"
```

`error` must be a valid HTTP status code and `message` non-empty; the client
gets exactly that status with the message as the error body, and the refusal is
recorded like any other rejection. A `stop` rule short-circuits the whole
router chain — a later fallback router can't override an explicit refusal — and
is most useful in a catch-all position (`when: {}`) to refuse everything that
no earlier rule covers.

A complete, loadable policy-router config — the full `when` vocabulary
(`domain`, `difficulty`, `tags`, `capabilities`, `requires_input_modalities`,
`quota_used_below`, `request_kind`, `effort`), an alias target, a literal
provider/model target, a `stop` refusal, and a `simple` router chained as the
default — is in
**[docs/examples/router-policy-rules.yaml](examples/router-policy-rules.yaml)**.

Aliases are client-facing and appear in `/models` alongside provider models
(listed with provider `"alias"`), unless marked
[`internal`](#internal-aliases-internal-true). Any rule `target` may name an alias, and a
group member may itself be another alias; resolution is depth-limited and a
cycle is rejected at config load.

A `pinned` alias may name another `pinned` or `latest` alias as its `provider`.
It then uses that alias's provider and model, or its own `model` if it sets one.
It may not name a group, since pinned means one fixed model. Neither a pinned
alias nor a group member may name a `force` alias, which selects no model. Both
are rejected at config load.

### Following the newest model (`type: "latest"`)

A `latest` alias points at the first of a provider's `models` that fits a
pattern, so rules, classifiers and clients can name the alias and never need
editing when a new model comes out:

```yaml
providers:
  claude:
    type: "anthropic"
    endpoint: "https://api.anthropic.com"
    models: ["claude-opus-5-6", "claude-opus-5-5", "claude-sonnet-5-6"]
aliases:
  opus:
    type: "latest"
    provider: "claude"
    match: "claude-opus-*"       # * stands for any characters
```

Here `opus` is `claude-opus-5-6`. To move to a new model, add it to `models`
above the old one; the alias follows when the config reloads.

**List order decides**, so keep the newest first. Arbiter does not compare
version numbers or release dates: a new model added *below* the old one leaves
the alias where it was. The admin UI's config page shows which model each
`latest` alias uses now.

The model is picked when the config loads, and from then on the alias is a
pinned alias: it works wherever one does. A pattern that fits no model is
rejected at load. Only `models` is searched, not `embeddings`, `rerank` or
`decisions`. A conversation already pinned to the old model stays on it until
its [session pin](clients.md#session-affinity) ends.

The Models page says when the catalog knows a newer model that fits the
pattern: one missing from `models`, or one listed below the model in use. This
is only a notice; Arbiter never routes to a model you have not listed. It needs
a `release_date` on both models' catalog rows, which `catalog-convert` writes
from models.dev sources (LiteLLM's file has no release dates), and it is as
current as the last catalog refresh and reload.

A group can include it by naming the alias as the member's `provider`, with no
`model`:

```yaml
aliases:
  best:
    type: "group"
    select: "ordered"
    members:
      - { provider: "opus" }
      - { provider: "openrouter", model: "anthropic/claude-opus-5.5" }
```

A member naming a `latest` or `pinned` alias counts as the model behind it, for
prices, measured latency and fallbacks alike. A `model` on such a member replaces
the alias's own, and must be one the alias's provider lists.

### A group inside a group

A member can name another *group*, for example to put one model's providers in
a group and then choose between models:

```yaml
aliases:
  deepseek:
    type: "group"
    select: "ordered"
    members:
      - { provider: "openrouter", model: "deepseek/deepseek-chat" }
      - { provider: "opencode", model: "deepseek-chat" }
  everyday:
    type: "group"
    select: "ordered"
    members:
      - { provider: "claude", model: "claude-sonnet-5-6" }
      - { provider: "deepseek" }
```

The inner group keeps its own `select:` and picks once per request. Its members
are fallbacks of the outer group, in its place in the list and with its own pick
first: `everyday` tries Claude, then `deepseek` on OpenRouter, then on OpenCode.
When the outer group picks the inner one, the rest of the inner group is tried
before the outer group's other members. A model reached twice is tried once.

- `cheapest_*` and `fastest` rank an inner group by the member it picks: that
  member's price, 0 for a subscription, or its measured latency. An inner group
  that does not pick its cheapest member is not ranked by its cheapest price.
- A `model` next to the inner group's name replaces the models inside it.
  Providers that do not list that model are left out. When none of them lists
  it, the config is refused.
- Groups can be nested up to 5 deep, counting the outermost. A config with more
  is refused.
- A member that cannot be resolved is skipped; the request fails only when no
  member is left. It then gets a 500 naming the alias, and is not passed on to
  the rules.

### Internal aliases (`internal: true`)

A pinned or group alias that only the config should use, such as a rule target
or a classifier's model, can be hidden from clients:

```yaml
aliases:
  cheap-classifier:
    type: "pinned"
    provider: "claude"
    model: "claude-3-haiku-20250307"
    internal: true
```

It is left out of `/models`, and a request naming it gets the same 400 as an
unknown model name, so probing does not reveal it. Rule targets, classifiers
and other aliases' members use it as usual. The admin UI still shows it.

This hides the alias, not the models behind it: those stay listed and can be
requested by name. `internal` on a force alias is rejected at config load,
since only clients can name one.

### Declaring what an alias's traffic IS (`request_kind`)

An alias can say what a request naming it IS — and every request routed
through it is then labelled on its row. The canonical shape is a **force**
alias: the alias declares identity, and the *rules* decide where the traffic
goes. The alias does not route.

```yaml
aliases:
  subagent:
    force: {}                    # force nothing; axes classify as usual
    request_kind: "subagent"     # what a request naming this alias IS
```

A complete, loadable config (alias + a policy rule routing on the declared
kind) is in
**[docs/examples/router-alias-request-kind.yaml](examples/router-alias-request-kind.yaml)**.

A request naming `subagent` falls through to classify + rules exactly like a
force alias always does — its axes classify normally, and a rule like
`when: { request_kind: "subagent" }` sends it wherever subagent traffic
belongs. Keeping the destination in the rules is the point: identity is the
alias's job, routing is the router's.

`request_kind` is declared on a force alias, and it is stamped at every path
that force-alias traffic travels:

- the force-alias path (turn 1), where the alias-declared kind **overrides**
  whatever a kind-only matcher classified: the operator pointed this alias at
  this traffic, and the two sources must not disagree on the row;
- the session-affinity pin, which serves **turn 2 onward** of the same
  conversation — the pin is recorded under the client's model string, which
  for alias traffic IS the alias name, so the stamp survives every turn even
  though classification never runs on the pin path.

The three alias shapes are **exclusive**: a pinned/group alias is a
*destination* — it says where the request goes — and a `request_kind` is
*metadata*, so declaring both is rejected at config load (see
`internal/config/aliases.go`). If an alias must both be a destination and
label its traffic, that is two aliases: a pinned one for the routing, a force
one declaring the kind for the label. The exclusivity is why #44 needed the
force-alias mechanism at all: a kind-only matcher cannot label traffic that
short-circuits before classification runs, so identity has to ride the alias
that declares it.

## Model variant suffixes

Some upstreams accept variants appended to a model id with colons — OpenRouter's
`:free`, `:nitro`, `:floor`, `:exacto` and friends, stackable in any order. Declare
the **base** model once under the provider; any `model:` that names it with
suffixes appended is accepted, and the full string goes upstream unchanged:

```yaml
providers:
  openrouter:
    type: "openai-chat"
    endpoint: "https://openrouter.ai/api/v1"
    models: ["vendor/model"]
aliases:
  tool-heavy:
    type: "pinned"
    provider: "openrouter"
    model: "vendor/model:exacto:free"
```

This applies wherever a model is named: a client's `model` field, pinned/group
alias members, policy rule `model:`, classifier `model:`, and `model_catalog`
rows. Arbiter keeps no list of suffixes. It tries the exact name first, then
removes trailing `:segment`s until it reaches a declared model. Because the exact
name is tried first, a declared name that itself contains a colon (an Ollama tag
like `llama3:8b`) is never split. A misspelt suffix gets past config load and is
rejected by the upstream instead.

Cost lookups for a suffixed model with no `model_catalog` row of its own use
the base model's row; if one of the suffixes is `:free`, the costs are zero,
so `cheapest_*` ranks it first and `cost_usd` records 0. An exact row (for
example a generated catalog listing `vendor/model:free`) always takes priority.

**Suffixes apply to models only, never to aliases.** A client asking for
`auto:free` or `cheap-claude:exacto` gets a 400: a force or group alias need
not resolve to a provider that understands the suffix, and silently dropping
`:free` could send the request to a paid model. If you want a variant behind
an alias, declare it as its own pinned alias, as above. An alias whose own name
contains a colon still matches exactly.

## Group selection strategies

A `group` alias's `select:` decides which member becomes the primary:

| `select` | Picks |
| --- | --- |
| `random` (default) | a random member |
| `cheapest_input` | lowest `input_cost_per_mtok`; a subscription member counts as 0 |
| `cheapest_output` | lowest `output_cost_per_mtok`; a subscription member counts as 0 |
| `fastest` | lowest measured median latency (see below) |
| `ordered` | always the first-listed member |

A complete, loadable config (three members, `model_catalog` with cost and
capability fields) is in
**[docs/examples/router-group-select.yaml](examples/router-group-select.yaml)**.

`fastest` ranks on what Arbiter measured itself: the median time to first
token of each member's streamed client requests over the last 24 hours,
re-read every 5 minutes (so the pick only changes then). A member with fewer
than 5 samples in those 24 hours uses its last 7 days instead, so a group with
a few requests a day can still rank; the price is that such a group is slower
to notice a member speeding up or slowing down. A member needs 5
measured requests before its median counts; until then it is picked *ahead*
of the measured members, first-listed first, so real traffic measures it. No
probe requests are sent, and a member whose samples age out is re-measured
the same way. A member with no successful request and at least 3 failed ones
in the last 24 hours is *failing*: it ranks after the measured members instead of
being tried first on every request, until its failures age out. A failure
counts once per request, retries included, and also when another provider then
answered. A classifier reply with nothing usable in it, such as an empty one,
is a failure too, although its status is 200. Being skipped (a cooldown, a cap)
and refusing a request as too long do not count. It needs no catalog row. Without a store (`storage.path`
unset) nothing is measured and the first-listed member wins. A conversation
pinned to a member stays on it regardless.

Calls that are not streamed have no time to first token, so they have a
ranking of their own: the median time from sending the call to the provider
until its whole reply. It covers client requests sent without streaming and
every classifier call, with the same window, sample minimum and refresh. The
two rankings are never mixed, so a group can pick one member for streamed
requests and another for the rest. The time to a whole reply also grows with
the length of the answer, so that ranking says most about a group that serves
one kind of call, such as titles. A model used both for classifying and for
longer requests gets a blend of the two.

The Models page lists every `fastest` group with one row per member: its time
to first token (TTFT), its latency to the whole reply, the sample count behind
each, and the member each ranking would pick now. A column a group has no use
for is blank; for a group a decisions classifier uses, that is always TTFT.

The cost strategies read the `model_catalog` block — static figures, keyed by
provider+model, in USD per million tokens. Members
with no catalog entry are treated as *unknown cost* and rank last rather than
erroring; if no member has an entry (or no catalog is configured), selection
falls back to the first-listed member, deterministically, so a missing row is
visible as a routing decision instead of being masked by randomness. Ties
break the same way. The unselected members remain the fallback chain.

A member whose provider has `billing: subscription` counts as cost 0, with or
without a catalog entry: the plan is already paid for, so using it costs
nothing extra. It ranks ahead of every member with a price, and ties with other
members at 0 go to the first listed. Only the ranking changes; `cost_usd` still
records the list price as virtual cost.

New conversations therefore keep going to the subscription until its provider
answers 429 and cools down. The other members are then tried in the order they
are listed, not by price, so list the metered ones cheapest first. To move new
conversations off it before that point, give the member a
[quota limit](#skipping-a-member-while-its-quota-is-nearly-used-up).

The catalog can be written inline, pulled from a generated file, or both.
`model_catalog_file:` names a second catalog (same `model_catalog:` shape),
resolved relative to the config file's directory:

```yaml
model_catalog:                     # hand-managed; wins on conflict
  - provider: "claude"
    model: "claude-3-haiku-20250307"
    input_cost_per_mtok: 0.30
model_catalog_file: "catalog.yaml" # generated; supplies the defaults
```

Merging is **row-wise**: if both sources declare the same provider/model, the
inline row replaces the file's row entirely — fields are never mixed between
the two. That's deliberate because `0` is a meaningful cost (a free model), so
a field-by-field override could not tell "unset" from "free". Duplicate rows
*within* one source are a config error.

### Skipping a member while its quota is nearly used up

A member can set `quota_used_below`, so that new conversations stop going to a
subscription before it runs out:

```yaml
aliases:
  coding:
    type: "group"
    select: "ordered"
    members:
      - provider: "claude"
        model: "claude-sonnet-4-5"
        quota_used_below: { "5h": 0.9 }   # skipped from 90% used
      - { provider: "openrouter", model: "deepseek/deepseek-chat" }
```

A complete, loadable config is in
**[docs/examples/router-group-quota.yaml](examples/router-group-quota.yaml)**.

The windows, the thresholds and the `quota:` block the provider needs are the
same as for a rule (see [Routing on quota windows](#routing-on-quota-windows)).
With several windows listed, one at its threshold is enough to skip the member.

- A skipped member is left out for the whole request: `select:` does not
  consider it, and it is not a fallback either. This holds for clients naming
  the group, rules targeting it and classifiers using it.
- **An unknown reading never skips a member**, as with a rule.
- **When every member is over, the limits are ignored** and the group picks as
  usual, so a full window never refuses a request by itself.
- **Pinned conversations do not move.** One already on the subscription stays
  there, and one that started on another member stays on that after the window
  resets, for as long as its pin lasts.
- On a member naming a `pinned` or `latest` alias, the limit applies to that
  alias's provider. On a member naming a group it is rejected at config load:
  set it on that group's own members. A nested group whose members are all over
  is itself skipped.
- `routing.fallback_providers` is a separate list and ignores these limits. A
  provider listed there can still be tried after every group member failed.
- The dry run does not read quota, so it shows the pick without these limits.

A request that skipped a member says so in its routing reason, with the window
that did it: `(skipped, over quota limit: claude/claude-sonnet-4-5 5h 93% used)`.
When the limits were ignored, it says that instead. The Models page marks a
skipped member of a `fastest` group with "over quota limit".

### Capabilities

A row also carries what the model **can do**, which `/v1/models` advertises and
policy rules can route on:

| Field | Meaning |
|---|---|
| `input_modalities` | What the model accepts: `text`, `image`, `file` |
| `max_input_tokens` | Input context window |
| `max_output_tokens` | Output limit |
| `mode` | `embedding`, `rerank` or `decision`; omitted for chat. Load fails if such a row's model is not listed under the provider's `embeddings:` / `rerank:` / `decisions:` |
| `cost_per_query` | Flat price per request, US dollars (per-query rerank: Cohere, Bedrock, Vertex). Added to the token prices; a Cohere reply's billed search units multiply it |
| `release_date` | When the model came out, `YYYY-MM-DD`. Only used for the Models page's [newer-model notice](#following-the-newest-model-type-latest) |
| `metadata` | Free-form; forwarded to `/v1/models` verbatim |

**Absence means unknown, not false.** If a row omits `input_modalities`, or has
no row at all, `/v1/models` omits the field entirely rather than sending an
empty list — "we have no information about this model" and "this model accepts
nothing" are different claims, and a client reading an empty list would believe
the second. For the same reason an alias advertises no capabilities: it resolves
to a target at request time, so what it accepts depends on where it lands.

`catalog-convert` fills these from LiteLLM's price list, which carries
`supports_vision`, `supports_pdf_input`, `max_input_tokens` and friends for
roughly two-thirds of its chat models. The rest simply have no capability data,
and their fields stay absent. `metadata` collects the flags that have no
normalized home (`function_calling`, `reasoning`, `prompt_caching`,
`computer_use`, …) so a client can read them without Arbiter having to
interpret them — nothing in Arbiter consults `metadata` for any decision.

The normalized vocabulary is Arbiter's own rather than LiteLLM's: several of its
flags collapse into one modality (`supports_vision` or `supports_image_input` →
`image`; `supports_pdf_input` → `file`). Mapping happens in the converter, so a
second upstream source can be added later without changing what consumes it.

The catalog file is inert on write: the config watcher tracks only the config
file itself, so regenerating `catalog.yaml` does not reload anything until you
ask for it.

The file is produced by `cmd/catalog-convert`, which normalizes one or more
upstream files into this shape — the runtime never parses a foreign schema
itself. Upstreams differ in how they key models and in what units they quote
costs, so the converter needs a mapping file saying which files to read and
which provider key each Arbiter provider's models are filed under:

```bash
devenv shell
go run ./cmd/catalog-convert -mapping mapping.yaml -config arbiter.yaml -out catalog.yaml
```

`-mapping` is required (copy `mapping.example.yaml` and edit). The mapping's
`sources:` list names the upstream files, either as bare paths (the kind is
sniffed from the file's content) or as `{path: ..., kind: ...}` when you want to
be explicit. An entry may carry a `name:` so providers can refer to it by a
short handle instead of a long URL:

```yaml
sources:
  - {name: md, path: https://models.dev/api.json?type=all}
  - litellm-prices.json
  - models-dev-models.json
```

A source can be an `http(s)://` URL as well as a file. URLs are downloaded to a
temporary directory, converted exactly like a local file, and the directory is
removed afterwards. Any download that does not answer 200 fails the whole run
before anything is written, so the existing catalog stays in place.

### Keeping the catalog fresh

Arbiter never fetches the catalog itself. To refresh it on a schedule, run
`catalog-convert` from a timer and then `POST /admin/reload`:

- **home-manager:** `services.arbiter.catalog.enable = true;` adds an
  `arbiter-catalog` oneshot service and a timer (`catalog.schedule`, default
  `daily`) that regenerates `catalog.output` from `catalog.mapping` and reloads
  Arbiter. Set `catalog.forwardAuthHeader` if `forward_auth_header` is
  configured.
- **Plain systemd:** the package ships `arbiter-catalog.service` and
  `arbiter-catalog.timer` next to `arbiter.service` (in `lib/systemd/user`); link
  them and `systemctl --user enable --now arbiter-catalog.timer`.

Three kinds are supported:

| kind | File | Key shape | Cost unit |
|---|---|---|---|
| `litellm` | LiteLLM's `model_prices_and_context_window.json` | flat model name + `litellm_provider` | **per token** (scaled to per-million) |
| `modelsdev-api` | models.dev `api.json` | nested `provider → models` | **per million tokens** (used as-is) |
| `modelsdev-models` | models.dev `models.json` | flat `<vendor>/<model>` | none (that file carries no cost) |

**The cost unit differs per kind, and that is the one thing most worth getting
right** — running models.dev's per-million figures through the litellm
conversion would inflate every cost a millionfold, silently. Each reader owns
its own unit.

`modelsdev-api` also carries a model's kind in `type` — `embedding`,
`reranking` and `decision` map to the catalog's `mode: embedding` / `rerank` /
`decision`, and kinds Arbiter has no endpoint for (image, video, speech,
transcription, realtime) are left out rather than emitted as chat.

**One source per provider.** Each provider names the source its models come
from — `source: md` (the entry's `name:`, else its `path`). With more than one
entry in `sources:` that is **required**: an omitted `source:` is a skip that
names the valid ones, never a guess. (The earlier behaviour picked the first
source that happened to contain any row for the provider's key, which is how a
provider silently bound to the wrong price list and then matched none of its
declared models.) With a single source the field may be omitted. A `source:`
naming an unlisted entry is an error, never a silent fallback.

Every run prints the resolved binding per provider on stderr — the file read,
its kind, the provider key matched and how many rows came out:

```
source openrouter <- md (modelsdev-api, provider openrouter, 430 rows)
```

and the coverage report carries the same `source` per provider. Nothing is
merged across sources: there is no precedence order and no per-field override,
because a provider only ever reads the one file it names.

The provider-key field is one `provider:` — the slug that the named source itself
uses (`litellm_provider` in a `litellm` file, the provider key under
`models.dev`'s nested map) — and is neither needed nor accepted for the flat
`modelsdev-models` shape, which has no provider dimension (its keys are already
`<vendor>/<model>`, which is exactly how a prefixing aggregator names its
models). The old per-kind `litellm_provider:` / `models_dev_provider:` mapping
fields are gone: with the source named per provider they were redundant, and
mapping parsing rejects unknown keys, so an old mapping carrying them fails
loudly instead of silently ignoring the line.

`-config` (optional) points at `arbiter.yaml` and limits generation to the
providers it actually declares — skipping (with a reason on stderr) any mapping
entry with no match there; omit it and every provider the mapping file lists is
used instead. Latency is in none of these sources, so the mapping supplies it —
a per-provider default with per-model overrides. Rows are emitted in provider
order with each provider's rows sorted by model, so regenerating the same inputs
produces the same file. The write is **atomic** (temp file, fsync, rename), so a
crash mid-write cannot leave a truncated catalog — which matters because
regeneration is meant to run on a schedule against a live config.

### Namespacing the emitted model name

Arbiter joins a catalog row to a declared model on the **exact** string, so a
provider whose models are declared under a namespace needs that namespace on
the emitted row — otherwise the rows are written but never read, and nothing
reports a problem. Two mapping fields fix opposite mismatches:

| Field | Direction | Use when |
|---|---|---|
| `key_prefix` | strips from the LiteLLM key | the upstream key is longer than the declared name (`openrouter/anthropic/claude-3.5-sonnet`) |
| `namespace` | adds to the emitted name | the upstream key is bare but the declared name is namespaced (`claude/claude-sonnet-5`) |

OpenRouter's `~vendor/model-latest` forwarding names need no field of their own:
models.dev's `api.json` lists them as rows under `openrouter` (with their own
cost and limits), so they match like any other key. A forwarding name the
source does **not** carry is what `match:` is for (below).

### Matching a declared name to another row (`match:`)

A provider's `match:` maps an emitted model name to the **source row key** it
should copy instead. It covers the cases no prefix rule can express, because the
leaf name differs or the row lives in another provider's section:

```yaml
providers:
  openrouter:
    source: md
    provider: openrouter
    match:
      "mongodb/voyage-4-lite": "voyage/voyage-4-lite"     # Voyage's model, OpenRouter's name
      "mongodb/rerank-3-lite": "voyage/rerank-3-lite"
      "google/gemini-embedding-2": "gemini-embedding-2"  # google's own section
      "~google/gemini-hydrogen-latest": "google/gemini-4-hydrogen"  # what it points at today
  gemini:
    source: md
    provider: google
    match:
      "gemini-decision-2": "google/gemini-decision-2"    # the prefixed row, verified live
```

Rules: the target is looked up in the provider's **own** section first (its own
row beats a reseller's copy of the same key), then anywhere in the source; the
copied row keeps its cost/limits/modalities and is emitted under the map key,
with the normal latency lookup. An exact row for the name wins over a match. A
match whose target has no row is a skip naming both, never a guess; an unmatched
declared model is still an ordinary coverage miss (or `manual:`).

`key_prefix` and `namespace` may both be set; `key_prefix` is applied first. This is the common case for a
self-hosted or omniroute-style proxy that fronts another vendor's API under a
prefix. Matching stays **exact** on both sides — there is no fuzzy fallback,
deliberately, because a near-miss would silently attach one model's cost and
capabilities to another.

### Coverage reporting

Regenerating can succeed while the models that matter get nothing, because the
join is exact and a naming mismatch is silent. `-coverage` reports, per
provider, which declared models actually got a row:

```bash
go run ./cmd/catalog-convert -mapping mapping.yaml -config arbiter.yaml \
  -coverage json -coverage-out report.json \
  model_prices_and_context_window.json
```

```
claude: 3/3 matched [from litellm-prices.json]
openrouter: 2/8 matched [from md] (6 manual: @preset/comp, @preset/deepseek-flash, ...)
total: 19 declared, 5 matched, 14 manual, 0 unexpected
```

`-coverage` is `text` (default), `json`, or `none`, and requires `-config`
(that is what declares the models). `-coverage-out` writes the report to its
own file, which a cron wants: the report is the last thing on stderr otherwise,
sharing it with the skip lines.

Three states, and the third is the point: **matched**, **manual** (declared
under `manual:` in the mapping file as expected to have no upstream data — your
own presets, a source not wired up yet), and **unexpected** (no data, not
declared as manual). Only *unexpected* is a failure. Without that split the
`-strict` gate would be red on every run for permanently-unmatchable models,
and a gate that always fails is one nobody reads.

`-strict` therefore fails on an undecodable source entry, on any unexpected
coverage miss, and — when no `-config` is given, so there is no coverage to
check — on any skip. A provider-level skip with `-config` present is
informational: the provider is simply out of scope, and the coverage report
already shows the consequence for its models.

**The generated catalog is a superset of what `arbiter.yaml` declares, by
design** — a row naming a provider/model this config doesn't (yet) list is
inert, not an error: `model_catalog_file:` rows are checked leniently (an
undeclared row is silently dropped) precisely because they're expected to
cover more than any one config uses, while the hand-written inline
`model_catalog:` block keeps strict validation (an undeclared row there is
still a config-load error — a typo worth catching). Adding a model to
`arbiter.yaml` therefore needs no catalog-convert change at all; the next
regeneration already has it.

A rejected conversion is the safe failure: the generated catalog is inert on
write, so nothing changes in the running config until you call
`POST /admin/reload`.

## Context windows

Routing checks a request's size against each model's catalog
`max_input_tokens`. The size is an **estimate** (characters ÷ 4 over the
system prompt and messages, the same estimate the `long_context` capability
uses), never a tokenizer count.

- **Rules:** a rule whose target is too small for the request is **skipped**,
  like a modality guard, so the next rule can name a bigger model.
- **Fallbacks:** a group member or `fallback_providers` entry that is too small
  is not tried.
- **Unknown window:** a model with no `max_input_tokens` passes the size check.
  It is not assumed too small.
- **Explicit model:** a model the client named itself is not checked. It goes
  as asked, and the upstream answers for its own window.
- **Pinned conversation:** if a conversation outgrows the model its session is
  pinned to, the request is **refused** with a 400 naming the model. It is not
  moved to another model mid-conversation, because that change would go
  unnoticed. Start a new conversation or compact this one.
- **Nothing fits:** a 400 lists each model that was skipped and why.

A complete, loadable config (catalog windows, a `fit` and a `strict` force
alias, a rule skipped for size with a catch-all reaching the full window) is in
**[docs/examples/router-context-window.yaml](examples/router-context-window.yaml)**.

### Promising a window: `context_window`

Clients size their context from `/models`. An alias has no window of its own,
so without one a client falls back to its own default. A force alias can
declare the window it promises:

```yaml
aliases:
  auto-1m:
    force: {}
    context_window: 1000000
```

`/models` then advertises `max_input_tokens: 1000000` for `auto-1m`, and
routing only uses models whose catalog states a window of at least that size.
A model with an unknown window never serves it, because Arbiter cannot show
that the model keeps the promise. This is a requirement, not a choice: the
rules still pick the model, and a rule whose target is too small is skipped.
If no candidate qualifies, the request gets a 400.

`context_window` is only allowed on force aliases (a pinned or group alias's
window is its models' own). It also needs a `model_catalog`; without one,
config loading rejects it.

#### Advertising without requiring it: `context_window_mode: fit`

The requirement above is wrong for one alias that serves everything. A 2k chat
turn then cannot use a 256k model just because coding traffic wants 1M. With
`fit`, the alias advertises its window but a model only has to fit **the
request in hand**:

```yaml
aliases:
  auto:
    force: {}
    context_window: 1000000
    context_window_mode: fit    # default: strict
```

- `/models` still says `max_input_tokens: 1000000`, so the client plans for 1M.
- The rules route as usual. A rule whose target is too small for this
  request (estimated size against the catalog's `max_input_tokens`) is
  skipped, and matching moves on. A model with an unknown window is not
  assumed too small.
- Once a conversation outgrows the small models, it only lands on big ones.
  Make sure some rule (a catch-all at the end, say) reaches a model with the
  full window, or such a request gets a 400.

The client never learns which model answered. It compacts against the
advertised window, so every request it sends up to that size must have
somewhere to go. Keeping that true is up to the rules.

#### How request size is estimated

Every window check (and the `long_context` capability) uses one size
estimate. The first turn of a conversation is estimated at characters ÷ 4
over the system prompt and messages. That misses tool definitions, images
and the model's tokenizer, which for an agent with many tools can be tens of
thousands of tokens.

From the second turn on, Arbiter uses the input size the upstream reported
for the conversation's previous turn (cached input included), plus
characters ÷ 4 of whatever was added since. The count is kept per
conversation thread (the same session + system prompt slot an affinity pin
uses), in memory only: after a restart or config reload, one turn is
estimated from characters again. A turn smaller than the one counted
(compacted, say) also falls back to characters ÷ 4 until the next reply.
Requests without a session key always use characters ÷ 4.

#### Too big for the rule that matched

When a rule matches the request's signals but its model is too small, the
rule is skipped and matching continues. If routing then ends on a `stop`
rule (a `when: {}` refusal at the end, say) or on no match at all, the
answer is a 400 `CONTEXT_WINDOW`, not the stop's refusal or "no rule
matched". The message names each matching rule and the model that was too
small. So a refusing catch-all still only answers requests no rule matches,
and you can keep using it to spot missing domains. A client that hits the
window error compacts. A later router in a chain may still route the
request; the window error is the answer only when none does.

#### When the upstream disagrees with the estimate

Request size is estimated, and an upstream can still refuse a request as
longer than its context window. For a routed request (anything but an
explicit model name), Arbiter treats that like a window miss it did not
catch: the next candidate is tried. If nothing is left, the client gets
Arbiter's own 400 (`CONTEXT_WINDOW`), naming the models that refused but
**quoting no token limit**. The upstream's text is kept in the record.

This matters because some clients adopt a limit quoted in an overflow error
as the model's window and save it. Hermes saves it under the alias it asked
for (`auto@<base_url>` in `~/.hermes/context_length_cache.yaml`), so one
small model's "maximum context length is 262144" would cut the alias's 1M
to 256k for every later session. A request naming a model explicitly gets
the upstream's own error, since that limit really is its model's.

## Routing on what a model can do

A rule may demand that its **target** accept certain input modalities:

```yaml
- when: { requires_input_modalities: ["image"] }
  provider: "claude"
```

This is deliberately a different key from `capabilities`, which matches the
*request's* own requirements. The two vocabularies are different things:
`capabilities` says what a request **needs** (`vision`, `tool_use`,
`long_context`), while `requires_input_modalities` says what a model
**accepts** (`text`, `image`, `file`). Folding them together would silently
change the meaning of every existing `capabilities` rule.

A rule whose target cannot satisfy the requirement is **skipped**, and matching
continues to the next rule. That is what makes a chain read as "send image
traffic to the vision model, everything else here" without the operator writing
the negative case:

```yaml
rules:
  - when: { requires_input_modalities: ["image"] }
    provider: "vision-model"     # used only if it accepts images
  - when: {}                     # catch-all
    provider: "text-model"
```

## Routing on quota windows

A rule may demand that its **target provider's** subscription quota windows
sit below given used fractions — for a Claude subscription behind CLIProxyAPI,
say, where the 5-hour window is the real limit:

```yaml
rules:
  - when: { quota_used_below: { "5h": 0.9 } }
    provider: "claude"          # used only while claude's 5h window is under 90%
  - when: {}                    # catch-all
    provider: "openrouter"      # metered, no window
```

Window names are Anthropic's own: `5h`, `7d`. OpenCode Go's are `5h`, `weekly`
and `monthly`. The numbers are **used**
fractions (0.9 = 90% used), so the threshold reads as "stop sending traffic
here once the window reaches this".

- A rule whose target's reading is **at or over** a threshold is **skipped**,
  and matching continues to the next rule — the same target-guard mechanism
  `requires_input_modalities` uses (see "Routing on what a model can do").
- **Only positive evidence skips.** A window with no reading yet, or one whose
  reset time has passed (a new, empty window), lets the guarded rule apply.
  Skipping on unknown would stop the traffic that is the only thing able to
  refresh a reading, locking the provider out of routing for good.
- An aged reading still counts: utilisation only moves when a request goes
  through the credential, and that request refreshes when it was observed.
- Every skip is bounded by the reading it rests on: the reading stops existing
  at the window's reset, so nothing is blocked past the window it was measured
  in. A request sent on a stale-looking reading that really is over gets the
  upstream's 429, which the cooldown store records (also timed).
- The guard reads the same tracker the Overview's quota card reads, so a
  provider needs a `quota:` block (see "Quota windows" in
  [observability.md](observability.md)). Without a quota source the reading is
  unknown, so the guarded rule simply always applies.
- **A session-affinity pin is not touched by the guard** (a pinned conversation
  stays on its provider, to keep its warm prompt cache). The guard only affects
  the rule-matching path.
- A threshold must be above 0 and at most 1; anything else fails the load,
  naming the window, rather than silently dropping the condition.

## Budget caps

`budget:` caps what is spent, in US dollars per calendar day and month: on one
provider, or at the top level for all of them together. A complete, loadable
config is in **[docs/examples/budget-caps.yaml](examples/budget-caps.yaml)**.

```yaml
budget: { month: 100 }           # all providers together
providers:
  openrouter:
    budget: { day: 5, month: 50 }
```

- **A capped provider is skipped** and the next candidate is tried: a group's
  other members, then `routing.fallback_providers`. This covers embeddings,
  rerank, and the calls classifiers make.
- **A refusal is a 402** that says it comes from Arbiter, which caps were
  reached, when they reset, and how to [raise them](#raising-a-cap-for-now). It
  is sent when no candidate is left, or when the client named an exact model,
  which is never substituted. If another candidate is only cooling down or at a
  request limit, the answer is a 429 instead, since that one is worth retrying.
- **A conversation pinned to a capped provider is routed again** and pinned to
  the provider that takes over. It does not move back when the cap resets.
- **The top-level cap only stops providers that have cost money this month.** A
  free local provider keeps working; a paid one not used yet this month gets
  its first request through.
- Days and months follow the server's time zone.

What counts is real cost, as on the Overview, plus the classifiers' own calls;
subscription traffic is $0. Limits to know about:

- Cost is known only when a request ends, so the request that crosses a cap
  completes, and so does anything already in flight.
- A model with no price in `model_catalog`, on an upstream that reports no
  cost, counts as $0.
- Spend is read back from the event store at startup. Without `storage.path`
  it starts from zero on each restart. A config reload never resets it.

### Raising a cap for now

A budget cap is a guardrail, not a wall. To go on today without editing the
config, raise the cap for the current period: with `raise` beside the budget on
the [Models page](observability.md#admin-web-ui), shown from 80% of
the cap, or with

```sh
curl -X POST http://127.0.0.1:8080/admin/caps/raise \
  -d provider=openrouter -d period=day -d limit=8
```

- `limit` is the new cap in US dollars, not an amount to add. It must be above
  the configured one.
- `period` is `day` or `month`, and must have a configured cap.
- `provider=` with no value is the top-level budget. Provider and top-level caps
  are separate: raising one does not lift the other, so a refusal that names
  both needs both raised.

The raise ends when the period resets. A config reload keeps it; a restart drops
it. If the config's own cap is later set higher, that one applies.
`POST /admin/caps/clear` with the same `provider` and `period` ends a raise
early. Both answer with every cap as it now stands, in the form of `caps` in
[`GET /admin/quota`](observability.md#quota-as-json-get-adminquota), and with a
400 when a parameter is wrong and nothing was changed.

Both are behind the `/admin/*` gate. Request limits cannot be raised this way.

## Request limits

`limits:` on a provider keeps Arbiter under the upstream's own request limits,
rather than finding them by running into a 429. A complete, loadable config is
in **[docs/examples/provider-request-limits.yaml](examples/provider-request-limits.yaml)**.

```yaml
providers:
  openrouter:
    limits:
      - models: ["*:free"]       # omit to cover every model
        per_minute: 20
        per_day: 1000
```

- **At a limit, the models it covers are skipped**, exactly as with a budget cap
  above: the next candidate is tried, a pinned conversation is routed again, and
  classifier calls go to another group member. Models it does not cover are not
  affected.
- **A refusal is a 429** with `Retry-After`, saying it comes from Arbiter and
  which limit was reached.
- `models` are matched against the name sent upstream, suffix included, with `*`
  matching anything. All the models one entry matches share its count.
- `per_minute` is any 60 seconds; `per_day` resets at 00:00 UTC.
- **Every request sent counts**: retries, failed fallbacks and classifier calls
  too. After a restart the day's count is read from the event store, which has
  no row for a retry or a failed fallback, so it can be low.
- Requests already in flight when a limit is reached still go through, and a
  `retry_max` retry can go over it. Traffic that reaches the same upstream
  account without Arbiter is not counted. The upstream's own 429 still applies.

## Workload

`workload` is a contested axis like `domain`: classifiers fill it, the
highest-confidence answer wins, an escape verdict fills it with `unmatched`,
and a force alias may set it. Unlike `domain`, its vocabulary is **closed** —
`one-shot`, `interactive`, `extended`, `agentic` — and any other value a
classifier, force alias or `when:` rule names fails the load.

```yaml
- when: { workload: "agentic" }
  target: "long-runner"
```

### `cost_class` is removed

`workload` replaces `cost_class`.

- A classifier with `axis: cost_class`, or a decisions question on that axis,
  is ignored with a warning on startup and on every reload (a decisions
  classifier left with no questions is ignored too). So is a force alias's
  `cost_class` key.
- A policy rule with `cost_class` (or `cost_sensitivity`) in its `when` **fails
  the load**, naming `workload`: dropping only that condition would widen the
  rule to traffic it never matched.

## Routing on freeform tags

`tags` is the one axis Arbiter assigns **no meaning** to. Classifiers declare
whatever strings an operator wants (`python`, `french`, `user_is_angry`) and a
rule matches them by set membership:

```yaml
- when: { domain: "code_generation", tags: ["python"] }
  target: "py-strong"
```

Like `capabilities` (and unlike `domain`/`difficulty`/`workload`), tags are
**additive**: several classifiers may each contribute tags and the results
union; there is no confidence contest and no `unmatched` sentinel. A tag rule
requires **every** listed tag to be present (a subset requirement), and an
unset `tags` on a rule is a wildcard.

Tags are matched against their own signal set and never conflated with
`capabilities` — the two may even share a spelling without one satisfying the
other. The distinction is the contract: `capabilities` means "the model must be
able to do X" (strict, and consumable by `requires_input_modalities`), while a
tag asserts nothing and only selects which rules a request hits.

A tag named in a `when: {tags: [...]}` rule must be producible by SOME
classifier or force-alias — a heuristic's keyword group name, an `llm`/
`choice`-question label, a `noul` question's `value`, or a `force: {tags:
[...]}` entry. A tag nothing can ever emit is rejected at config load: it is
almost always a typo, and the alternative (the rule silently never matching on
that condition) is a far worse place to discover it.

Modalities come from the cost/latency catalog (`input_modalities` on a
`model_catalog` row). A model with **no catalog row, or a row that states
nothing about modalities, does not satisfy the requirement** — unknown is not
permission, and routing image traffic to a model whose support is simply
unstated is the guess this exists to prevent. The same applies when no catalog
is configured at all: an unverifiable guard never passes.

If every rule is skipped the router reports its usual no-match error, so a
router chained after it (a `simple` router, say) still takes over.

## LLM-backed classification

A `type: "llm"` classifier asks an upstream model to classify a request
instead of guessing from keywords — real semantic understanding, at the cost
of a real upstream call.

A complete, loadable config showing a heuristic-first, LLM-fallback pair
(`only_if_unset`, rubric `labels`, `escape`, `fallback`) is in
**[docs/examples/classifier-llm.yaml](examples/classifier-llm.yaml)**.

`labels` accepts either shape and both may be mixed freely in one list: a plain
list of names (`labels: ["code_generation", "chat"]`, unchanged from before
rubrics existed) or a map of name to description. The description is where a
category's *boundary* lives — a bare name tells the model nothing about where
`code_generation` ends and `reasoning` begins — so a rubric is the single
biggest lever on classification accuracy.

The prompt is assembled from three parts, in this order: the framing sentence
(`instructions`, or a fixed default), the label list with its descriptions, and
the reply contract. Only the first two are configurable — the contract
("reply with the single matching word and nothing else") is always appended
last, because a single-word reply is what makes a half-parsed answer impossible
and a configurable reply format would let a rubric edit break the parser. Labels
are sorted into the prompt, so the same config always produces byte-identical
prompt text and one call's prompt can be diffed against the next. (That is for
comparability only: a prompt this short is below every provider's minimum
cacheable length, so it is never cached either way.)

`escape` names the label meaning "no category fits". Its verdict fills the
axis with the reserved value `unmatched` (on the additive `capabilities` and
`tags` axes it adds nothing), so `when: {domain: ...}` rules naming a real
category don't match, a `when: {domain: "unmatched"}` rule can catch it
explicitly, and otherwise a chained router takes over. A real value from any
other classifier always outranks `unmatched` in the merge. That is the point: without
an escape label, "nothing fits" can only be expressed as a wrong category or an
off-list reply, and an off-list reply counts as a *failure* that falls back to
the heuristic — so the model's honest uncertainty is indistinguishable from a
broken call. The verdict is still recorded as a successful call with confidence
1.0. A bare `none` reply is also accepted as escape
whenever an escape label is configured.

`alias` is resolved exactly the way a client-named alias is — a group alias's
member selection and its unselected siblings (tried in order on failure) work
the same way here as they do for real traffic. The alternative `model:` (a
bare model name listed in some provider's `models:`, not `"provider/model"`)
addresses a declared model directly, with no alias at all —
the form a classifier uses when it is itself reached as a fallback from another
classifier, where a client-facing alias would be wrong. Exactly one of `alias`
or `model` must be set. `fallback` names another
configured classifier (built first regardless of declaration order) that
takes over completely whenever the LLM call fails outright: a timeout, an
upstream error, or a reply that doesn't match any configured label exactly
(never guessed at — the same "surface ambiguity, don't guess" rule
`literalModelRoute` follows). `Classify` therefore never returns an error
itself; `MergedClassifier` aborts its *entire* merge on any sub-classifier
error, so a bubbled failure here would silently kill every other axis being
classified alongside it, not just this one — the fallback exists precisely so
that never happens. A `fallback` naming another model-backed classifier
(`"llm"` or `"decisions"`) is rejected at config load — no chained model
fallbacks.

`only_if_unset` is the *other* way a model call is avoided: where `fallback`
handles a model call that *failed*, `only_if_unset` prevents the call from
being *made* when it would be redundant. Declared at classifier level (not
inside `config:`), it skips the classifier entirely — no upstream call, no
cost, no recorded attempt — unless its axis is still empty after every
classifier declared before it. The pattern it encodes is "cheap first, model
only if needed": declare a heuristic before the llm classifier, and the model
call fires only when the heuristic left the axis empty. An escape/"other"
verdict's `unmatched` counts as still unset here, so the gated classifier
still runs. The skip is per axis: a gated `domain` classifier still runs when only
the `difficulty` axis was filled elsewhere. A decisions classifier, whose one call
answers several axes, is skipped only when *every* axis it would fill is
already set — any unanswered axis justifies the call. Only model-backed types
may set it; a heuristic that never makes an upstream call has nothing to gate.

Every call — success or failure — is recorded as its own request row, tagged
`kind: "classifier"` (see Admin surface and access): visible on the request detail page and its
triggering session's trajectory, excluded from the default request list and
every cost/latency aggregate. Its `routing_rationale` carries both the verdict
and a preview of the text that produced it (`LLM classifier replied
"code_generation" — input "please fix this bug..."`), because the rationale is
what the list shows before anyone loads captured content — a verdict alone
cannot distinguish a clear message the model misjudged from a rubric that failed
to describe the category. The preview is cut at 120 bytes on a rune boundary,
so a multi-byte character is never split into invalid UTF-8; the full text is in
the captured content. This makes the store double as a training-data source for
a future locally-trained classifier: `domain` and the classified text are both
already captured, for free, as a side effect of routing.

With `storage.capture_content` on, the classifier's own row carries what it
**saw**: the text it classified, plus the prompt it was given as a system block.
That is what makes a wrong verdict debuggable — the recorded reply shows the
decision, not the evidence, so without the input there is no way to tell a model
that misjudged a clear message from a rubric that failed to describe the
category. It costs nothing extra to store: the input is byte-identical to a
block of the client's own request that capture already holds, so it addresses to
the same content row and adds one reference, not a second body — which also
makes the classifier row joinable to the request that triggered it. The prompt
block is constant for a given config, so it addresses to a single row forever.
Both ride the one `capture_content` switch; there is no separate switch for
derived calls.

Note that a classifier row is a `requests` row, so the content queries that join
`content_refs` to `requests` (repeated content, the per-hash drill-down) filter
to `kind = 'client'` — otherwise every classifier call would count as a second
request "containing" the text it was asked to classify, and a client's
boilerplate preamble would read as twice as widespread as it is.

Session affinity does the caching here for free: once a session is pinned,
`classify()` never runs again for that conversation, so an LLM classifier
call happens once per session, not once per turn — no separate mechanism
needed. A session with no derivable key (no header, too-short opener)
classifies fresh every turn, same as any other classifier. Pins are persisted,
so a config reload no longer re-classifies a pinned conversation: the pin
survives it (see the Session affinity section under Configuration).

## Decision-model classification (`type: "decisions"`)

A `type: "decisions"` classifier asks a **decision model** typed questions
about a request instead of asking a chat model to emit one word. It is a third
type beside `heuristic` and `llm`, not a replacement for either: the two
model-backed types send the same input, so they are directly comparable on real
traffic.

It exists because the LLM classifier's two load-bearing hacks have no
equivalent here. There is no reply to parse — a `choice` question is
constrained to the options the config defines, so an off-list answer is
impossible rather than a *failed call* that falls back to the heuristic — and
there is no reply contract to protect. What it adds beyond that is a real
probability per answer, which the LLM classifier can only ever set to `1.0`.

**Every question is asked in ONE upstream call**, and each answer carries its
own probability. That is what makes a decision model fit Arbiter's multi-axis
`Signals`: several axes, one request. Each question declares its own `axis`
(there is no classifier-level `axis:`), and two questions may not fill the same
axis — they would race for it with nothing to break the tie. The additive
`capabilities` and `tags` axes are the exception: they are sets, so several
questions may each add a value to them.

Because one call answers several axes, a single "how sure was this classifier"
number would be a lie: a 0.98 domain pick would carry a 0.61 workload verdict
at 0.98 and beat a legitimate classifier on that axis. So a decisions classifier
reports **per-axis confidence** (`Signals.AxisConfidence`), and the merge picks
each axis's winner on that axis's own number. `Signals.Confidence` stays the
highest per-axis value — the most certain thing the call concluded.

A partially-answered call is not a failed call: an unanswered or off-list
question is dropped (and recorded on the call's row) while the axes that were
answered stand, since each axis is resolved independently.

Three primitives are built: `choice` (pick one of several labels, shown above
for `domain` and `workload`), `noul` (a bare yes/no), and `score` (a
fractional position on an ordered rubric). A `noul` question declares `value`
instead of `labels`: answering "yes" (probability > 0.5) applies that value to
the axis; answering "no" applies nothing and leaves the axis exactly as it
was, open for a later classifier or the fallback to fill — this is
deliberately NOT the same as a `choice`'s escape, which fills the axis with
the reserved `unmatched` sentinel. A `noul` answer carries no confidence of
its own (a confident "no" and a confident "yes" are equally confident), so the
confidence recorded is `max(p, 1-p)`. On an additive axis (`capabilities`,
`tags`) `noul`'s "yes" adds `value` as one set member and "no" adds nothing —
there is no single-value special case there.

A `score` question declares `levels` instead of `labels`: an ORDERED list,
low -> high (order is the data — a map would lose it to randomized iteration,
so only a list is accepted). The answer is a fractional position along that
order (e.g. `1.6` sits between level 1 and level 2); the classifier snaps it
to the nearest level and fills the axis with that level's name. Confidence is
read directly from the answer, unlike `noul`. Prefer `score` over `choice`
when the axis is genuinely a scale rather than a set of categories — effort or
cost class, for instance, is arguably better asked as a score than a choice.

A complete, loadable config showing all three question types (`choice`,
`score`, `noul`), a provider's `decisions:` list, and an `only_if_unset`
guard is in
**[docs/examples/classifier-decisions.yaml](examples/classifier-decisions.yaml)**.

**Decision models are listed under a provider's `decisions:`**, beside its
chat `models:` (an `openai-chat` or `openai-responses` provider). A model may be in both: OpenAI's
`gpt-6-luna` is a chat model and the Decisions API's model. A decision call is
not a chat completion, and two protocols exist, chosen by `decisions_type`:

| `decisions_type` | Protocol | Default path |
|---|---|---|
| `systemone` (default) | TypeSafe's System One (`state`, questions keyed by name, `noul`); also OpenRouter, DigitalOcean, GoModel | `endpoint` + `/systemone` |
| `openai` | OpenAI's Decisions API (`input`, a questions array, `predicate`) | `endpoint` + `/decisions` |

The protocol is explicit rather than guessed from the endpoint, because a
proxy or an unknown vendor would defeat the guess. The classifier's config is
the same either way (`noul` questions go out as `predicate`); only the wire
differs. `decisions_url`, when set, is the **complete URL** instead of the
default path, with nothing appended. OpenRouter serves System One at an
unversioned `/api/alpha/decisions`, so it needs one:

```yaml
providers:
  openrouter:
    type: "openai-chat"
    endpoint: "https://openrouter.ai/api/v1"
    models: ["anthropic/claude-haiku-5.5"]
    decisions: ["~typesafe/jev-latest"]
    decisions_url: "https://openrouter.ai/api/alpha/decisions"
```

OpenAI needs only the type:

```yaml
providers:
  openai:
    type: "openai-responses"
    endpoint: "https://api.openai.com/v1"
    models: ["gpt-6-luna"]
    decisions: ["gpt-6-luna"]
    decisions_type: "openai"
```

A model in both lists has one `model_catalog` row, so one price: a
`gpt-6-luna` decision call (input $0.10/M, output free) and a chat call are
priced alike. Use the row for the use that matters more.

The whole URL, rather than a path, is in config because the decisions path is
known to be unstable, so a vendor move is a config edit rather than a code
change. Auth is the bearer token, with the provider's own `headers` applied
last.

The former `type: "decisions"` provider is gone: such a config fails to load
with a message saying what to write instead (`type: "openai-chat"`, the models
moved to `decisions:`, the old `endpoint` as `decisions_url:`).

The target — an `alias` or a `model:` — must be a model listed under some
provider's `decisions:`, every member of a group alias included; anything else
is a **config-load error**, because the alternative is sending a
`state`/`questions` body to `/chat/completions` and failing at request
time.

The reverse is refused too. A group mixing decision models with chat, embedding
or rerank models, directly or through a group inside it, is a config-load
error, and a chat request naming an alias for a decision model gets a 400. A
model listed under both `models:` and `decisions:` fits either kind of group.

**`escape` is sent under its own name.** It is already one of the `labels`, so
the operator's own wording is what the model sees — declare
`none: "none of the other categories apply."` and that is the option sent.
Choosing it fills **no axis at all**, so a policy router's `when: {domain: ...}`
rules simply don't match and a chained router takes over — the same semantics the
`llm` classifier's escape label has.

`other: "none of the above apply"` is added **only when no `escape` is
configured**: without some way to say "none of these fit", a decision model is
forced into the closest listed option, which is exactly the failure an escape
label prevents. In that case a literal `other` reply is the escape verdict. When
an `escape` label *is* configured, a stray `other` is **not** treated as escape —
the operator named their own option, and accepting a synonym would make the
axis's emptiness depend on which word the model happened to pick.

**`fallback` may name an `llm` classifier here**, unlike an `llm` classifier's
own fallback. The no-chained-LLM rule exists to bound chains; `decisions → llm`
is depth 1 and terminates, because the `llm` classifier's fallback must still be
a non-model classifier. It is also the useful direction — a chat model asked the
same question is exactly the escalation a failed decision call wants.

**The stored rationale names every axis with its probability**, not just the
winner: `decisions classifier answered domain="code_generation" (0.92),
workload="agentic" (0.61)`. The probability is the entire reason for using a
decision model, and it is what makes a low-confidence verdict readable as
*uncertain* rather than simply wrong. An escape verdict is named explicitly
(`domain="none of the options fit"`) rather than rendering as an empty string,
so "the model said nothing fits" never reads like "we failed to fill the axis".
Note that `confidence` is **how peaked the distribution is on the answer, not a
calibrated probability that the answer is correct** — it is usable as a relative
act-vs-escalate gate, and nothing more is claimed for it here.

Every call is recorded as its own `kind="classifier"` row, like the `llm`
classifier's, with the same captured-content behaviour — so the row's
`routing_rationale` and the captured prompt/input are the evidence trail for a
verdict that came from a distribution rather than from text.

## What a classifier reads, and how much of it

Every classifier reads the **first user turn that actually has text**
(`types.FirstUserText`). Three things follow from that, and each was a defect
when the rule was different:

- **It is not the last user turn.** An agentic client sends turns whose only
  content is a `tool_result` block, and a turn like that has no text at all. A
  classifier reading the last user turn therefore classified the empty string on
  most turns of a tool-using conversation — and a model asked to classify
  nothing answers anyway, at high confidence. Twelve identical "none of the
  options fit" verdicts at ~0.8 confidence, all on one session, is what that
  looked like in the store.
- **Nothing to classify means no call.** An empty input is not a no-op: it costs
  money and returns a verdict indistinguishable from a real one. The call is
  skipped instead, and the absence stays visible as an absence.
- **The input is capped.** `max_input_chars` bounds the text sent, in
  characters — not tokens, because the only estimator here is the documented
  char/4 heuristic and a token cap would imply a precision nothing has. The cap
  keeps the head, drops the tail, and marks the cut with `…`.

```yaml
classifiers:
  - name: "routing-decisions"
    type: "decisions"
    config:
      alias: "classifier"
      max_input_chars: 4096     # optional; default 8192, negative = unlimited
      questions: ...
```

The default applies when the field is absent. A negative value is the explicit
opt-out; `0` is rejected at load, because it would read as "unset" and quietly
take the default while the operator believed they had set a cap.

## Matching a request's own text (`match`)

A classifier's input is one user message. Some requests are identified by text
that lives somewhere else: a title generator's system prompt carries its
signature, and for such a request the user message is the conversation being
titled, which looks like ordinary chat. The identifying text was not merely
unmatched, it was invisible by construction.

`match` searches the request's own text instead, on **any** classifier type. This
is the shipped `request-kind` classifier, and the three patterns are the **real**
prompts, read out of the live store rather than invented. A complete, loadable
config is in
**[docs/examples/classifier-request-kind-match.yaml](examples/classifier-request-kind-match.yaml)**.

**The three signatures, verbatim from the store** (each is the opening of that
client's system prompt):

| client | signature | where it sits |
|---|---|---|
| Hermes | `You name chat sessions. Given the user's opening message, write a title...` | start of the block |
| opencode | `You are a title generator. You output ONLY a thread title. Nothing else.` | start of the block |
| Claude Code CLI | `Generate a concise, sentence-case title (3-7 words) that captures the main topic...` | ~165 bytes in |

**A `prefix` pattern must be at the START of the text, which is why these use
`regex`.** Two of the three could be `prefix`, but Claude's cannot: its system
prompt opens with an `x-anthropic-billing-header: ...` line and
`You are Claude Code, Anthropic's official CLI for Claude.`, and the title
instruction sits behind both. Anchoring the pattern at the start would never
match, silently. `regex` is used for all three so the list has one mode.

`regex` is case-sensitive, unlike `exact`/`prefix`, so a case-insensitive match
needs an explicit `(?i)`.

**Write patterns against the real prompt, and test them against the corpus.** A
loose pattern is not a near miss here, it is a silent disaster: `(?i)title`
matches **50 of the 79 distinct system prompts** in the live store, because every
Hermes agent prompt contains the phrase `title-generation grouping in the UI is
deferred` in its own memory text. Meanwhile `(?i)title generation` matches
**zero**. Adjacent-looking patterns land anywhere from 0 to 50, and both
extremes are invisible in a UI that shows no reason a match did not happen.

The way to know which is which is to read the distinct system prompts out of the
store and run the candidates against them:

```sql
-- The whole inventory is small: 79 distinct prompts at the time of writing.
SELECT length(cast(body AS TEXT)), cast(body AS TEXT)
  FROM content
 WHERE hash IN (SELECT hash FROM content_refs WHERE role='system' AND owner_kind='request');
```

`internal/config/title_signature_test.go` pins this down: it loads the shipped
`arbiter.example.yaml` through the real parser, compares the patterns to the intended
regexes (a single backslash inside YAML double quotes loads without error and
only fails as a pattern that never matches), and runs them against the three
prompts plus the Hermes agent prompt they must not match.

`mode` and `where` mean exactly what they mean on the `prompt_rewrite`
guardrail, and the implementation is literally the same code
(`types.TextMatcher`): `exact` and `prefix` ignore case and surrounding
whitespace, because the same preamble is re-serialized differently by different
clients and wire formats; `regex` is used verbatim. A bare string is accepted
as one `prefix` pattern.

**`where: ["system"]` searches the prompt as the CLIENT sent it**, not as the
guardrails left it. This matters because a `system_prompt` guardrail with
`override: false` *prepends* its own text, and pre-guardrails run before
classification — so a `prefix` match against the assembled prompt would be
looking for a signature behind Arbiter's own preamble, and would fail silently
in a way that looks exactly like a wrong pattern. The request carries the
pre-guardrail text in `ClientSystemPrompt` for this reason, and matching reads
that. `where: ["messages"]` needs no equivalent: no guardrail rewrites messages
by default, and the ones that can (`prompt_rewrite` with `where: ["messages"]`)
run in the same phase, so a signature in a message is matched as sent.

One consequence worth knowing: a `system_prompt` guardrail that *strips* the
client's signature cannot break a match, because the matcher sees the text
before stripping. That is the intended direction — the signature was in the
request, which is the thing being classified.

**A hit is a certainty, not a guess**, so it reports confidence `1.0` and the
keywords are not consulted — a request that provably *is* a title generation is
not a candidate for keyword voting.

**`decisive: true` ends classification.** `MergedClassifier` consults
classifiers in the order they are declared, and a decisive **hit** stops the
merge, so classifiers behind it never run — no keyword pass, no model call. A
decisive **miss** falls through exactly like any other miss, which is the
property that matters: one title-gen rule must not switch off classification
for every request that is not a title generation.

This is a classifier capability rather than a guardrail because a guardrail
structurally cannot do it: `ApplyPre` returns a request and an error with no
channel for routing signals, and pre-guardrails run *before* `classify`, so a
guardrail emitting a signal would be emitting into a phase that already
happened.

**Brittleness, honestly.** A pattern list is only as good as the patterns in it:
a client whose signature you have never seen is a false negative until its
pattern is added. Three things mitigate that — the OR-list makes each client
variation a one-line edit, `regex` covers the ones that differ cosmetically,
and a decisions classifier is the backstop for what neither catches.

## Structural capability detection (`detect`)

`capability_detector` gained request-shape predicates alongside its keywords:

```yaml
classifiers:
  - name: "capability"
    type: "capability_detector"
    config:
      detect: ["tool_use", "attachment"]   # proven from the request
      long_context_tokens: 100000          # required if long_context is detected
      keywords:                            # still works, for what shape cannot prove
        vision: ["screenshot"]
```

| `detect` value | Proven by |
|---|---|
| `tool_use` | the request carries tools |
| `attachment` | a content block is an attachment (image, PDF, document) |
| `long_context` | `EstimatedTokens` at or over `long_context_tokens` |

These are **facts about the request**, not inferences from its words: whether a
request carries an attachment is countable, whereas the keyword detector was
guessing from the word "image". A structural hit is therefore certain
(confidence `1.0`) and is unioned with whatever keywords also matched — a
request can need vision and tool_use at once.

`attachment` is deliberately distinct from `vision`. `vision` is the
pre-existing guess from text, kept unchanged so existing rules keep meaning what
they meant; `attachment` is the certainty. A rule may match either.

`long_context` is the one needing a threshold, because "long" is a policy
choice rather than a fact — configuring `detect: ["long_context"]` without
`long_context_tokens` is a **config-load error**, since it could otherwise never
fire and "never fired" is indistinguishable from "the request was short".
