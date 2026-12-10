package pipeline

import (
	"context"
	"strings"
	"testing"

	"github.com/cnf/arbiter/pkg/types"
)

// #98 phase 2: a conversation's size comes from the upstream's last real
// count, not chars/4 alone.

func textReq(n int) *types.NormalizedRequest {
	return &types.NormalizedRequest{Messages: []types.Message{{Role: "user", Content: []types.ContentBlock{types.TextBlock(strings.Repeat("x", n*4))}}}}
}

func TestSizeMemoryAddsGrowthToTheLastRealCount(t *testing.T) {
	m := newSizeMemory()
	m.record("k", 100, "openai", types.Usage{InputTokens: 30000})

	// 100 tokens of text counted as 30000 (tools, images, tokenizer); the
	// conversation then grew by 50 tokens of text.
	if got := m.estimate("k", textReq(150)); got != 30050 {
		t.Errorf("estimate = %d, want 30050", got)
	}
	if got := m.estimate("other", textReq(150)); got != 0 {
		t.Errorf("unknown thread: estimate = %d, want 0 (chars/4 decides)", got)
	}
	if got := m.estimate("", textReq(150)); got != 0 {
		t.Errorf("no key: estimate = %d, want 0", got)
	}
	// Smaller than the counted request: compacted, so the count is stale.
	if got := m.estimate("k", textReq(50)); got != 0 {
		t.Errorf("after compaction: estimate = %d, want 0", got)
	}
}

// The Anthropic wire reports cached input beside input_tokens; the whole
// prompt is their sum. The OpenAI wire's prompt_tokens already includes it.
func TestPromptTokensCountsCacheOnTheAnthropicWire(t *testing.T) {
	u := types.Usage{InputTokens: 10, CacheRead: 90000, CacheWrite: 5000}
	if got := promptTokens("anthropic", u); got != 95010 {
		t.Errorf("anthropic = %d, want 95010", got)
	}
	if got := promptTokens("openai", types.Usage{InputTokens: 95010, CacheRead: 90000}); got != 95010 {
		t.Errorf("openai = %d, want 95010", got)
	}
}

func TestEstimateInputTokensPrefersTheKnownCount(t *testing.T) {
	req := textReq(10)
	if got := types.EstimateInputTokens(req); got != 10 {
		t.Errorf("no count: %d, want 10 (chars/4)", got)
	}
	req.KnownInputTokens = 40000
	if got := types.EstimateInputTokens(req); got != 40000 {
		t.Errorf("with count: %d, want 40000", got)
	}
}

// End to end: turn 1 is tiny by chars/4 but the upstream counts it as 500
// tokens. Turn 2 adds little text, so chars/4 alone would fit the 100-token
// pinned model; the real count says it does not, and the turn is refused
// before it reaches the upstream.
func TestRealCountDecidesTheNextTurnsFit(t *testing.T) {
	rr := &recordingRouter{route: primaryRoute()}
	fu := &fakeUpstream{resp: &types.NormalizedResponse{Usage: types.Usage{InputTokens: 500}}}
	p := windowPipeline(rr, fu, "auto", windowCat{"primary/m-primary": 100}, nil)

	if _, err := p.Execute(context.Background(), []byte("short"), "openai", "t1", "chat-1"); err != nil {
		t.Fatalf("turn 1: %v", err)
	}
	_, err := p.Execute(context.Background(), []byte("short, and a bit more"), "openai", "t2", "chat-1")
	if !isWindowErr(err) {
		t.Fatalf("turn 2 err = %v, want a 400 ContextWindowError from the real count", err)
	}
	if len(fu.calls) != 1 {
		t.Errorf("upstream calls %v: the refused turn must not reach it", fu.calls)
	}

	// Another conversation has no count yet: chars/4 decides, and it fits.
	if _, err := p.Execute(context.Background(), []byte("short, and a bit more"), "openai", "t3", "chat-2"); err != nil {
		t.Errorf("fresh conversation: %v", err)
	}
}
