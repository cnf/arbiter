package config

import (
	"go/ast"
	"go/parser"
	"go/token"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

// A key the type does not define is a load error naming the valid keys,
// at every nesting level the options structs describe.
func TestComponentConfigRejectsUnknownKeys(t *testing.T) {
	const providers = `
version: "1.0"
providers:
  claude:
    type: "anthropic"
    endpoint: "https://api.anthropic.com"
    models: ["claude-3-haiku"]
logging:
  level: "info"
`
	const simpleRouter = `
routers:
  - name: "primary"
    type: "simple"
    config:
      default_provider: "claude"
`
	cases := []struct {
		name, yaml, want string
	}{
		{
			name: "heuristic classifier",
			yaml: providers + simpleRouter + `
classifiers:
  - name: "kw"
    type: "heuristic"
    config:
      keywords: { code: ["write"] }
      keyword: { code: ["write"] }
`,
			want: `classifier "kw": config: unknown key "keyword" (valid keys: decisive, detect, detectors, keywords, long_context_tokens, match, request_kind, value, where)`,
		},
		{
			name: "simple router",
			yaml: providers + `
routers:
  - name: "primary"
    type: "simple"
    config:
      default_provider: "claude"
      fallback: "claude"
`,
			want: `router "primary": config: unknown key "fallback"`,
		},
		{
			name: "policy rule",
			yaml: providers + `
routers:
  - name: "primary"
    type: "policy"
    config:
      rules:
        - when: { domain: "code" }
          provider: "claude"
          modle: "claude-3-haiku"
`,
			want: `router "primary": config.rules[0]: unknown key "modle"`,
		},
		{
			name: "policy rule set",
			yaml: providers + `
routers:
  - name: "primary"
    type: "policy"
    config:
      rules:
        - set: { effort: "low", budget: 100 }
`,
			want: `router "primary": config.rules[0].set: unknown key "budget"`,
		},
		{
			name: "guardrail",
			yaml: providers + simpleRouter + `
guardrails:
  pre:
    - name: "limit"
      type: "rate_limit"
      config:
        per_minute: 10
        per_hour: 100
`,
			want: `guardrail "limit": config: unknown key "per_hour"`,
		},
		{
			name: "axis under config",
			yaml: providers + simpleRouter + `
classifiers:
  - name: "vision"
    type: "heuristic"
    config:
      match: "Describe this image"
      axis: "domain"
      value: "vision"
`,
			want: "`axis` belongs on the classifier itself, one level up",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := loadConfig(t, tc.yaml)
			if err == nil {
				t.Fatal("unknown key loaded without error; it would be silently ignored")
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v\nwant it to contain %q", err, tc.want)
			}
		})
	}
}

// A decisions question is checked against its own struct, through the
// map-of-questions level.
func TestDecisionsQuestionRejectsUnknownKeys(t *testing.T) {
	err := loadConfig(t, `
version: "1.0"
providers:
  dec:
    type: "openai"
    endpoint: "http://localhost:9000"
    decisions_url: "http://localhost:9000"
    decisions: ["judge"]
routers:
  - name: "primary"
    type: "simple"
    config:
      default_provider: "dec"
classifiers:
  - name: "kw"
    type: "heuristic"
    config:
      keywords: { code: ["write"] }
  - name: "dec"
    type: "decisions"
    config:
      model: "judge"
      fallback: "kw"
      questions:
        domain:
          axis: "domain"
          labels: ["code", "chat"]
          lables: ["x"]
logging:
  level: "info"
`)
	if err == nil || !strings.Contains(err.Error(), `config.questions.domain: unknown key "lables"`) {
		t.Fatalf("want an unknown-key error for the question, got %v", err)
	}
}

// Every key a builder or validator reads from a component's `config:` map
// must be declared on an options struct, or the strict key check would
// reject a key the code actually uses (and the config reference would not
// document it). Scans the reading code for string-literal map lookups.
func TestBuilderKeysAreDeclared(t *testing.T) {
	declared := map[string]bool{}
	var collect func(reflect.Type)
	seen := map[reflect.Type]bool{}
	collect = func(rt reflect.Type) {
		for rt.Kind() == reflect.Pointer || rt.Kind() == reflect.Slice || rt.Kind() == reflect.Map {
			rt = rt.Elem()
		}
		if rt.Kind() != reflect.Struct || seen[rt] {
			return
		}
		seen[rt] = true
		for k, ft := range yamlFields(rt) {
			declared[k] = true
			collect(ft)
		}
	}
	for _, m := range []map[string]reflect.Type{classifierOptions, routerOptions, guardrailOptions} {
		for _, rt := range m {
			collect(rt)
		}
	}
	// Keys read from nested shapes that have their own parsers rather than a
	// struct (a rule's target: {stop: {error, message}}, match/levels
	// entries).
	for _, k := range []string{"stop", "error", "message", "pattern", "name", "description"} {
		declared[k] = true
	}

	files := []string{
		"classifiers.go",
		"../../cmd/arbiter/builders.go",
		"../../cmd/arbiter/guardrail.go",
		"../../cmd/arbiter/routerbuild.go",
		"../../cmd/arbiter/policybuild.go",
	}
	fset := token.NewFileSet()
	for _, f := range files {
		file, err := parser.ParseFile(fset, f, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", f, err)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			var lit *ast.BasicLit
			switch x := n.(type) {
			case *ast.IndexExpr:
				// seen[...] is a local set of label names, not a config read.
				if id, ok := x.X.(*ast.Ident); ok && id.Name == "seen" {
					return true
				}
				lit, _ = x.Index.(*ast.BasicLit)
			case *ast.CallExpr:
				// stringList(cfg, "key"), intFromConfig(cfg, "key"), ...
				if id, ok := x.Fun.(*ast.Ident); ok && len(x.Args) >= 2 {
					switch id.Name {
					case "stringList", "intFromConfig", "stringListMap", "stringListMapKeys", "stringOneOf":
						for _, a := range x.Args[1:] {
							if l, ok := a.(*ast.BasicLit); ok && l.Kind == token.STRING {
								checkDeclaredKey(t, fset, l, declared)
							}
						}
					}
				}
			}
			if lit != nil && lit.Kind == token.STRING {
				checkDeclaredKey(t, fset, lit, declared)
			}
			return true
		})
	}
}

func checkDeclaredKey(t *testing.T, fset *token.FileSet, lit *ast.BasicLit, declared map[string]bool) {
	t.Helper()
	key, err := strconv.Unquote(lit.Value)
	if err != nil || declared[key] {
		return
	}
	t.Errorf("%s: code reads config key %q, but no options struct in components.go declares it", fset.Position(lit.Pos()), key)
}
