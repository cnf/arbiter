package config

import (
	"regexp"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// Locating a load error in the file (#107): where in arbiter.yaml the
// problem is, so the admin UI can show the line instead of only the message.
//
// Best effort, never authoritative: the message stays the source of truth
// and a miss simply shows no line. YAML syntax errors carry their own line
// number. Validation errors name what they are about in a fixed shape
// (`classifier "x": ...`, `provider "p": ...`, `routing: ...`); that entry is
// found in the parsed node tree, and a key the message names (`unknown key
// "foo"`, `` `axis` ``) narrows it to that key's line.

var (
	yamlLineRE   = regexp.MustCompile(`line (\d+)`)
	namedEntryRE = regexp.MustCompile(`^(?:CONFIG_ERROR: )?(classifier|router|guardrail|provider|alias) "([^"]+)"`)
	sectionRE    = regexp.MustCompile(`^(?:CONFIG_ERROR: )?(routing|session_affinity|storage|logging|admin|model_catalog)(?:\[(\d+)\])?:`)
	quotedKeyRE  = regexp.MustCompile("(?:unknown key \"([a-z_]+)\"|`([a-z_]+)`|\"([a-z_]+)\")")
)

// sectionOf maps a message's entry kind to its top-level YAML key.
var sectionOf = map[string]string{
	"classifier": "classifiers",
	"router":     "routers",
	"provider":   "providers",
	"alias":      "aliases",
}

// LocateError returns the 1-based line in raw (the config file's bytes) that
// msg is about, or 0 when it cannot tell.
func LocateError(raw []byte, msg string) int {
	if strings.Contains(msg, "yaml:") {
		if m := yamlLineRE.FindStringSubmatch(msg); m != nil {
			n, _ := strconv.Atoi(m[1])
			return n
		}
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(raw, &doc); err != nil || len(doc.Content) == 0 {
		return 0
	}
	root := doc.Content[0]

	// entry is the node searched for a named key; line is where the entry
	// itself starts (a map entry's key line, a list item's first line).
	var entry *yaml.Node
	line := 0
	if m := namedEntryRE.FindStringSubmatch(msg); m != nil {
		entry, line = findEntry(root, m[1], m[2])
	} else if m := sectionRE.FindStringSubmatch(msg); m != nil {
		k, v := mapValue(root, m[1])
		if k != nil {
			entry, line = v, k.Line
		}
		if m[2] != "" && v != nil && v.Kind == yaml.SequenceNode {
			if i, _ := strconv.Atoi(m[2]); i < len(v.Content) {
				entry, line = v.Content[i], v.Content[i].Line
			}
		}
	}
	if entry == nil {
		return line
	}
	// Narrow to a key the message names, searched inside the entry.
	rest := msg
	if i := strings.Index(msg, ": "); i >= 0 {
		rest = msg[i+2:]
	}
	for _, m := range quotedKeyRE.FindAllStringSubmatch(rest, -1) {
		key := m[1] + m[2] + m[3]
		if k := findKey(entry, key); k != nil {
			return k.Line
		}
	}
	// Messages often name the key bare ("invalid max_retry_wait"): the first
	// word of the message that is a key in the entry.
	for _, w := range strings.FieldsFunc(rest, func(r rune) bool {
		return r != '_' && r != '.' && (r < 'a' || r > 'z')
	}) {
		for _, part := range strings.Split(w, ".") {
			if k := findKey(entry, part); k != nil && strings.Contains(part, "_") {
				return k.Line
			}
		}
	}
	return line
}

// findEntry finds a named classifier/router/guardrail (list items with
// name:) or provider/alias (map keys), returning the node to search and the
// line it starts on.
func findEntry(root *yaml.Node, kind, name string) (*yaml.Node, int) {
	if kind == "guardrail" {
		_, g := mapValue(root, "guardrails")
		for _, phase := range []string{"pre", "post"} {
			if _, list := mapValue(g, phase); list != nil {
				if n := namedItem(list, name); n != nil {
					return n, n.Line
				}
			}
		}
		return nil, 0
	}
	_, sec := mapValue(root, sectionOf[kind])
	if sec == nil {
		return nil, 0
	}
	if sec.Kind == yaml.SequenceNode {
		if n := namedItem(sec, name); n != nil {
			return n, n.Line
		}
		return nil, 0
	}
	k, v := mapValue(sec, name)
	if k == nil {
		return nil, 0
	}
	return v, k.Line
}

func namedItem(list *yaml.Node, name string) *yaml.Node {
	if list == nil || list.Kind != yaml.SequenceNode {
		return nil
	}
	for _, item := range list.Content {
		if _, v := mapValue(item, "name"); v != nil && v.Value == name {
			return item
		}
	}
	return nil
}

// mapValue returns the key and value nodes of key in mapping n.
func mapValue(n *yaml.Node, key string) (*yaml.Node, *yaml.Node) {
	if n == nil || n.Kind != yaml.MappingNode {
		return nil, nil
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		if n.Content[i].Value == key {
			return n.Content[i], n.Content[i+1]
		}
	}
	return nil, nil
}

// findKey searches n's subtree, depth first, for a mapping key named key.
func findKey(n *yaml.Node, key string) *yaml.Node {
	if n == nil {
		return nil
	}
	if n.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(n.Content); i += 2 {
			if n.Content[i].Value == key {
				return n.Content[i]
			}
		}
	}
	for _, c := range n.Content {
		if k := findKey(c, key); k != nil {
			return k
		}
	}
	return nil
}
