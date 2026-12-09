package configref

import (
	"encoding/json"
	"sort"
)

// JSONSchema renders the reference as a JSON Schema (draft-07) for editors:
// yaml-language-server (VS Code's YAML extension, Neovim, Helix, ...) uses
// it for completion, hover text and validation while typing arbiter.yaml
// (#105).
//
// Every object is closed (additionalProperties: false), mirroring the
// loader's strict decoding, so a typo is underlined in the editor before it
// becomes a load error. A component's `config:` block is checked against
// the options of its `type:` through if/then branches.
//
// The schema checks keys and basic types only. Cross-references (does this
// alias exist, is this label producible) stay with the loader, which is
// what actually decides whether a config is valid.
//
// SchemaPath is where the generator writes the schema, relative to this
// package's directory.
const SchemaPath = "../../docs/arbiter.schema.json"

func JSONSchema(r *Reference) ([]byte, error) {
	defs := map[string]interface{}{}
	names := make([]string, 0, len(r.Types))
	for n := range r.Types {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		defs[n] = objectSchema(r.Types[n])
	}
	root := map[string]interface{}{
		"$schema":     "http://json-schema.org/draft-07/schema#",
		"$id":         "https://github.com/cnf/arbiter/arbiter.schema.json",
		"title":       "Arbiter configuration (arbiter.yaml)",
		"description": "Generated from the Arbiter source; the loader is the final word on validity.",
		"$ref":        "#/definitions/" + r.Root,
		"definitions": defs,
	}
	b, err := json.MarshalIndent(root, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

func objectSchema(t *Type) map[string]interface{} {
	props := map[string]interface{}{}
	var branches []interface{}
	enums := map[string][]string{} // discriminator key -> valid values
	for _, f := range t.Fields {
		p := valueSchema(f.Value)
		if f.Doc != "" {
			p["description"] = f.Doc
		}
		if f.Variants != nil {
			// The shape comes from the branches below; here it is only "an
			// object", plus the list of valid discriminator values.
			p = map[string]interface{}{"type": "object", "description": f.Doc}
			opts := make([]string, 0, len(f.Variants.Options))
			for v := range f.Variants.Options {
				opts = append(opts, v)
			}
			sort.Strings(opts)
			for _, v := range opts {
				branches = append(branches, map[string]interface{}{
					"if": map[string]interface{}{
						"properties": map[string]interface{}{f.Variants.Discriminator: map[string]interface{}{"const": v}},
						"required":   []string{f.Variants.Discriminator},
					},
					"then": map[string]interface{}{
						"properties": map[string]interface{}{f.Key: map[string]interface{}{"$ref": "#/definitions/" + f.Variants.Options[v]}},
					},
				})
			}
			enums[f.Variants.Discriminator] = opts
		}
		props[f.Key] = p
	}
	for key, opts := range enums {
		if d, ok := props[key].(map[string]interface{}); ok {
			d["enum"] = opts
		}
	}
	s := map[string]interface{}{
		"type":                 "object",
		"properties":           props,
		"additionalProperties": false,
	}
	if t.Doc != "" {
		s["description"] = t.Doc
	}
	if len(branches) > 0 {
		s["allOf"] = branches
	}
	return s
}

func valueSchema(v *Value) map[string]interface{} {
	if v == nil {
		return map[string]interface{}{}
	}
	switch v.Kind {
	case "string":
		return map[string]interface{}{"type": "string"}
	case "bool":
		return map[string]interface{}{"type": "boolean"}
	case "int":
		return map[string]interface{}{"type": "integer"}
	case "float":
		return map[string]interface{}{"type": "number"}
	case "list":
		return map[string]interface{}{"type": "array", "items": valueSchema(v.Elem)}
	case "map":
		return map[string]interface{}{"type": "object", "additionalProperties": valueSchema(v.Elem)}
	case "object":
		return map[string]interface{}{"$ref": "#/definitions/" + v.Ref}
	}
	// "any": several accepted shapes (labels, match, target); the loader
	// checks them.
	return map[string]interface{}{}
}
