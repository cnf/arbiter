package types

import (
	"encoding/json"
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
