package upstream

import (
	"encoding/json"
	"net/http"
	"regexp"
	"strconv"
	"time"
)

// affordRe finds OpenRouter's stated output budget in a credit 402 (#96):
// "You requested up to 200000 tokens, but can only afford 127802."
var affordRe = regexp.MustCompile(`can only afford (\d+)`)

// affordableTokens returns the output budget a 402 states, or 0. It reads the
// message rather than a structured field because OpenRouter states the number
// only in prose; the same wording covers account credits and a key's limit.
func affordableTokens(status int, body []byte) int {
	if status != http.StatusPaymentRequired {
		return 0
	}
	m := affordRe.FindSubmatch(body)
	if m == nil {
		return 0
	}
	n, err := strconv.Atoi(string(m[1]))
	if err != nil || n <= 0 {
		return 0
	}
	return n
}

// inFlightBudgetExhausted is OpenRouter's 402 reason for "the cost of your
// in-flight requests has not settled yet" (#96). The credits are not gone: the
// remedy OpenRouter itself gives is to wait out Retry-After and send again.
// Ref: https://openrouter.ai/docs/api_reference/limits
const inFlightBudgetExhausted = "in_flight_budget_exhausted"

// openRouterErrorBody is the part of an OpenRouter error body that says why a
// request was refused. The upstream also copies its response headers into
// metadata.headers, which is where the wait lives when the real header did not
// survive.
type openRouterErrorBody struct {
	Error struct {
		Metadata struct {
			Reason  string                     `json:"reason"`
			Headers map[string]json.RawMessage `json:"headers"`
		} `json:"metadata"`
	} `json:"error"`
}

// transientRefusal reports whether a non-429 error response means "wait, then
// retry", and how long to wait (0 = not stated, the caller's default applies).
// The wait comes from the Retry-After header, else from the copy in the body.
//
// It matches on the body's reason, not on the provider name: the reason string
// is specific to this condition, and a status code alone cannot tell it apart
// from a genuine out-of-credit 402, which must keep failing.
func transientRefusal(status int, h http.Header, body []byte) (bool, time.Duration) {
	if status != http.StatusPaymentRequired {
		return false, 0
	}
	var parsed openRouterErrorBody
	if err := json.Unmarshal(body, &parsed); err != nil {
		return false, 0
	}
	md := parsed.Error.Metadata
	if md.Reason != inFlightBudgetExhausted {
		return false, 0
	}
	if wait := parseRetryAfter(h); wait > 0 {
		return true, wait
	}
	for name, raw := range md.Headers {
		if http.CanonicalHeaderKey(name) == "Retry-After" {
			return true, retryAfterFromJSON(raw)
		}
	}
	return true, 0
}

// retryAfterFromJSON reads a Retry-After value copied into a JSON body, where
// it may be a string ("120", or an HTTP-date) or a bare number.
func retryAfterFromJSON(raw json.RawMessage) time.Duration {
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		var n float64
		if err := json.Unmarshal(raw, &n); err != nil {
			return 0
		}
		s = strconv.FormatInt(int64(n), 10)
	}
	h := http.Header{}
	h.Set("Retry-After", s)
	return parseRetryAfter(h)
}
