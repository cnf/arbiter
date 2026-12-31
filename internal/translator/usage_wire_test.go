package translator

import (
	"testing"

	"github.com/cnf/arbiter/pkg/types"
)

// #167: each client wire gets its own meaning of "input tokens".
func TestUsageFollowsClientWire(t *testing.T) {
	anthropic := types.Usage{InputTokens: 2, OutputTokens: 13, CacheRead: 1, CacheSeparate: true}
	openai := types.Usage{InputTokens: 100, OutputTokens: 13, CacheRead: 60}
	for _, c := range []struct {
		name             string
		u                types.Usage
		prompt, uncached int
	}{{"anthropic upstream", anthropic, 3, 2}, {"openai upstream", openai, 100, 40}} {
		resp := &types.NormalizedResponse{Usage: c.u}
		o := normalizedToOpenAIResponse(resp).Usage
		if o.PromptTokens != c.prompt || o.TotalTokens != c.prompt+13 {
			t.Errorf("%s: openai prompt/total = %d/%d", c.name, o.PromptTokens, o.TotalTokens)
		}
		if got := normalizedToAnthropicResponse(resp).Usage.InputTokens; got != c.uncached {
			t.Errorf("%s: anthropic input = %d, want %d", c.name, got, c.uncached)
		}
		if got := ResponsesUsage(c.u).InputTokens; got != c.prompt {
			t.Errorf("%s: responses input = %d, want %d", c.name, got, c.prompt)
		}
		for _, typ := range []string{"message_delta", "usage"} {
			evt := &types.NormalizedStreamEvent{Type: typ, InputTokens: c.u.InputTokens, OutputTokens: 13,
				CacheReadTokens: c.u.CacheRead, CacheSeparate: c.u.CacheSeparate}
			s := NormalizedToOpenAIStreamEvent(evt, "id", 0).Usage
			if s.PromptTokens != c.prompt || s.TotalTokens != c.prompt+13 {
				t.Errorf("%s %s: openai stream prompt/total = %d/%d", c.name, typ, s.PromptTokens, s.TotalTokens)
			}
		}
		evt := &types.NormalizedStreamEvent{Type: "usage", InputTokens: c.u.InputTokens,
			CacheReadTokens: c.u.CacheRead, CacheSeparate: c.u.CacheSeparate}
		if got := NormalizedToAnthropicStreamEvent(evt).Usage.InputTokens; got != c.uncached {
			t.Errorf("%s: anthropic stream input = %d, want %d", c.name, got, c.uncached)
		}
	}
}
