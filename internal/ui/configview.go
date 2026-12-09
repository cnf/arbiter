package ui

import (
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/cnf/arbiter/internal/configref"
)

// The annotated config view (#103): the live config rendered line by line,
// with every key tied to its entry in the generated config reference
// (internal/configref) — description, value type, and for an unset key the
// fact that it exists at all.
//
// Built from the same redacted YAML bytes the epoch hashes (see config.go),
// parsed back into a node tree, so the page shows exactly what is running.
// The reference only adds explanation; it never decides what is shown.

// cfgLine is one rendered line.
type cfgLine struct {
	Indent string // leading spaces
	Dash   bool   // a "- " list marker precedes the key/value
	Key    string // empty for a bare list item
	// Value is the scalar text after "key: " (or after "- "). Empty when the
	// key opens a nested block.
	Value      string
	ValueClass string // cfg-str, cfg-num, cfg-bool, cfg-null, cfg-empty

	Doc  string // reference description of the key
	Type string // human-readable value type
	Path string // dotted path, e.g. providers.<name>.timeout

	// Unset marks a key the reference defines but this config does not set
	// (shown only when "show all options" is on).
	Unset bool
	// Known is false for a key the reference does not describe (a map entry
	// name, or a shape the reference leaves open).
	Known bool
}

// cfgNode is a line plus the lines nested under it. Fold renders the
// children collapsed (used for very long blocks like model_catalog). Group
// is a node with no line of its own: a mapping list item, whose first key
// carries the dash.
type cfgNode struct {
	Line     cfgLine
	Children []cfgNode
	Fold     bool
	FoldNote string
	Group    bool
}

// foldAbove is the child count above which a block starts collapsed.
const foldAbove = 40

// annotateConfig renders yamlText against ref. Any parse problem returns
// nil, and the page falls back to the plain YAML dump.
func annotateConfig(yamlText string, ref *configref.Reference) []cfgNode {
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(yamlText), &doc); err != nil || len(doc.Content) == 0 {
		return nil
	}
	a := annotator{ref: ref}
	root := ref.Types[ref.Root]
	return a.mapping(doc.Content[0], root, 0, "")
}

type annotator struct {
	ref *configref.Reference
}

// mapping renders a YAML mapping whose keys are described by typ (nil when
// unknown).
func (a annotator) mapping(n *yaml.Node, typ *configref.Type, depth int, path string) []cfgNode {
	var out []cfgNode
	set := map[string]bool{}
	for i := 0; i+1 < len(n.Content); i += 2 {
		k, v := n.Content[i], n.Content[i+1]
		set[k.Value] = true
		var f *configref.Field
		if typ != nil {
			f = typ.Field(k.Value)
		}
		var val *configref.Value
		line := cfgLine{Indent: indent(depth), Key: k.Value, Path: join(path, k.Value)}
		if f != nil {
			line.Known = true
			line.Doc = f.Doc
			val = f.Value
			line.Type = a.typeName(val)
			if f.Variants != nil {
				// The config: block's shape depends on the sibling type:.
				if opt := f.Variants.Options[siblingValue(n, f.Variants.Discriminator)]; opt != "" {
					val = &configref.Value{Kind: "object", Ref: opt}
					line.Type = "settings for type " + siblingValue(n, f.Variants.Discriminator)
				}
			}
		}
		out = append(out, a.entry(line, v, val, depth))
	}
	if typ != nil {
		for _, f := range typ.Fields {
			if set[f.Key] {
				continue
			}
			out = append(out, cfgNode{Line: cfgLine{
				Indent: indent(depth), Key: f.Key, Path: join(path, f.Key),
				Doc: f.Doc, Type: a.typeName(f.Value), Unset: true, Known: true,
				Value: "(not set)", ValueClass: "cfg-empty",
			}})
		}
	}
	return out
}

// entry renders one key (or list item) and its value.
func (a annotator) entry(line cfgLine, v *yaml.Node, val *configref.Value, depth int) cfgNode {
	switch v.Kind {
	case yaml.ScalarNode:
		if strings.Contains(v.Value, "\n") {
			line.Value, line.ValueClass = "|", "cfg-str"
			node := cfgNode{Line: line}
			for _, l := range strings.Split(strings.TrimRight(v.Value, "\n"), "\n") {
				node.Children = append(node.Children, cfgNode{Line: cfgLine{
					Indent: indent(depth + 1), Value: l, ValueClass: "cfg-str", Path: line.Path,
				}})
			}
			return node
		}
		line.Value, line.ValueClass = scalar(v)
		return cfgNode{Line: line}
	case yaml.MappingNode:
		if len(v.Content) == 0 {
			line.Value, line.ValueClass = "{}", "cfg-empty"
			return cfgNode{Line: line}
		}
		var children []cfgNode
		switch {
		case val != nil && val.Kind == "object":
			children = a.mapping(v, a.ref.Types[val.Ref], depth+1, line.Path)
		case val != nil && val.Kind == "map":
			children = a.namedEntries(v, val.Elem, depth+1, line.Path, line.Doc)
		default:
			children = a.mapping(v, nil, depth+1, line.Path)
		}
		return fold(cfgNode{Line: line, Children: children})
	case yaml.SequenceNode:
		if len(v.Content) == 0 {
			line.Value, line.ValueClass = "[]", "cfg-empty"
			return cfgNode{Line: line}
		}
		var elem *configref.Value
		if val != nil && val.Kind == "list" {
			elem = val.Elem
		}
		node := cfgNode{Line: line}
		for _, item := range v.Content {
			node.Children = append(node.Children, a.item(item, elem, depth+1, line.Path, line))
		}
		return fold(node)
	}
	line.Value, line.ValueClass = v.Value, "cfg-str"
	return cfgNode{Line: line}
}

// namedEntries renders a map whose keys are names the operator chose
// (providers, aliases, questions): the name itself has no reference entry,
// so it carries the map field's own description.
func (a annotator) namedEntries(n *yaml.Node, elem *configref.Value, depth int, path, parentDoc string) []cfgNode {
	var out []cfgNode
	for i := 0; i+1 < len(n.Content); i += 2 {
		k, v := n.Content[i], n.Content[i+1]
		line := cfgLine{Indent: indent(depth), Key: k.Value, Path: join(path, k.Value)}
		if elem != nil {
			line.Type = "entry: " + a.typeName(elem)
			line.Doc = "A name you chose. " + parentDoc
			if elem.Kind == "object" {
				if t := a.ref.Types[elem.Ref]; t != nil && t.Doc != "" {
					line.Doc = "A name you chose. " + t.Doc
				}
			}
		}
		out = append(out, a.entry(line, v, elem, depth))
	}
	return out
}

// item renders one list element at depth (the dash's column). A mapping
// element puts its first key on the dash line and its other keys one level
// deeper, under the first key, the way YAML is normally written.
func (a annotator) item(v *yaml.Node, elem *configref.Value, depth int, path string, parent cfgLine) cfgNode {
	if v.Kind == yaml.MappingNode && len(v.Content) > 0 {
		var typ *configref.Type
		if elem != nil && elem.Kind == "object" {
			typ = a.ref.Types[elem.Ref]
		}
		rows := a.mapping(v, typ, depth+1, path+"[]")
		// Set keys come before unset ones, so rows[0] is a set key.
		rows[0].Line.Dash = true
		rows[0].Line.Indent = indent(depth)
		return cfgNode{Children: rows, Group: true}
	}
	line := cfgLine{Indent: indent(depth), Dash: true, Path: path + "[]", Doc: parent.Doc, Known: parent.Known}
	if elem != nil {
		line.Type = a.typeName(elem)
	}
	return a.entry(line, v, elem, depth)
}

// fold collapses a block with many children.
func fold(n cfgNode) cfgNode {
	if len(n.Children) > foldAbove {
		n.Fold = true
		n.FoldNote = strconv.Itoa(len(n.Children)) + " entries"
	}
	return n
}

// typeName describes a reference value for the info panel.
func (a annotator) typeName(v *configref.Value) string {
	if v == nil {
		return ""
	}
	switch v.Kind {
	case "list":
		return "list of " + a.typeName(v.Elem)
	case "map":
		return "map of name → " + a.typeName(v.Elem)
	case "object":
		return "block"
	case "int":
		return "whole number"
	case "float":
		return "number"
	case "bool":
		return "true / false"
	case "any":
		return "value (several shapes accepted)"
	}
	return v.Kind
}

func siblingValue(n *yaml.Node, key string) string {
	for i := 0; i+1 < len(n.Content); i += 2 {
		if n.Content[i].Value == key {
			return n.Content[i+1].Value
		}
	}
	return ""
}

func scalar(v *yaml.Node) (string, string) {
	switch v.Tag {
	case "!!int", "!!float":
		return v.Value, "cfg-num"
	case "!!bool":
		return v.Value, "cfg-bool"
	case "!!null":
		return "null", "cfg-null"
	}
	if v.Value == "" {
		return `""`, "cfg-empty"
	}
	return strconv.Quote(v.Value), "cfg-str"
}

func indent(depth int) string {
	if depth < 0 {
		depth = 0
	}
	return strings.Repeat("  ", depth)
}

func join(path, key string) string {
	if path == "" {
		return key
	}
	return path + "." + key
}
