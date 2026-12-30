package config

import (
	"strings"
	"testing"
)

// A guardrail in the wrong list never does anything, so it must not load (#152).
func TestGuardrailInWrongListIsRejected(t *testing.T) {
	rewrite := GuardrailConfig{Name: "g", Type: "prompt_rewrite", Config: map[string]interface{}{"match": "x"}}
	reply := GuardrailConfig{Name: "g", Type: "response_rewrite", Config: map[string]interface{}{"match": "x"}}
	for _, c := range []struct {
		name string
		g    GuardrailsConfig
		want string
	}{
		{"request type in post", GuardrailsConfig{Post: []GuardrailConfig{rewrite}}, "guardrails.pre"},
		{"reply type in pre", GuardrailsConfig{Pre: []GuardrailConfig{reply}}, "guardrails.post"},
		{"right places", GuardrailsConfig{Pre: []GuardrailConfig{rewrite}, Post: []GuardrailConfig{reply}}, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			err := (&Config{Guardrails: c.g}).checkComponentKeys()
			if c.want == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("err = %v, want it to name %s", err, c.want)
			}
		})
	}
}
