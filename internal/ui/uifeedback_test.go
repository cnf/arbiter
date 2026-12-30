package ui

import "testing"

// Virtual (subscription) spend is labelled wherever a cost is shown, never
// blended into one unlabelled number (#89).
func TestFmtCostLabelsVirtualSpend(t *testing.T) {
	for _, tc := range []struct {
		list, real float64
		want       string
	}{
		{0.5, 0.5, fmtUSD(0.5)},
		{2, 0, fmtUSD(2) + " virtual"},
		{2.5, 0.5, fmtUSD(0.5) + " (+" + fmtUSD(2) + " virtual)"},
		{0, 0, fmtUSD(0)},
	} {
		if got := fmtCost(tc.list, tc.real); got != tc.want {
			t.Errorf("fmtCost(%v, %v) = %q, want %q", tc.list, tc.real, got, tc.want)
		}
	}
}

// The transcript's dot follows the Sessions page's scheme: 5xx red, 4xx
// orange, title teal, subagent pink — plus a user colour for turns that carry
// the user's own message.
func TestTurnDotFollowsSessionsScheme(t *testing.T) {
	for _, tc := range []struct {
		status  int64
		kind    string
		hasUser bool
		want    string
	}{
		{503, "", true, "err"},
		{429, "", true, "warn"},
		{429, "title", false, "warn"},
		{200, "title", true, "title"},
		{200, "subagent", false, "subagent"},
		{200, "specialist", true, "specialist"},
		{200, "assistant", true, "assistant"},
		{503, "assistant", true, "err"},
		{200, "other", true, "user"},
		{200, "", true, "user"},
		{200, "", false, "ok"},
	} {
		if got := turnDot(tc.status, tc.kind, tc.hasUser); got != tc.want {
			t.Errorf("turnDot(%d, %q, %v) = %q, want %q", tc.status, tc.kind, tc.hasUser, got, tc.want)
		}
	}
}

func TestUpstreamNameForCPAProviders(t *testing.T) {
	for id, want := range map[string]string{"claude": "Anthropic", "codex": "OpenAI", "gemini": "Google", "mystery": "mystery"} {
		if got := upstreamName(id); got != want {
			t.Errorf("upstreamName(%q) = %q, want %q", id, got, want)
		}
	}
}
