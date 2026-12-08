package ui

import "strings"

// modelFamily is one major model family the routing-flow diagram colours on
// its own, so "which vendor's models did this traffic reach" reads at a glance.
type modelFamily struct {
	ID    string // stable key, also the SVG gradient id suffix
	Label string // legend text
	Color string // literal, not a CSS var: it is also an SVG gradient stop

	// match are lowercase substrings of the model name (or, failing that, the
	// provider name) that identify the family.
	match []string
}

// modelFamilies is checked in order and the first match wins, so a more
// specific family must come before one whose tokens it contains.
//
// Classification is by *model* name, not provider name: a provider is
// whatever the operator called it in the config, and one provider (an
// OpenRouter or LiteLLM entry) commonly reaches several families. Keying the
// colour on the provider name was the earlier bug — Claude reached through
// OpenRouter, or through a provider not literally named "claude", drew in the
// generic colour.
var modelFamilies = []modelFamily{
	{ID: "anthropic", Label: "claude", Color: "#a996ff", match: []string{"claude", "anthropic"}},
	{ID: "openai", Label: "openai", Color: "#3ecf8e", match: []string{"gpt", "openai", "codex"}},
	{ID: "google", Label: "gemini", Color: "#46b4ff", match: []string{"gemini", "gemma", "google"}},
	{ID: "deepseek", Label: "deepseek", Color: "#5b7cfa", match: []string{"deepseek"}},
	{ID: "qwen", Label: "qwen", Color: "#f0a040", match: []string{"qwen", "qwq"}},
	{ID: "mistral", Label: "mistral", Color: "#ff7a59", match: []string{"mistral", "codestral", "devstral", "magistral", "ministral"}},
	{ID: "meta", Label: "llama", Color: "#4dd0e1", match: []string{"llama", "meta-"}},
	{ID: "xai", Label: "grok", Color: "#e8e8e8", match: []string{"grok", "x-ai", "xai"}},
	{ID: "moonshot", Label: "kimi", Color: "#f06292", match: []string{"kimi", "moonshot"}},
	{ID: "zai", Label: "glm", Color: "#c0ca33", match: []string{"glm", "z-ai", "zhipu"}},
}

// otherFamily colours a model that matches no listed family.
var otherFamily = modelFamily{ID: "other", Label: "other models", Color: "#8a94a6"}

// neutralColor is the remainder bucket and the alias column: neither has a
// single family.
const neutralColor = "#5a6474"

// familyOf classifies a route by its model name, falling back to the provider
// name for models whose name carries no vendor hint (a bare local tag, say).
func familyOf(provider, model string) modelFamily {
	// OpenAI's reasoning models are named o1/o3/o4-mini with no vendor token;
	// match them on the name's leading segment only, since "o3" as a bare
	// substring turns up inside unrelated names.
	base := strings.ToLower(model[strings.LastIndex(model, "/")+1:])
	for _, p := range []string{"o1", "o3", "o4"} {
		if base == p || strings.HasPrefix(base, p+"-") {
			return modelFamilies[1]
		}
	}
	for _, s := range []string{strings.ToLower(model), strings.ToLower(provider)} {
		if s == "" {
			continue
		}
		for _, f := range modelFamilies {
			for _, m := range f.match {
				if strings.Contains(s, m) {
					return f
				}
			}
		}
	}
	return otherFamily
}

// allFamilies is every family a gradient may be needed for, in legend order.
func allFamilies() []modelFamily {
	return append(append([]modelFamily(nil), modelFamilies...), otherFamily)
}
