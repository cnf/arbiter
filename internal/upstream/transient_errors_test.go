package upstream

import (
	"net/http"
	"testing"
	"time"
)

// The body OpenRouter sent on 2026-12-09 (#96), trimmed to the fields that
// matter. Note the wait appears only in the body's copy of the headers.
const inFlightBody = `{"error":{"message":"This request would exceed your available credits given your current in-flight requests. Retry after in-flight requests settle, or add credits.","code":402,"metadata":{"reason":"in_flight_budget_exhausted","limit_source":"openrouter_in_flight_budget","remedy_hint":"Retry after your in-flight requests settle (see the Retry-After header)","headers":{"Retry-After":"120"}}}}`

const affordBody = `{"error":{"message":"This request requires more credits, or fewer max_tokens. You requested up to 200000 tokens, but can only afford 127802.","code":402,"metadata":{"limit_source":"openrouter_credits"}}}`

func resp402(h http.Header) *http.Response {
	if h == nil {
		h = http.Header{}
	}
	return &http.Response{StatusCode: http.StatusPaymentRequired, Header: h}
}

func TestInFlightBudget402IsTransientWithBodyRetryAfter(t *testing.T) {
	e := upstreamErrorFrom("openrouter", resp402(nil), []byte(inFlightBody))
	if !e.Transient {
		t.Fatal("in_flight_budget_exhausted 402 not marked transient")
	}
	if e.RetryAfter != 120*time.Second {
		t.Errorf("RetryAfter = %v, want 120s from metadata.headers", e.RetryAfter)
	}
	if e.StatusCode != http.StatusPaymentRequired {
		t.Errorf("StatusCode = %d, want the upstream's own 402 kept", e.StatusCode)
	}
}

func TestInFlightBudget402PrefersRealHeader(t *testing.T) {
	h := http.Header{}
	h.Set("Retry-After", "30")
	e := upstreamErrorFrom("openrouter", resp402(h), []byte(inFlightBody))
	if e.RetryAfter != 30*time.Second {
		t.Errorf("RetryAfter = %v, want 30s from the real header", e.RetryAfter)
	}
}

func TestInFlightBudget402WithoutWaitLeavesDefaultToCaller(t *testing.T) {
	body := `{"error":{"code":402,"metadata":{"reason":"in_flight_budget_exhausted"}}}`
	e := upstreamErrorFrom("openrouter", resp402(nil), []byte(body))
	if !e.Transient || e.RetryAfter != 0 {
		t.Errorf("Transient=%v RetryAfter=%v, want true and 0 (caller's default)", e.Transient, e.RetryAfter)
	}
}

func TestBodyRetryAfterAsNumber(t *testing.T) {
	body := `{"error":{"metadata":{"reason":"in_flight_budget_exhausted","headers":{"retry-after":45}}}}`
	e := upstreamErrorFrom("openrouter", resp402(nil), []byte(body))
	if e.RetryAfter != 45*time.Second {
		t.Errorf("RetryAfter = %v, want 45s", e.RetryAfter)
	}
}

// A genuine credit 402 must keep failing: hiding it as retryable is out of
// scope for #96 part 1 (part 2 handles "can only afford N").
func TestOtherPaymentRequiredStaysTerminal(t *testing.T) {
	for name, body := range map[string]string{
		"can only afford": affordBody,
		"not json":        "payment required",
	} {
		e := upstreamErrorFrom("openrouter", resp402(nil), []byte(body))
		if e.Transient || e.RetryAfter != 0 {
			t.Errorf("%s: Transient=%v RetryAfter=%v, want a plain 402", name, e.Transient, e.RetryAfter)
		}
	}
}

// The reason only counts on a 402; the same body on another status is left alone.
func TestInFlightReasonOnOtherStatusIgnored(t *testing.T) {
	e := upstreamErrorFrom("openrouter", &http.Response{StatusCode: 400, Header: http.Header{}}, []byte(inFlightBody))
	if e.Transient {
		t.Error("a 400 was marked transient")
	}
}

func TestCanOnlyAfford402StatesBudget(t *testing.T) {
	e := upstreamErrorFrom("openrouter", resp402(nil), []byte(affordBody))
	if e.AffordableTokens != 127802 {
		t.Errorf("AffordableTokens = %d, want 127802", e.AffordableTokens)
	}
	if e.Transient {
		t.Error("a credit 402 must not be marked transient")
	}
}

func TestAffordableTokensOnlyOn402(t *testing.T) {
	e := upstreamErrorFrom("openrouter", &http.Response{StatusCode: 400, Header: http.Header{}}, []byte(affordBody))
	if e.AffordableTokens != 0 {
		t.Errorf("AffordableTokens = %d on a 400, want 0", e.AffordableTokens)
	}
	e = upstreamErrorFrom("openrouter", resp402(nil), []byte(inFlightBody))
	if e.AffordableTokens != 0 {
		t.Errorf("AffordableTokens = %d on an in-flight 402, want 0", e.AffordableTokens)
	}
}
