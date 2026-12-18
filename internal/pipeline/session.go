package pipeline

import (
	"crypto/sha256"
	"encoding/hex"

	"github.com/cnf/arbiter/pkg/types"
)

// minSessionContentLen is the minimum amount of conversation text required
// before a content-derived session key is considered distinctive enough to
// pin on. Below this, two unrelated conversations (e.g. both opening with
// "hi", 2 chars) would collide, and pinning them together is worse than not
// pinning at all — so SessionKey reports ok=false instead.
//
// It is measured over the system prompt PLUS the first text-bearing user turn,
// and either may carry the whole budget. A real client's system prompt is
// thousands of characters (an agent CLI's house prompt), while its opening user
// turn is often a single word — measuring only the user turn left such a
// conversation unpinnable for its entire life, because the first user turn is
// the same short string on turn 1 and on turn 40. Hashing the two together
// keeps both sources of distinctiveness: the user turn separates two
// conversations that share a house prompt, and the system prompt separates two
// that share a terse opener.
//
// The threshold is a multi-tenant defence — merging two unrelated
// conversations is worse than not pinning — and this deployment is not that:
// one user, a handful of clients, low concurrency. It is therefore kept low
// enough to pass a real terse opener backed by a real system prompt, while
// still refusing a bare "hi" with nothing else.
const minSessionContentLen = 16

// SessionKey derives the key used to look up/record a session's affinity
// pin. If hint (from an inbound header) is non-empty, it's used directly.
// Otherwise a key is derived by hashing the stable prefix of the
// conversation that exists on every turn: system prompt + the first
// text-bearing user turn. ok is false when there isn't enough conversation
// text to be distinctive — the caller must treat that as "never pin this
// request", which is the safe failure mode (a false pin merges unrelated
// conversations).
//
// Must be called on the request as it arrived, BEFORE pre-guardrails: a
// guardrail like system_prompt prepends a constant to SystemPrompt, and hashing
// after it would mix Arbiter's own text into every key — and would change every
// key at once whenever that guardrail's prompt is edited, invalidating every
// live pin in a single step. The caller passes the client's own text.
//
// Deliberately does NOT include the first assistant reply (an earlier draft
// did): the reply doesn't exist yet on the opening turn, so including it
// would make turn 1 hash differently from turn 2 onward and the pin
// recorded at turn 1 would never be reused. The first user turn is stable
// across the whole conversation, which is what pinning requires.
func SessionKey(hint string, req *types.NormalizedRequest) (key string, ok bool) {
	if hint != "" {
		return hint, true
	}

	userText := types.FirstUserText(req)
	if len(req.SystemPrompt)+len(userText) < minSessionContentLen {
		return "", false
	}

	sum := sha256.Sum256([]byte(req.SystemPrompt + "\x00" + userText))
	return hex.EncodeToString(sum[:]), true
}

// threadPromptPrefix is how much of the prompt hash a thread key carries:
// enough to tell one subagent's prompt from another's within one session,
// short enough to read in a URL.
const threadPromptPrefix = 8

// ThreadKey names the child thread a request with a request kind (a title
// call, a subagent run) forms inside its parent session. The parent session
// key stays the prefix, so the link back is the key itself; the kind and the
// prompt family separate one subagent from another and from the session's
// title calls, while every turn of one subagent lands in the same thread.
//
// Empty for the main thread (no request kind — the session is its thread) and
// when there is no session key to hang a thread off.
func ThreadKey(sessionKey, requestKind, promptHash string) string {
	if sessionKey == "" || requestKind == "" {
		return ""
	}
	h := promptHash
	if len(h) > threadPromptPrefix {
		h = h[:threadPromptPrefix]
	}
	return sessionKey + "/" + requestKind + "/" + h
}

// UserTurn numbers the user turn a request serves within its conversation
// (#123): the count of user messages that carry no tool_result block.
//
// A client re-sends the whole history every request, so this count is the
// same on every request of one agent loop (user prompt → tool_use →
// tool_result → … → end_turn) and grows by one when the person types the
// next message. That makes it a grouping key the UI can fold on directly,
// instead of streaming, which says nothing about turns: each request is its
// own stream (#117).
//
// Counting rather than flagging "this request starts a turn" is deliberate.
// A start flag needs the previous request to be on the page to tell where a
// turn ends; a count is self-contained per row. A client that trims or
// compacts its history lowers the count, and a retried request repeats it.
// Both still group correctly, because only contiguous rows with the same
// count fold together.
//
// OpenAI's role="tool" messages normalize to a user message holding one
// tool_result (translator.convert), so both wires count the same way.
//
// Must be called on the messages as the client sent them, BEFORE
// pre-guardrails, for the same reason as SessionKey.
func UserTurn(req *types.NormalizedRequest) int {
	n := 0
	for _, m := range req.Messages {
		if m.Role != "user" {
			continue
		}
		toolResult := false
		for _, b := range m.Content {
			if b.Type == "tool_result" {
				toolResult = true
				break
			}
		}
		if !toolResult {
			n++
		}
	}
	return n
}

// PromptHash identifies the prompt FAMILY a request belongs to, separately
// from SessionKey. It exists because a client's session header (when sent)
// groups a whole chat session, but one chat session routinely contains
// several distinct system prompts: the main thread, a title-generation call,
// a subagent run. Those must not share one pin slot, or whichever one runs
// last silently overwrites the others' target — see affinityKey.
//
// Hashes the client's own pre-guardrail system prompt for the same reason
// SessionKey's derived form does: hashing after a pre-guardrail (a
// system_prompt guardrail that prepends a constant, say) would mix Arbiter's
// own text into the hash and rotate every pin at once whenever that
// guardrail's prompt is edited. The caller passes systemPrompt as the client
// sent it — req.ClientSystemPrompt, taken before any pre-guardrail runs.
//
// An empty system prompt hashes to a fixed, non-empty digest like any other
// value — it is a legitimate family (a client that sends no system prompt at
// all), not a sentinel for "no session".
func PromptHash(systemPrompt string) string {
	sum := sha256.Sum256([]byte(systemPrompt))
	return hex.EncodeToString(sum[:])
}
