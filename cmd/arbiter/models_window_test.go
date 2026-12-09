package main

import (
	"testing"

	"github.com/cnf/arbiter/internal/config"
)

// #91: /models advertises a force alias's declared context_window so the
// client shows the right size; an alias that declares none stays unknown.
func TestModelsAdvertiseAliasContextWindow(t *testing.T) {
	cfg := &config.Config{Aliases: map[string]config.AliasConfig{
		"auto-1m":  {Force: map[string][]string{}, ContextWindow: 1_000_000},
		"auto":     {Force: map[string][]string{}},
		"auto-fit": {Force: map[string][]string{}, ContextWindow: 1_000_000, ContextWindowMode: config.ContextWindowFit},
	}}
	got := map[string]*int{}
	for _, m := range configuredModels(cfg) {
		got[m.ID] = m.MaxInputTokens
	}
	if w := got["auto-1m"]; w == nil || *w != 1_000_000 {
		t.Errorf("auto-1m max_input_tokens = %v, want 1000000", w)
	}
	// Fit mode (#98) still advertises the window: that is its whole point.
	if w := got["auto-fit"]; w == nil || *w != 1_000_000 {
		t.Errorf("auto-fit max_input_tokens = %v, want 1000000", w)
	}
	if w, ok := got["auto"]; !ok || w != nil {
		t.Errorf("auto max_input_tokens = %v (present %v), want listed with no window", w, ok)
	}
}
