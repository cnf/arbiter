package configref

import (
	"bytes"
	"sort"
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
