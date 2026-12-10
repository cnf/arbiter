package main

import (
	"fmt"
	"sort"
	"strings"

	"github.com/cnf/arbiter/internal/config"
)

// applyAliasPrefix adds a row for each declared forwarding name (#alias_prefix):
// a declared model that starts with its provider's AliasPrefix and has no row
// of its own gets a copy of the row for the name with the prefix removed.
// OpenRouter's "~vendor/model-latest" names point at the current version of
// one model, whose price barely moves between versions, so the target's row is
// a fair stand-in, and the forwarding name needs no hand-kept list.
//
// An exact row always wins: if the source ever lists the "~" name itself, it is
// left alone. A forwarding name whose target has no row stays unmatched, so
// coverage reports it like any other miss.
//
// Returns the rows to append and one note per row added, for stderr.
func applyAliasPrefix(rows []config.ModelCatalogEntry, declared map[string][]string, m mapping, providerNames []string) ([]config.ModelCatalogEntry, []string) {
	byKey := make(map[string]int, len(rows))
	for i, row := range rows {
		byKey[row.Provider+"\x00"+row.Model] = i
	}
	var added []config.ModelCatalogEntry
	var notes []string
	for _, p := range providerNames {
		pm, ok := m.Providers[p]
		if !ok || pm.AliasPrefix == "" {
			continue
		}
		models := append([]string(nil), declared[p]...)
		sort.Strings(models)
		for _, model := range models {
			if !strings.HasPrefix(model, pm.AliasPrefix) {
				continue
			}
			if _, exact := byKey[p+"\x00"+model]; exact {
				continue
			}
			target := strings.TrimPrefix(model, pm.AliasPrefix)
			i, ok := byKey[p+"\x00"+target]
			if !ok {
				continue
			}
			row := rows[i]
			row.Model = model
			if v, ok := m.latencyOverride(p, model); ok {
				row.LatencyMsP50 = v
			}
			byKey[p+"\x00"+model] = len(rows) + len(added)
			added = append(added, row)
			notes = append(notes, fmt.Sprintf("%s: %s uses the row for %s (alias_prefix %q)", p, model, target, pm.AliasPrefix))
		}
	}
	return added, notes
}
