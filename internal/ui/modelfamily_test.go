package ui

import (
	"strings"
	"testing"
	"time"

	"github.com/cnf/arbiter/internal/store"
)

func TestFamilyOfClassifiesByModelName(t *testing.T) {
	cases := []struct{ provider, model, want string }{
		// The reported bug: the colour followed the provider name, so Claude
		// reached any other way drew in the generic colour.
		{"openrouter", "anthropic/claude-sonnet-4.5", "anthropic"},
		{"litellm", "claude-opus-4-6", "anthropic"},
		{"claude", "sonnet-5", "anthropic"}, // no hint in the model: provider decides
		{"openrouter", "openai/gpt-5", "openai"},
		{"openai", "o3", "openai"},
		{"openrouter", "openai/o4-mini", "openai"},
		{"openrouter", "google/gemini-2.5-pro", "google"},
		{"openrouter", "deepseek/deepseek-chat:free", "deepseek"},
		{"local", "qwen3-coder:30b", "qwen"},
		{"openrouter", "mistralai/devstral-small", "mistral"},
		{"local", "llama3:8b", "meta"},
		{"openrouter", "x-ai/grok-4", "xai"},
		{"openrouter", "moonshotai/kimi-k2", "moonshot"},
		{"openrouter", "z-ai/glm-4.6", "zai"},
		{"mockllm", "mock-model", "other"},
		// "o3" inside another name must not read as OpenAI.
		{"local", "phi-o3x", "other"},
	}
	for _, c := range cases {
		if got := familyOf(c.provider, c.model).ID; got != c.want {
			t.Errorf("familyOf(%q, %q) = %q, want %q", c.provider, c.model, got, c.want)
		}
	}
}

// Families must be visually distinct: two sharing a colour would make the
// legend lie.
func TestModelFamilyColorsAreDistinct(t *testing.T) {
	seen := map[string]string{neutralColor: "neutral"}
	for _, f := range allFamilies() {
		if prev, ok := seen[f.Color]; ok {
			t.Errorf("family %s reuses %s's colour %s", f.ID, prev, f.Color)
		}
		seen[f.Color] = f.ID
	}
}

func TestSankeyColoursModelsByFamily(t *testing.T) {
	flow := buildSankey([]store.RoutingEdge{
		{Alias: "coding", Provider: "openrouter", Model: "anthropic/claude-sonnet-4.5", Measures: store.Measures{Requests: 10}},
		{Alias: "coding", Provider: "openrouter", Model: "deepseek/deepseek-chat", Measures: store.Measures{Requests: 5}},
	})

	colors := map[string]string{}
	for _, n := range flow.Nodes {
		colors[n.ID] = n.Color
	}
	if got := colors["model:openrouter/anthropic/claude-sonnet-4.5"]; got != familyOf("", "claude").Color {
		t.Errorf("claude via openrouter drew %s, want the claude colour", got)
	}
	if got := colors["model:openrouter/deepseek/deepseek-chat"]; got != familyOf("", "deepseek").Color {
		t.Errorf("deepseek drew %s, want the deepseek colour", got)
	}
	if got := colors["alias:coding"]; got != neutralColor {
		t.Errorf("alias node drew %s, want neutral", got)
	}

	var ids []string
	for _, f := range flow.Families {
		ids = append(ids, f.ID)
	}
	if strings.Join(ids, ",") != "anthropic,deepseek" {
		t.Errorf("legend families = %v, want only the two on screen", ids)
	}
	for _, r := range flow.Ribbons {
		if !strings.HasPrefix(r.Fill, "url(#gF-") {
			t.Errorf("ribbon fill %q is not a family gradient", r.Fill)
		}
	}
}

// End to end: every gradient a ribbon references is defined on the page, and
// the legend names the family.
func TestOverviewDefinesEveryRibbonGradient(t *testing.T) {
	base := timeAt()
	h, _ := newSeededHandler(t,
		flowEventFor(base, "coding", "openrouter", "anthropic/claude-sonnet-4.5", 100, 10, 900, 1.0, 200),
		flowEventFor(base.Add(time.Second), "cheap", "openrouter", "qwen/qwen3-coder", 100, 10, 0, 0.1, 200),
	)
	body := serve(t, h, "GET", "/admin/ui/overview?since="+testWindow, false).Body.String()

	for _, id := range []string{"gF-anthropic", "gF-qwen"} {
		if !strings.Contains(body, `url(#`+id+`)`) {
			t.Errorf("no ribbon uses %s", id)
		}
		if !strings.Contains(body, `<linearGradient id="`+id+`"`) {
			t.Errorf("ribbons reference %s but the page never defines it", id)
		}
	}
	if !strings.Contains(body, `style="background:#a996ff"`) {
		t.Error("the legend has no claude swatch")
	}
}
