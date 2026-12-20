// Package configref is the config reference: every key arbiter.yaml accepts,
// with its type and a user-facing description (#102).
//
// Go doc comments do not exist at runtime, so the reference is generated at
// build time: Build reads the config structs by reflection (what keys exist,
// and their types) and their source by go/ast (the comments). `go generate`
// writes the result to reference.json, which is embedded; TestReferenceIsCurrent
// fails when the committed file no longer matches the code, and
// TestEveryFieldIsDocumented fails when a key has no description.
//
// The description of a field is the FIRST paragraph of its doc comment (see
// internal/config/components.go for the convention). Later paragraphs are
// developer notes and are left out.
package configref

//go:generate go run ./gen

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"sync"
)

// Reference is the whole config reference.
type Reference struct {
	// Root is the type name of the top level of arbiter.yaml.
	Root string `json:"root"`
	// Types holds every object type reachable from Root, by Go type name.
	Types map[string]*Type `json:"types"`
}

// Type is one object (a YAML mapping with fixed keys).
type Type struct {
	Name   string   `json:"name"`
	Doc    string   `json:"doc"`
	Fields []*Field `json:"fields"`
}

// Field is one key of a Type.
type Field struct {
	Key string `json:"name"`
	Doc string `json:"doc"`
	// Value describes what the key holds.
	Value *Value `json:"value"`
	// Variants is set when the key's shape depends on a sibling key: the
	// `config:` block of a classifier, router or guardrail is a different
	// object for each `type:`. Maps the sibling's value to the Type name.
	Variants *Variants `json:"variants,omitempty"`
}

// Variants: see Field.Variants.
type Variants struct {
	// Discriminator is the sibling key choosing the variant ("type").
	Discriminator string `json:"discriminator"`
	// Options maps each discriminator value to a Type name.
	Options map[string]string `json:"options"`
}

// Value is a value's shape.
type Value struct {
	// Kind is one of string, bool, int, float, list, map, object, any.
	Kind string `json:"kind"`
	// Ref is the Type name of an object.
	Ref string `json:"ref,omitempty"`
	// Elem is the element of a list or the value of a map (map keys are
	// always strings).
	Elem *Value `json:"elem,omitempty"`
}

//go:embed reference.json
var referenceJSON []byte

var (
	loadOnce sync.Once
	loaded   *Reference
	loadErr  error
)

// Load returns the embedded reference.
func Load() (*Reference, error) {
	loadOnce.Do(func() {
		var r Reference
		if err := json.Unmarshal(referenceJSON, &r); err != nil {
			loadErr = fmt.Errorf("configref: embedded reference.json: %w", err)
			return
		}
		loaded = &r
	})
	return loaded, loadErr
}

// Marshal renders a reference the way reference.json is written, so the
// generator and the up-to-date test produce identical bytes.
func Marshal(r *Reference) ([]byte, error) {
	b, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}
