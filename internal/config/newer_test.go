package config

import (
	"os"
	"reflect"
	"slices"
	"testing"
)

// loadWithCatalog loads latestConfig with a catalog file beside it.
func loadWithCatalog(t *testing.T, models, catalog string) *Config {
	t.Helper()
	dir := t.TempDir()
	body := latestConfig(models, opusAlias) + "model_catalog_file: \"catalog.yaml\"\n"
	for name, s := range map[string]string{"arbiter.yaml": body, "catalog.yaml": "model_catalog:\n" + catalog} {
		if err := os.WriteFile(dir+"/"+name, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cfg, err := Load(dir + "/arbiter.yaml")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	return cfg
}

func row(model, date string) string {
	s := "  - { provider: claude, model: " + model
	if date != "" {
		s += ", release_date: " + date
	}
	return s + " }\n"
}

func TestNewerModels(t *testing.T) {
	const old, mid, new = "claude-opus-5-4", "claude-opus-5-5", "claude-opus-5-6"
	newer := func(model, date string, declared bool) []NewerModel {
		return []NewerModel{{Alias: "opus", Provider: "claude", Current: mid, Newer: model, Released: date, Declared: declared}}
	}
	for _, tc := range []struct {
		name, models, catalog string
		want                  []NewerModel
	}{
		{"newer, not declared", `"` + mid + `"`,
			row(mid, "2026-09-22") + row(new, "2026-12-21"), newer(new, "2026-12-21", false)},
		{"newer, declared lower down", `"` + mid + `", "` + new + `"`,
			row(mid, "2026-09-22") + row(new, "2026-12-21"), newer(new, "2026-12-21", true)},
		{"already on the newest", `"` + mid + `"`,
			row(mid, "2026-09-22") + row(old, "2026-05-28"), nil},
		{"same date is not newer", `"` + mid + `"`,
			row(mid, "2026-09-22") + row(mid+"-20260922", "2026-09-22"), nil},
		{"base name over its variant", `"` + mid + `"`,
			row(mid, "2026-09-22") + row(new+"-fast", "2026-12-21") + row(new, "2026-12-21"), newer(new, "2026-12-21", false)},
		{"declared over undeclared on one date", `"` + mid + `", "` + new + `-long"`,
			row(mid, "2026-09-22") + row(new+"-long", "2026-12-21") + row(new, "2026-12-21"), newer(new+"-long", "2026-12-21", true)},
		{"current has no date", `"` + mid + `"`, row(mid, "") + row(new, "2026-12-21"), nil},
		{"current has no row", `"` + mid + `"`, row(new, "2026-12-21"), nil},
		{"candidate has no date", `"` + mid + `"`, row(mid, "2026-09-22") + row(new, ""), nil},
		{"a month is not a date", `"` + mid + `"`, row(mid, "2026-09-22") + row(new, `"2026-12"`), nil},
		{"does not fit the pattern", `"` + mid + `"`,
			row(mid, "2026-09-22") + row("claude-sonnet-5-6", "2026-12-21"), nil},
		{"not a chat model", `"` + mid + `"`,
			row(mid, "2026-09-22") + "  - { provider: claude, model: " + new + ", release_date: 2026-12-21, mode: embedding }\n", nil},
		{"another provider's model", `"` + mid + `"`,
			row(mid, "2026-09-22") + "  - { provider: other, model: " + new + ", release_date: 2026-12-21 }\n", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := loadWithCatalog(t, tc.models, tc.catalog).NewerModels(); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("got %+v, want %+v", got, tc.want)
			}
		})
	}
}

// The undeclared model is only ever advice: it is not declared, not in the
// catalog routing and /models read, not what the alias uses, and does not
// start a new epoch.
func TestNewerModelStaysUnroutable(t *testing.T) {
	const current, undeclared = "claude-opus-5-5", "claude-opus-5-6"
	with := loadWithCatalog(t, `"`+current+`"`, row(current, "2026-09-22")+row(undeclared, "2026-12-21"))
	without := loadWithCatalog(t, `"`+current+`"`, row(current, "2026-09-22"))

	if len(with.NewerModels()) != 1 {
		t.Fatal("no notice, so this test proves nothing")
	}
	if with.Providers["claude"].declaresAny(undeclared) {
		t.Error("the undeclared model became declared")
	}
	if slices.ContainsFunc(with.ModelCatalog, func(e ModelCatalogEntry) bool { return e.Model == undeclared }) {
		t.Error("the undeclared model is in ModelCatalog")
	}
	if got := with.Aliases["opus"].Model; got != current {
		t.Errorf("alias uses %q, want %q", got, current)
	}
	if with.Epoch() != without.Epoch() {
		t.Error("an undeclared catalog row changed the epoch")
	}
}
