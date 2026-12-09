package configref

import (
	"bytes"
	"encoding/json"
	"os"
	"sort"
	"strings"
	"testing"
)

// The committed reference.json must be what the generator produces from the
// current code, or the UI and editor schema describe a config that no longer
// exists.
func TestReferenceIsCurrent(t *testing.T) {
	ref, err := Build("../config")
	if err != nil {
		t.Fatal(err)
	}
	want, err := Marshal(ref)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(want, referenceJSON) {
		t.Fatal("reference.json is stale: run `go generate ./internal/configref` and commit the result")
	}
}

// Every key a user can write has a description. A new config field without
// one fails here, so the reference cannot silently fall behind the code.
func TestEveryFieldIsDocumented(t *testing.T) {
	ref, err := Build("../config")
	if err != nil {
		t.Fatal(err)
	}
	var missing []string
	for name, typ := range ref.Types {
		for _, f := range typ.Fields {
			if f.Doc == "" {
				missing = append(missing, name+"."+f.Key)
			}
		}
	}
	sort.Strings(missing)
	for _, m := range missing {
		t.Errorf("%s has no doc comment (first paragraph is the user-facing description)", m)
	}
}

// The component `config:` blocks resolve to their per-type options.
func TestComponentVariants(t *testing.T) {
	ref, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	for typeName, wantOpt := range map[string][2]string{
		"ClassifierConfig": {"decisions", "DecisionsOptions"},
		"RouterConfig":     {"policy", "PolicyRouterOptions"},
		"GuardrailConfig":  {"unpin", "UnpinOptions"},
	} {
		f := ref.Types[typeName].Field("config")
		if f == nil || f.Variants == nil {
			t.Fatalf("%s.config has no variants", typeName)
		}
		if got := f.Variants.Options[wantOpt[0]]; got != wantOpt[1] {
			t.Errorf("%s.config[type=%s] = %q, want %q", typeName, wantOpt[0], got, wantOpt[1])
		}
		if _, ok := ref.Types[wantOpt[1]]; !ok {
			t.Errorf("%s not in reference", wantOpt[1])
		}
	}
	// Nested option structs are reached too.
	for _, n := range []string{"PolicyRuleOptions", "PolicyWhenOptions", "PolicySetOptions", "DecisionQuestionOptions"} {
		if _, ok := ref.Types[n]; !ok {
			t.Errorf("%s not in reference", n)
		}
	}
}

// The committed editor schema must match the code, same as reference.json.
func TestJSONSchemaIsCurrent(t *testing.T) {
	ref, err := Build("../config")
	if err != nil {
		t.Fatal(err)
	}
	want, err := JSONSchema(ref)
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(SchemaPath)
	if err != nil {
		t.Fatalf("%v (run `go generate ./internal/configref`)", err)
	}
	if !bytes.Equal(want, got) {
		t.Fatal("docs/arbiter.schema.json is stale: run `go generate ./internal/configref` and commit the result")
	}
}

// The schema is closed (a typo is flagged, as the loader would) and checks a
// component's config: block against the options of its type.
func TestJSONSchemaShape(t *testing.T) {
	ref, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := JSONSchema(ref)
	if err != nil {
		t.Fatal(err)
	}
	var s struct {
		Definitions map[string]struct {
			AdditionalProperties *bool                             `json:"additionalProperties"`
			Properties           map[string]map[string]interface{} `json:"properties"`
			AllOf                []json.RawMessage                 `json:"allOf"`
		} `json:"definitions"`
	}
	if err := json.Unmarshal(raw, &s); err != nil {
		t.Fatal(err)
	}
	prov := s.Definitions["ProviderConfig"]
	if prov.AdditionalProperties == nil || *prov.AdditionalProperties {
		t.Error("objects must be closed so typos are flagged")
	}
	if d, _ := prov.Properties["timeout"]["description"].(string); !strings.Contains(d, "Request timeout") {
		t.Errorf("field descriptions missing: %v", prov.Properties["timeout"])
	}
	gr := s.Definitions["GuardrailConfig"]
	if len(gr.AllOf) != 4 {
		t.Errorf("guardrail config: want one if/then per type (4), got %d", len(gr.AllOf))
	}
	if enum, _ := gr.Properties["type"]["enum"].([]interface{}); len(enum) != 4 {
		t.Errorf("guardrail type enum = %v", gr.Properties["type"]["enum"])
	}
	if !strings.Contains(string(gr.AllOf[0]), `"#/definitions/PromptRewriteOptions"`) {
		t.Errorf("first branch (prompt_rewrite) should point at its options: %s", gr.AllOf[0])
	}
}
