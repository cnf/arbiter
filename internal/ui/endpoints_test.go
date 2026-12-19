package ui

import (
	"strings"
	"testing"
	"time"

	"github.com/cnf/arbiter/internal/store"
	"github.com/cnf/arbiter/pkg/types"
)

func TestEndpointsPageShowsOneShotTraffic(t *testing.T) {
	now := time.Now().UTC()
	h, _ := newSeededHandler(t,
		store.Event{TraceID: "e1", Ts: now, Format: types.FormatEmbeddings, RequestKind: types.RequestKindEmbedding,
			Provider: "jina", Model: "jina-embeddings-v3", RoutingRationale: "r", StatusCode: 200, LatencyMs: 120,
			ItemCount: 40, Usage: types.Usage{InputTokens: 12345, CostUSD: 0.002}},
		store.Event{TraceID: "e2", Ts: now, Format: types.FormatEmbeddings, RequestKind: types.RequestKindEmbedding,
			Provider: "jina", Model: "jina-embeddings-v3", RoutingRationale: "r", StatusCode: 502, LatencyMs: 30,
			Error: "upstream exploded"},
		// Chat traffic stays off this page.
		store.Event{TraceID: "c1", Ts: now, Format: "openai", Provider: "jina", Model: "chat-model",
			RoutingRationale: "r", StatusCode: 200, LatencyMs: 10},
	)

	rec := serve(t, h, "GET", "/admin/ui/endpoints", false)
	if rec.Code != 200 {
		t.Fatalf("status = %d, want 200:\n%s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	for _, want := range []string{
		"/v1/embeddings", "/v1/rerank", // every endpoint has a card
		"jina-embeddings-v3", "12.3k", "120ms", // stats row: model, tokens, p50
		"upstream exploded",       // recent calls carry the error
		">40<",                    // items, in the stats row and the recent call
		"$0.0500",                 // $ per 1k items: 0.002 / 40 * 1000
		"no calls in this window", // the idle rerank card
		`href="/admin/ui/endpoints" class="on"`,
		`>2<span class="u">/24h</span>`, // nav stat: two one-shot calls
	} {
		if !strings.Contains(body, want) {
			t.Errorf("page missing %q", want)
		}
	}
	// Chat traffic gets its summary line only: no model row, no recent call.
	if strings.Contains(body, "chat-model") {
		t.Error("chat model listed on the Endpoints page")
	}
	summary := body[strings.Index(body, "endpoints-summary"):]
	summary = summary[:strings.Index(summary, "</table>")]
	for route, want := range map[string]string{
		"/v1/chat/completions": ">1<",                     // the one openai call
		"/v1/embeddings":       ">2<",                     // two calls, one an error
		"/v1/messages":         "no calls in this window", // unused endpoints still listed
		"/v1/responses":        "no calls in this window",
		"/v1/rerank":           "no calls in this window",
	} {
		i := strings.Index(summary, route)
		if i < 0 {
			t.Errorf("summary has no line for %s", route)
			continue
		}
		line := summary[i:]
		line = line[:strings.Index(line, "</tr>")]
		if !strings.Contains(line, want) {
			t.Errorf("summary line for %s missing %q:\n%s", route, want, line)
		}
	}
}

func TestEndpointsPageStoreDisabled(t *testing.T) {
	rec := serve(t, newTestHandler(), "GET", "/admin/ui/endpoints", false)
	if rec.Code != 200 {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "Recent calls") {
		t.Error("store-disabled page should not render the call list")
	}
}

func TestEndpointsPageBadSince(t *testing.T) {
	if rec := serve(t, newTestHandler(), "GET", "/admin/ui/endpoints?since=bogus", false); rec.Code != 400 {
		t.Fatalf("status = %d, want 400", rec.Code)
	}
}

func TestEndpointsPageFragment(t *testing.T) {
	h, _ := newSeededHandler(t)
	rec := serve(t, h, "GET", "/admin/ui/endpoints?since=168h", true)
	body := rec.Body.String()
	if rec.Code != 200 || !strings.Contains(body, `id="endpoints-body"`) {
		t.Fatalf("fragment: status %d\n%s", rec.Code, body)
	}
	if strings.Contains(body, "<!doctype html>") {
		t.Error("fragment carried the full layout")
	}
	if !strings.Contains(body, `value="168h" selected`) {
		t.Error("window select does not echo 168h")
	}
}
