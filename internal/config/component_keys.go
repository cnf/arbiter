package config

import (
	"fmt"
	"reflect"
	"sort"
	"strings"

	arbitererrors "github.com/cnf/arbiter/pkg/errors"
)

// classifierOptions, routerOptions and guardrailOptions map each component
// type to the struct defining its `config:` keys (components.go). A type not
// listed here is unknown; the builders report that, not this check.
var (
	classifierOptions = map[string]reflect.Type{
		"heuristic":           reflect.TypeOf(HeuristicOptions{}),
		"capability_detector": reflect.TypeOf(HeuristicOptions{}),
		"llm":                 reflect.TypeOf(LLMOptions{}),
		"decisions":           reflect.TypeOf(DecisionsOptions{}),
	}
	routerOptions = map[string]reflect.Type{
		"simple": reflect.TypeOf(SimpleRouterOptions{}),
		"policy": reflect.TypeOf(PolicyRouterOptions{}),
	}
	guardrailOptions = map[string]reflect.Type{
		"system_prompt":    reflect.TypeOf(SystemPromptOptions{}),
		"rate_limit":       reflect.TypeOf(RateLimitOptions{}),
		"prompt_rewrite":   reflect.TypeOf(PromptRewriteOptions{}),
		"unpin":            reflect.TypeOf(UnpinOptions{}),
		"response_rewrite": reflect.TypeOf(ResponseRewriteOptions{}),
		"response_flag":    reflect.TypeOf(ResponseFlagOptions{}),
	}
	// postGuardrailTypes are the guardrail types that act on the reply. They
	// go under guardrails.post, all others under guardrails.pre.
	postGuardrailTypes = map[string]bool{"response_rewrite": true, "response_flag": true}
)

// ComponentOptions returns, per component kind ("classifier", "router",
// "guardrail"), each type name and the struct defining its `config:` keys.
// Used by the config reference generator (#102). A fresh copy: callers
// cannot change what Validate checks.
func ComponentOptions() map[string]map[string]reflect.Type {
	out := map[string]map[string]reflect.Type{}
	for kind, m := range map[string]map[string]reflect.Type{
		"classifier": classifierOptions,
		"router":     routerOptions,
		"guardrail":  guardrailOptions,
	} {
		out[kind] = make(map[string]reflect.Type, len(m))
		for k, v := range m {
			out[kind][k] = v
		}
	}
	return out
}

// misplacedClassifierKeys are keys that belong somewhere else, with the fix.
// Shown instead of the generic unknown-key error because the key itself is
// right, only its place or spelling is not.
var misplacedClassifierKeys = map[string]string{
	"axis":          "`axis` belongs on the classifier itself, one level up (next to `type:`), not under `config:`",
	"only_if_unset": "`only_if_unset` belongs on the classifier itself, one level up (next to `type:`), not under `config:`",
	"kind":          "`kind` was renamed to `request_kind`",
}

// checkComponentKeys rejects any key under a classifier's, router's or
// guardrail's `config:` that its type does not define — recursively, so a
// typo inside a policy rule, its `set:` or a decisions question is caught
// too. An unknown key used to be silently ignored, which reads exactly like a
// setting that has no effect.
//
// Only keys are checked here. Value shapes stay with the existing validators
// and parsers, which already give type-specific messages.
func (c *Config) checkComponentKeys() error {
	for _, cc := range c.Classifiers {
		t, ok := classifierOptions[cc.Type]
		if !ok {
			continue
		}
		for key := range cc.Config {
			if hint, bad := misplacedClassifierKeys[key]; bad {
				return arbitererrors.NewConfigError(fmt.Sprintf("classifier %q: config: %s", cc.Name, hint), nil)
			}
		}
		if err := checkKeys(cc.Config, t, "config"); err != nil {
			return arbitererrors.NewConfigError(fmt.Sprintf("classifier %q: %v", cc.Name, err), nil)
		}
	}
	for _, rc := range c.Routers {
		t, ok := routerOptions[rc.Type]
		if !ok {
			continue
		}
		if err := checkKeys(rc.Config, t, "config"); err != nil {
			return arbitererrors.NewConfigError(fmt.Sprintf("router %q: %v", rc.Name, err), nil)
		}
	}
	for stage, gcs := range [][]GuardrailConfig{c.Guardrails.Pre, c.Guardrails.Post} {
		for _, gc := range gcs {
			t, ok := guardrailOptions[gc.Type]
			if !ok {
				continue
			}
			// In the wrong list it would never do anything (#152).
			if isPost := stage == 1; postGuardrailTypes[gc.Type] != isPost {
				acts, list := "requests", "pre"
				if !isPost {
					acts, list = "replies", "post"
				}
				return arbitererrors.NewConfigError(fmt.Sprintf("guardrail %q: type %q acts on %s, so it belongs under guardrails.%s", gc.Name, gc.Type, acts, list), nil)
			}
			if err := checkKeys(gc.Config, t, "config"); err != nil {
				return arbitererrors.NewConfigError(fmt.Sprintf("guardrail %q: %v", gc.Name, err), nil)
			}
		}
	}
	return nil
}

// checkKeys walks a decoded YAML value against t. A map checked against a
// struct must only use the struct's yaml keys; slices, maps and pointers of
// structs are walked into. A value of a different shape than t expects is
// left alone — reporting shapes is the parsers' job.
func checkKeys(v interface{}, t reflect.Type, path string) error {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	switch t.Kind() {
	case reflect.Struct:
		m, ok := v.(map[string]interface{})
		if !ok {
			return nil
		}
		fields := yamlFields(t)
		keys := make([]string, 0, len(m))
		for k := range m {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			ft, ok := fields[k]
			if !ok {
				return fmt.Errorf("%s: unknown key %q (valid keys: %s)", path, k, strings.Join(sortedKeys(fields), ", "))
			}
			if err := checkKeys(m[k], ft, path+"."+k); err != nil {
				return err
			}
		}
	case reflect.Slice:
		items, ok := v.([]interface{})
		if !ok {
			return nil
		}
		for i, item := range items {
			if err := checkKeys(item, t.Elem(), fmt.Sprintf("%s[%d]", path, i)); err != nil {
				return err
			}
		}
	case reflect.Map:
		m, ok := v.(map[string]interface{})
		if !ok {
			return nil
		}
		keys := make([]string, 0, len(m))
		for k := range m {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			if err := checkKeys(m[k], t.Elem(), path+"."+k); err != nil {
				return err
			}
		}
	}
	return nil
}

// yamlFields maps each yaml key of struct t to its field type.
func yamlFields(t reflect.Type) map[string]reflect.Type {
	out := make(map[string]reflect.Type, t.NumField())
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		name := strings.Split(f.Tag.Get("yaml"), ",")[0]
		if name == "" || name == "-" {
			continue
		}
		out[name] = f.Type
	}
	return out
}

func sortedKeys(m map[string]reflect.Type) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
