package config

import (
	"strings"
	"testing"
)

// An unknown key that is valid at another indentation says so (#109).
func TestIndentHint(t *testing.T) {
	const head = `version: "1.0"
providers:
  claude:
    type: "anthropic"
    endpoint: "https://api.anthropic.com"
    models: ["haiku"]
`
	const router = `routers:
  - name: "main"
    type: "simple"
    config:
      default_provider: "claude"
`
	cases := []struct {
		name, yaml, want string
	}{
		{
			name: "too deep: provider key indented under quota",
			yaml: strings.Replace(head, `    models: ["haiku"]`, `    models: ["haiku"]
    quota:
      openrouter: {}
      timeout: "30s"`, 1) + router,
			want: "`timeout` is not a key of providers.claude.quota, but it is a key of providers.claude, one level up",
		},
		{
			name: "not deep enough: component option written next to type",
			yaml: head + router + `classifiers:
  - name: "kw"
    type: "heuristic"
    keywords: { code: ["write"] }
`,
			want: "`keywords` is not a key of classifiers[0], but it is a key of classifiers[0].config (type heuristic), one level deeper",
		},
		{
			name: "too deep inside a component config",
			yaml: head + router + `classifiers:
  - name: "kw"
    type: "heuristic"
    config:
      keywords: { code: ["write"] }
      only_if_unset: true
`,
			// The existing misplaced-key message already says where it goes.
			want: "`only_if_unset` belongs on the classifier itself, one level up",
		},
		{
			name: "three levels too deep: top-level key inside a provider's quota",
			yaml: strings.Replace(head, `    models: ["haiku"]`, `    models: ["haiku"]
    quota:
      openrouter: {}
      model_catalog_file: "catalog.yaml"`, 1) + router,
			want: "`model_catalog_file` is not a key of providers.claude.quota, but it is a key of the top level, 3 levels up",
		},
		{
			name: "plain typo gets no hint",
			yaml: strings.Replace(head, "endpoint:", "endpiont:", 1) + router,
			want: "field endpiont not found",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := loadConfig(t, tc.yaml)
			if err == nil {
				t.Fatal("expected a load error")
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error = %v\nwant it to contain %q", err, tc.want)
			}
			if tc.name == "plain typo gets no hint" && strings.Contains(err.Error(), "indentation") {
				t.Errorf("a key valid nowhere nearby must not get an indentation hint: %v", err)
			}
		})
	}
}
