package ui

import (
	"strings"
	"testing"
	"time"

	"github.com/cnf/arbiter/internal/config"
	"github.com/cnf/arbiter/internal/store"
	"github.com/cnf/arbiter/pkg/types"
)

// A captured turn renders a context-usage section whose total is the
// upstream's real prompt size: on an anthropic provider that is input plus
// cache reads and writes, since Anthropic reports them separately. A turn
// with nothing captured renders no section at all.
func TestTranscriptShowsContextUsage(t *testing.T) {
	now := time.Now().UTC()
	key := "sess-ctxuse"
	events := []store.Event{
		{TraceID: "tr-1", SessionKey: key, Kind: "client", Provider: "claude", Model: "m",
			StatusCode: 200, Ts: now, LatencyMs: 10,
			Usage: types.Usage{InputTokens: 10, CacheRead: 1000, CacheWrite: 190},
			Content: &store.CapturedContent{Request: []store.Block{
				{MsgIndex: -1, Position: 0, Role: "tool_def", Kind: "tool_def", Body: []byte(strings.Repeat("d", 300))},
				{MsgIndex: 0, Position: 0, Role: "system", Kind: "text", Body: []byte(strings.Repeat("s", 100))},
				{MsgIndex: 1, Position: 0, Role: "user", Kind: "text", Body: []byte(strings.Repeat("u", 100))},
			}}},
		{TraceID: "tr-2", SessionKey: key, Kind: "client", Provider: "claude", Model: "m",
			StatusCode: 200, Ts: now.Add(time.Second), LatencyMs: 10,
			Usage: types.Usage{InputTokens: 500}},
	}
	h, _ := newSeededHandler(t, events...)
	h.SetConfig(&config.Config{Providers: map[string]config.ProviderConfig{"claude": {Type: "anthropic"}}})
	body := serve(t, h, "GET", "/admin/ui/session?key="+key, false).Body.String()

	if n := strings.Count(body, "context usage ("); n != 1 {
		t.Fatalf("got %d context-usage sections, want 1 (only the captured turn)\n%s", n, body)
	}
	for _, want := range []string{
		"context usage (1200 tokens, 500 B)",
		"tool definitions", "~720", "60.0%",
		"~240", "20.0%",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("context usage missing %q", want)
		}
	}
}

func TestPromptTokens(t *testing.T) {
	cases := []struct {
		typ              string
		in, cr, cw, want int64
	}{
		{"anthropic", 10, 1000, 5, 1015},
		{"openai", 1000, 800, 0, 1000}, // cached_tokens already inside prompt_tokens
		{"", 2, 1000, 0, 1002},         // provider gone from config: reported separately
		{"", 1000, 800, 0, 1000},
	}
	for _, c := range cases {
		if got := promptTokens(c.typ, c.in, c.cr, c.cw); got != c.want {
			t.Errorf("promptTokens(%q, %d, %d, %d) = %d, want %d", c.typ, c.in, c.cr, c.cw, got, c.want)
		}
	}
}

// The inspector shows time to first token when one was measured, and no row
// at all when it was not (non-streaming calls).
func TestInspectorShowsFirstToken(t *testing.T) {
	now := time.Now().UTC()
	h, _ := newSeededHandler(t,
		store.Event{TraceID: "tr-1", SessionKey: "s-ttft", Kind: "client", Provider: "p", Model: "m",
			StatusCode: 200, Ts: now, LatencyMs: 4000, TTFTMs: 850, Stream: true},
		store.Event{TraceID: "tr-2", SessionKey: "s-ttft", Kind: "client", Provider: "p", Model: "m",
			StatusCode: 200, Ts: now.Add(time.Second), LatencyMs: 900})
	body := serve(t, h, "GET", "/admin/ui/session?key=s-ttft", false).Body.String()
	if n := strings.Count(body, ">first token</span>"); n != 1 {
		t.Errorf("got %d first-token rows, want 1 (only the measured turn)", n)
	}
}
