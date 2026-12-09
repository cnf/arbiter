package config

import (
	"fmt"
	"reflect"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// Indentation hints (#109). In YAML an unknown key is very often a valid key
// at the wrong indentation: `timeout:` indented under a provider's
// `headers:`, `keywords:` written next to `type:` instead of under `config:`.
// The loader's own message ("unknown key", "field x not found in type") is
// right but does not say that. indentHint walks the file against the config
// types, finds the first unknown key, and says where that key IS valid: on an
// enclosing block (indented too deep) or on a block directly inside this one
// (not indented enough).

// hintFrame is one enclosing block on the way down: its type and its path.
type hintFrame struct {
	t    reflect.Type
	path string
}

// indentHint returns a hint for the first unknown key in raw, or "".
func indentHint(raw []byte) string {
	var doc yaml.Node
	if err := yaml.Unmarshal(raw, &doc); err != nil || len(doc.Content) == 0 {
		return ""
	}
	return walkHint(doc.Content[0], reflect.TypeOf(Config{}), "", nil)
}

func walkHint(n *yaml.Node, t reflect.Type, path string, stack []hintFrame) string {
	t = derefType(t)
	switch t.Kind() {
	case reflect.Struct:
		if n.Kind != yaml.MappingNode {
			return ""
		}
		fields := yamlFields(t)
		for i := 0; i+1 < len(n.Content); i += 2 {
			key, val := n.Content[i].Value, n.Content[i+1]
			ft, ok := fields[key]
			if !ok {
				return hintFor(key, n, t, path, stack)
			}
			child := ft
			if vt := variantType(t, key, n); vt != nil {
				child = vt
			}
			if h := walkHint(val, child, join(path, key), append(stack, hintFrame{t, path})); h != "" {
				return h
			}
		}
	case reflect.Slice:
		if n.Kind != yaml.SequenceNode {
			return ""
		}
		for i, item := range n.Content {
			if h := walkHint(item, t.Elem(), path+"["+strconv.Itoa(i)+"]", stack); h != "" {
				return h
			}
		}
	case reflect.Map:
		if n.Kind != yaml.MappingNode {
			return ""
		}
		for i := 0; i+1 < len(n.Content); i += 2 {
			if h := walkHint(n.Content[i+1], t.Elem(), join(path, n.Content[i].Value), stack); h != "" {
				return h
			}
		}
	}
	return ""
}

// variantType resolves a component's `config:` block to its type's options
// struct, using the sibling `type:` in mapping n.
func variantType(owner reflect.Type, key string, n *yaml.Node) reflect.Type {
	if key != "config" {
		return nil
	}
	var opts map[string]reflect.Type
	switch owner {
	case reflect.TypeOf(ClassifierConfig{}):
		opts = classifierOptions
	case reflect.TypeOf(RouterConfig{}):
		opts = routerOptions
	case reflect.TypeOf(GuardrailConfig{}):
		opts = guardrailOptions
	default:
		return nil
	}
	_, tv := mapValue(n, "type")
	if tv == nil {
		return nil
	}
	return opts[tv.Value]
}

// hintFor explains where key would be valid, given that it is not valid in
// the block of type t at path (YAML mapping n).
func hintFor(key string, n *yaml.Node, t reflect.Type, path string, stack []hintFrame) string {
	here := orRoot(path)
	// Too deep: valid on an enclosing block.
	for i := len(stack) - 1; i >= 0; i-- {
		if _, ok := yamlFields(stack[i].t)[key]; ok {
			// Counted on the path, so a map of names (providers.<name>)
			// counts as the indentation level it is in the file.
			up := depth(path) - depth(stack[i].path)
			return fmt.Sprintf("`%s` is not a key of %s, but it is a key of %s, %s up: check its indentation",
				key, here, orRoot(stack[i].path), levels(up))
		}
	}
	// Not deep enough: valid on a block directly inside this one.
	fields := yamlFields(t)
	for _, name := range sortedKeys(fields) {
		ct := fields[name]
		label := join(path, name)
		if vt := variantType(t, name, n); vt != nil {
			ct = vt
			_, tv := mapValue(n, "type")
			label += " (type " + tv.Value + ")"
		}
		ct = derefType(ct)
		if ct.Kind() == reflect.Slice || ct.Kind() == reflect.Map {
			if e := derefType(ct.Elem()); e.Kind() == reflect.Struct {
				ct = e
				if derefType(fields[name]).Kind() == reflect.Slice {
					label = join(path, name) + "[]"
				} else {
					label = join(path, name) + ".<name>"
				}
			}
		}
		if ct.Kind() != reflect.Struct {
			continue
		}
		if _, ok := yamlFields(ct)[key]; ok {
			return fmt.Sprintf("`%s` is not a key of %s, but it is a key of %s, one level deeper: check its indentation",
				key, here, label)
		}
	}
	return ""
}

func derefType(t reflect.Type) reflect.Type {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	return t
}

// depth is the number of indentation levels a path is nested at: one per
// key, one per list index.
func depth(path string) int {
	if path == "" {
		return 0
	}
	return strings.Count(path, ".") + strings.Count(path, "[") + 1
}

func levels(n int) string {
	if n == 1 {
		return "one level"
	}
	return strconv.Itoa(n) + " levels"
}

func orRoot(path string) string {
	if path == "" {
		return "the top level"
	}
	return path
}

func join(path, key string) string {
	if path == "" {
		return key
	}
	return path + "." + key
}

// withIndentHint adds the hint for raw to msg when msg is an unknown-key
// error about the same key and does not already say where it belongs.
func withIndentHint(msg string, raw []byte) string {
	if !strings.Contains(msg, "unknown key") && !strings.Contains(msg, "not found in type") {
		return msg
	}
	if strings.Contains(msg, "belongs on") || strings.Contains(msg, "renamed") {
		return msg
	}
	h := indentHint(raw)
	if h == "" {
		return msg
	}
	key := h[1 : strings.Index(h[1:], "`")+1]
	if !strings.Contains(msg, `"`+key+`"`) && !strings.Contains(msg, "field "+key+" ") {
		return msg
	}
	return msg + " — " + h
}
