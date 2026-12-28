package types

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestParseEmbeddingsRequestRejectsEmptyInput(t *testing.T) {
	for _, body := range []string{`{"model":"m"}`, `{"model":"m","input":null}`, `{"model":"m","input":""}`, `{"model":"m","input":[]}`, `[]`, `null`} {
		if _, err := ParseEmbeddingsRequest([]byte(body)); err == nil {
			t.Errorf("%s: want an error", body)
		}
	}
}

// WithModel replaces model and keeps every other field verbatim.
func TestEmbeddingsWithModelKeepsOtherFields(t *testing.T) {
	req, err := ParseEmbeddingsRequest([]byte(`{"model":"alias","input":[[1,2,3]],"encoding_format":"base64","extra":{"k":1}}`))
	if err != nil {
		t.Fatal(err)
	}
	out, err := req.WithModel("vendor/embed-1")
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]json.RawMessage
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatal(err)
	}
	if string(got["model"]) != `"vendor/embed-1"` || string(got["input"]) != `[[1,2,3]]` ||
		string(got["encoding_format"]) != `"base64"` || string(got["extra"]) != `{"k":1}` {
		t.Fatalf("body = %s", out)
	}
	if req.Model != "alias" {
		t.Error("WithModel must not change the parsed request")
	}
}

func TestEmbeddingModelKey(t *testing.T) {
	if EmbeddingModelKey("openai/text-embedding-3-small") != EmbeddingModelKey("text-embedding-3-small") {
		t.Error("provider prefix must not change the key")
	}
	if EmbeddingModelKey("text-embedding-3-small") == EmbeddingModelKey("text-embedding-3-large") {
		t.Error("different models must have different keys")
	}
}

func TestWrongModeTarget(t *testing.T) {
	cfg := ProviderConfig{Name: "p", Models: []string{"chat", "both"}, Embeddings: []string{"embed", "both"}}
	cases := []struct {
		model, kind string
		wrong       bool
	}{
		{"embed", RequestKindEmbedding, false},
		{"both", RequestKindEmbedding, false},
		{"chat", RequestKindEmbedding, true},
		{"chat", "", false},
		{"both", "", false},
		{"embed", "", true},
		{"embed", "title", true},
	}
	for _, c := range cases {
		if got := WrongModeTarget(cfg, c.model, c.kind) != ""; got != c.wrong {
			t.Errorf("WrongModeTarget(%q, %q) wrong=%v, want %v", c.model, c.kind, got, c.wrong)
		}
	}
}

func TestParseRerankRequest(t *testing.T) {
	for _, body := range []string{`{"model":"m","documents":["a"]}`, `{"model":"m","query":"q"}`, `{"model":"m","query":"","documents":["a"]}`, `{"model":"m","query":"q","documents":[]}`} {
		if _, err := ParseRelayRequest(EndpointRerank, []byte(body)); err == nil {
			t.Errorf("%s: want an error", body)
		}
	}
	req, err := ParseRelayRequest(EndpointRerank, []byte(`{"model":"r","query":"q","documents":["a","b"],"top_n":1,"return_documents":true}`))
	if err != nil {
		t.Fatal(err)
	}
	out, _ := req.WithModel("cohere/rerank-v3.5")
	if !strings.Contains(string(out), `"top_n":1`) || !strings.Contains(string(out), `"return_documents":true`) {
		t.Errorf("fields not relayed: %s", out)
	}
}

// Cohere bills search units and reports tokens under meta.billed_units;
// Jina and vLLM report usage like embeddings. Both are read.
func TestParseRerankResponseUsage(t *testing.T) {
	cohere := `{"id":"x","results":[{"index":1,"relevance_score":0.9}],"meta":{"billed_units":{"search_units":2,"input_tokens":120}}}`
	r, err := ParseRelayResponse(EndpointRerank, []byte(cohere))
	if err != nil {
		t.Fatal(err)
	}
	if r.SearchUnits != 2 || r.InputTokens() != 120 {
		t.Errorf("cohere: units %d tokens %d", r.SearchUnits, r.InputTokens())
	}
	jina := `{"model":"jina-reranker-v3","results":[{"index":0,"relevance_score":0.5}],"usage":{"total_tokens":42}}`
	r, err = ParseRelayResponse(EndpointRerank, []byte(jina))
	if err != nil {
		t.Fatal(err)
	}
	if r.SearchUnits != 0 || r.InputTokens() != 42 || r.Model != "jina-reranker-v3" {
		t.Errorf("jina: %+v", r)
	}
	if _, err := ParseRelayResponse(EndpointRerank, []byte(`{"results":[]}`)); err == nil {
		t.Error("empty results must be an error")
	}
}

func TestWrongModeTargetRerank(t *testing.T) {
	cfg := ProviderConfig{Name: "p", Models: []string{"chat"}, Embeddings: []string{"embed"}, Rerank: []string{"rr"}}
	if WrongModeTarget(cfg, "rr", RequestKindRerank) != "" {
		t.Error("rerank model must serve rerank")
	}
	if WrongModeTarget(cfg, "embed", RequestKindRerank) == "" || WrongModeTarget(cfg, "rr", RequestKindEmbedding) == "" {
		t.Error("embedding and rerank models must not serve each other")
	}
	if why := WrongModeTarget(cfg, "rr", ""); !strings.Contains(why, "a rerank model; use it with /v1/rerank") {
		t.Errorf("chat on a rerank model: %q", why)
	}
}

// A decision-only model serves neither chat nor a one-shot endpoint (#162); one
// also listed for chat serves chat.
func TestWrongModeTargetDecisions(t *testing.T) {
	cfg := ProviderConfig{Name: "p", Models: []string{"chat", "both"}, Decisions: []string{"dec", "both"}}
	if why := WrongModeTarget(cfg, "dec", ""); !strings.Contains(why, "a decision model") {
		t.Errorf("chat on a decision model: %q", why)
	}
	if WrongModeTarget(cfg, "dec", RequestKindEmbedding) == "" {
		t.Error("a decision model must not serve embeddings")
	}
	for _, m := range []string{"both", "chat", "unlisted", ""} {
		if why := WrongModeTarget(cfg, m, ""); why != "" {
			t.Errorf("chat on %q refused: %s", m, why)
		}
	}
}

// Item counts: one per input or document. A flat list of numbers is ONE
// pre-tokenised input, not one per token; an unknown shape is 0 (unknown).
func TestRelayRequestItemCount(t *testing.T) {
	for body, want := range map[string]int{
		`{"input":"one text"}`:                  1,
		`{"input":["a","b","c"]}`:               3,
		`{"input":[101,2023,2003,102]}`:         1,
		`{"input":[-5,7]}`:                      1,
		`{"input":[[101,102],[103,104],[105]]}`: 3,
		`{"input":{"weird":true}}`:              0,
	} {
		req, err := ParseRelayRequest(EndpointEmbeddings, []byte(body))
		if err != nil {
			t.Fatalf("%s: %v", body, err)
		}
		if req.ItemCount != want {
			t.Errorf("%s: ItemCount = %d, want %d", body, req.ItemCount, want)
		}
	}
	req, err := ParseRelayRequest(EndpointRerank, []byte(`{"query":"q","documents":["a","b",{"text":"c"},"d"]}`))
	if err != nil {
		t.Fatal(err)
	}
	if req.ItemCount != 4 {
		t.Errorf("rerank ItemCount = %d, want 4", req.ItemCount)
	}
}
