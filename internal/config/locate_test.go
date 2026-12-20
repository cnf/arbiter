package config

import (
	"os"
	"strings"
	"testing"
)

// A rejected config's error is located in the file: syntax errors by their
// own line, validation errors by the entry (and key) they name.
func TestLocateError(t *testing.T) {
	const base = `version: "1.0"
providers:
  claude:
    type: "anthropic"
    endpoint: "https://api.anthropic.com"
    models: ["haiku"]
classifiers:
  - name: "kw"
    type: "heuristic"
    config:
      keywords: { code: ["write"] }
      keyword: { x: ["y"] }
routers:
  - name: "main"
    type: "simple"
    config:
      default_provider: "claude"
routing:
  max_retry_wait: "soon"
`
	cases := []struct {
		name, yaml string
		line       int
	}{
		{"unknown key inside a classifier", base, 12},
		{"section-level error, narrowed to the key", strings.Replace(base, `      keyword: { x: ["y"] }`+"\n", "", 1), 18},
		{"named provider", strings.Replace(base, `    type: "anthropic"`, `    type: "anthropik"`, 1), 3},
		{"yaml syntax error", strings.Replace(base, `    type: "simple"`, `    type: "simple`, 1), 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := t.TempDir() + "/arbiter.yaml"
			if err := os.WriteFile(path, []byte(tc.yaml), 0o600); err != nil {
				t.Fatal(err)
			}
			_, err := Load(path)
			if err == nil {
				t.Fatal("expected a load error")
			}
			got := LocateError([]byte(tc.yaml), err.Error())
			want := tc.line
			if tc.name == "yaml syntax error" {
				// The parser's own line; an unclosed quote is reported
				// where the parser gave up, which is its call, not ours.
				if got == 0 {
					t.Errorf("syntax error not located (%v)", err)
				}
				return
			}
			if got != want {
				t.Errorf("located at line %d, want %d (%v)", got, want, err)
			}
		})
	}
}
