# Guardrails

Guardrails are hooks that run on every chat request: `pre` on the request before
routing and the upstream call, `post` on the model's reply before the client gets
it. Everything from prompt injection to rate limiting
is a guardrail — there is no special-cased path for any of it, and a new
behaviour is a new type rather than a branch in the pipeline.

```yaml
guardrails:
  pre:
    - name: "baseline"
      type: "system_prompt"            # inject/override a system prompt
      config:
        prompt: "You are a helpful assistant."
        override: false                # false prepends; true replaces
    - name: "rl"
      type: "rate_limit"
      config:
        per_minute: 60                 # 0 means unlimited
        per_day: 1000
  post: []
```

Types, in the order you are likely to reach for them:

| `type` | What it does |
|---|---|
| `system_prompt` | prepends (or with `override: true`, replaces) the system prompt |
| `rate_limit` | per-minute / per-day request caps |
| `prompt_rewrite` | matches client-injected prompt text and strips, replaces or blocks it (see Prompt rewriting) |
| `unpin` | clears this conversation's session-affinity pin when the request's **last message** carries a marker, so it re-classifies and re-routes (see Unpinning a conversation) |
| `response_rewrite` | matches text in the model's **reply** and strips, replaces or blocks it (see Rewriting replies) |
| `response_flag` | marks the request in the UI when the model's reply contains one of your phrases (see Flagging replies) |

The two `response_` types go under `post`, all other types under `pre`. A type in the
wrong list is a config-load error, because it would never do anything there.

A typo'd `type` is caught at build time by a test that reads this table out of
this file and asks the real `buildGuardrail` to construct each one, so the table
and the implementation cannot drift apart. That test exists because the first
version of this table documented `prompt_replace`, a name that was never
implemented, and every test passed.

## System prompt injection

`system_prompt` is the oldest guardrail and the one that runs first in the common
case. With `override: false` — the default, and the useful one — the configured
prompt is **prepended** ahead of whatever the client sent, so Arbiter's baseline
instructions always apply while the client's own are still there. With
`override: true` the client's system prompt is discarded entirely, which is
occasionally what you want for a fixed-purpose deployment and is otherwise a good
way to break a coding agent.

It has one load-bearing interaction: capture runs **before** pre-guardrails, so
what the store holds is the request as the client sent it, and the session key is
hashed before this guardrail runs. Otherwise Arbiter's own injected text would be
stored as though the client had sent it, and every live pin would be invalidated
the moment this prompt was edited. Both are covered under Content store and
Session affinity.

## Rate limiting

`rate_limit` caps how many requests Arbiter makes, per minute and per day. `0`
means unlimited, and a `0` window is not even queried.

The counters are **seeded from the event store** when one is configured, which is
what makes a cap mean anything: a purely in-memory counter is thrown away every
time the pipeline is rebuilt, so a per-day cap of 1000 became 1000 again after
each config save. Seeding also carries a cap across a restart, which is closer to
what the number is for than the original behaviour was. With no store configured
the caps count only what this process has seen — the behaviour before seeding
existed, and the correct degradation.

Counting deliberately includes Arbiter's **own internal requests** (classifier
and title-generation calls). Those are real upstream requests, and a cap that
mirrors an upstream's own published limit has to see them; the spend aggregates
filter them out for the opposite reason.

The store is queried once, lazily, on first use, and requests since are counted
locally — so the hot path carries no query, at the cost of the count being
approximate if another process wrote to the same store (which cannot happen:
Arbiter is one binary per deployment). A store error degrades to local counting
rather than failing every request; under-counting is the safer failure for a
limit.

`Reader.CountSinceByProvider` exists for a per-provider cap that mirrors an
upstream's published limit, and its index is in place, but no config surface
exposes it yet.

## Prompt rewriting (client-injected prompts)

Client apps (opencode, Claude Code, …) prepend their own system prompts — prompts
you didn't write and often can't see. They're re-sent on every request, so they
inflate token counts, defeat prompt caching across clients, and can silently
override your own instructions. The `prompt_rewrite` guardrail matches and
strips, replaces, or blocks that text.

A complete, loadable config showing `strip`, `replace`, and `block` side by
side is in
**[docs/examples/guardrail-prompt-rewrite.yaml](examples/guardrail-prompt-rewrite.yaml)**.

**Matching is on the text, not on a client identity.** A per-client key would let
you write "this client injects X"; matching X directly is simpler and survives a
client renaming itself. Per-client attribution is a separate concern and isn't
needed here.

### `mode`

| `mode` | Matches when |
|---|---|
| `exact` | the searched text **is** the pattern, anchored to the WHOLE field (ignoring case and surrounding whitespace) |
| `prefix` | the searched text **starts with** the pattern, anchored to byte 0 of the WHOLE field (default) |
| `line_exact` | some one **line** of the text, trimmed, equals the pattern |
| `line_prefix` | some one **line** of the text starts with the pattern (after trimming its leading whitespace) |
| `paragraph_exact` | some one **paragraph** (a blank-line-delimited chunk) equals the pattern |
| `paragraph_prefix` | some one **paragraph** starts with the pattern |
| `regex` | a Go regular expression matches anywhere |

**`exact` and `prefix` anchor to the whole field, not to a line or paragraph
within it.** The moment your system prompt is a concatenation of several
sources — Arbiter's own framing followed by a client's injected preamble, say,
or several stacked blocks — the target text is no longer at offset 0 / the
entire field, so `exact`/`prefix` silently never match. Use `line_prefix` /
`paragraph_prefix` (or their `_exact` counterparts) when the target text is a
whole line or paragraph but not the first thing in the field; use `regex`
(unanchored) for anything else.

### `action`

| `action` | Effect |
|---|---|
| `strip` | removes the matched span, leaving surrounding text |
| `replace` | substitutes `replacement:` for the matched span |
| `block` | refuses the request with `block_status:` (default 403) |
| `strip_paragraph` | removes the **whole paragraph** containing the match |

`strip_paragraph` exists because a pattern matching part of a sentence leaves a
dangling fragment under plain `strip`. The smallest unit removed is one
paragraph, split on `paragraph_boundary:` (default newline), and the seam is
tidied so removing a middle paragraph doesn't leave a blank-line crater.

### `where`

`where` selects what's searched: `system` (default), `messages`, or `all`. Only
**text** blocks are rewritten — a `tool_use` or `attachment` block isn't free
text, and rewriting it would corrupt the request.

### Matching details worth knowing

`exact` and `prefix` are case-insensitive and ignore leading/trailing whitespace,
because different clients and wire formats re-serialize the same preamble
differently and a case difference isn't a different prompt. `regex` is used
verbatim — write `(?i)` yourself if you want case-insensitivity. **Watch the
character class**: `\w` excludes `-`, so `you are \w+` does not match
`claude-code`; use `[\w-]+`.

A typo'd `mode`, `action`, or `where` is a **config-load error**, not a silent
no-op — a guardrail that quietly rewrites nothing would leave you believing
injected text is stripped while every request still carries it.

### Finding what to strip

`/admin/content/repeated` (and the Discovery page) lists blocks appearing across
many requests and sessions — the client's own preamble shows up there, with a
preview, before you write a rule for it. See
[observability.md](observability.md#discovery-the-blocks-that-recur).

## Unpinning a conversation (re-route on demand)

A pinned conversation is served by the same provider/model on every turn, which
is what keeps its prompt cache warm — but it also means classification and rule
matching are skipped entirely for the rest of the session. `unpin` lets a user
ask for a fresh routing decision mid-conversation by typing a marker. A
complete, loadable config is in
**[docs/examples/guardrail-unpin.yaml](examples/guardrail-unpin.yaml)**.

When the request's **last message** carries the marker, Arbiter clears the
conversation's affinity pin. The request then falls through to normal
classification and rule matching, and the fresh result is pinned in turn — so
the unpin is a one-shot re-route, not a lasting change.

**Only the last message is examined, never the conversation history.** The
whole conversation is re-sent on every turn, so a marker that lived in history
would keep matching and re-route on every later turn. Checking only the newest
message makes `#reclassify` fire once: the turn you type it, and not again.

`strip` decides whether the marker is removed before the request goes upstream.
It defaults to `false`, so the guardrail never silently edits the prompt. The
trade is worth knowing: pre-guardrails run **before** classification, so a
stripped marker is also invisible to a classifier's `match:` block. Use
`strip: false` (or a second, non-stripped marker) when you also want a
classifier to route on the marker — e.g. `#code` triggering a force onto a
coding lane on the turns it applies.

`unpin` is deliberately **not** a classifier. Its whole vocabulary is "clear the
pin", which is a pre-request mutation of the same kind `system_prompt` and
`prompt_rewrite` perform. Anything that produces routing *signals* belongs to a
classifier; the `match` block on a classifier ([routing.md](routing.md)) is how
a marker forces an axis.

## Rewriting replies

`response_rewrite` goes under `guardrails.post` and works on the text of the
model's reply. A complete, loadable config is in
**[docs/examples/guardrail-response-rewrite.yaml](examples/guardrail-response-rewrite.yaml)**.

It takes the same `match`, `mode`, `action`, `replacement`, `paragraph_boundary`
and `block_status` as `prompt_rewrite`, with these differences:

- There is no `where`. Only the reply's text is searched, not its reasoning and
  not its tool calls.
- Every match is rewritten, not only the first. `exact` and `prefix` still
  anchor to the start of a text block, so they match at most once per block.

**Streamed replies are held back.** Text that was already sent cannot be taken
back, so while `guardrails.post` has a `response_rewrite`, Arbiter collects each streamed
reply completely, checks it, and then sends it. The client sees nothing until the
model is done, and a client with a short timeout may give up on a long reply.
Without one, streaming is unchanged.

**A blocked reply is an error, not an empty answer.** The client gets
`block_status` (default 403), streamed or not. The model was called and paid for,
so the request is recorded with its tokens and cost, the error, and, with content
capture on, the reply the model gave. For a rewritten reply the stored text is
what the client received. If a held stream breaks off, the client gets an error
instead of the partial reply.

## Flagging replies

`response_flag` goes under `guardrails.post`. It looks for phrases in the
model's reply and marks the request when it finds one. It is meant for noticing a
model that acts on its own judgement instead of your request, for example one
that removes working code because it considers it unethical. A complete, loadable
config with a list of phrases to start from is in
**[docs/examples/guardrail-response-flag.yaml](examples/guardrail-response-flag.yaml)**.

```yaml
guardrails:
  post:
    - name: "own-judgement"
      type: "response_flag"
      config:
        phrases: ["terms of service", "unethical", "circumvent*"]
```

- **It only marks.** The reply is not changed, blocked or held back, streamed or
  not. The marks come after the fact: the client may already have run the tool
  calls.
- **`phrases`** ignore case and match whole words. End one with `*` to accept any
  word ending.
- **`where`** limits the search to `reasoning`, `text` or `tool_calls`. The
  default is all three. Tool calls are searched in their arguments, which include
  the instructions a model gives its subagents.

A flagged request has a ⚑ on the Sessions page and in the transcript, where the
inspector shows each phrase with the text around it. That text is only stored
with `storage.capture_content` on, and is removed with the rest of the content.
It is taken from what the model said, before a `response_rewrite` changes it.

It has two limits. It finds words, not intentions, so a project that is about one
of these topics gives false alarms. And a model that does not say why it does
something is not found, nor is one whose provider does not return its reasoning.
