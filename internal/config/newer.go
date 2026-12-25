package config

import (
	"slices"
	"time"

	"github.com/cnf/arbiter/pkg/types"
)

// NewerModel says that the catalog knows a newer model for a latest alias than
// the one it uses. It is advice for the operator: nothing routes on it.
type NewerModel struct {
	Alias    string
	Provider string
	Current  string // the model the alias uses
	Newer    string // the newest model fitting the alias's match
	Released string // Newer's release date, YYYY-MM-DD
	// Declared: Newer is in the provider's models already, below Current.
	Declared bool
}

// NewerModels lists the latest aliases that could follow a newer model, by
// alias name. An alias whose current model has no known release date is left
// out, as is a candidate without one: no date, no claim.
func (c *Config) NewerModels() []NewerModel {
	released := make(map[string]string, len(c.ModelCatalog))
	for _, e := range c.ModelCatalog {
		released[e.Provider+"\x00"+e.Model] = e.ReleaseDate
	}
	var out []NewerModel
	for _, name := range sortedMapKeys(c.Aliases) {
		a := c.Aliases[name]
		current := released[a.Provider+"\x00"+a.Model]
		if a.Match == "" || !fullDate(current) {
			continue
		}
		best := NewerModel{Alias: name, Provider: a.Provider, Current: a.Model, Released: current}
		consider := func(model, date string, declared bool) {
			if !types.MatchStar(a.Match, model) || !fullDate(date) || date < best.Released {
				return
			}
			// On the same date, keep a declared model over an undeclared one,
			// then the shorter name: "x" over its variant "x-fast".
			if date == best.Released && (best.Newer == "" || best.Declared || len(model) >= len(best.Newer)) {
				return
			}
			best.Newer, best.Released, best.Declared = model, date, declared
		}
		for _, m := range c.Providers[a.Provider].Models {
			consider(m, released[a.Provider+"\x00"+m], true)
		}
		for _, e := range c.followable {
			if e.Provider == a.Provider {
				consider(e.Model, e.ReleaseDate, false)
			}
		}
		if best.Newer != "" {
			out = append(out, best)
		}
	}
	return out
}

// followed reports whether some latest alias would use e's model if its
// provider declared it. It runs before resolveLatestAliases, on the aliases as
// written.
func (c *Config) followed(e ModelCatalogEntry) bool {
	if e.Mode != "" && e.Mode != ModeChat {
		return false // latest searches models: only
	}
	return slices.ContainsFunc(sortedMapKeys(c.Aliases), func(name string) bool {
		a := c.Aliases[name]
		return a.Type == aliasLatest && a.Provider == e.Provider && types.MatchStar(a.Match, e.Model)
	})
}

// fullDate reports whether s is a YYYY-MM-DD date. Full dates compare as
// strings; a bare year or month cannot be ordered against one.
func fullDate(s string) bool {
	_, err := time.Parse(time.DateOnly, s)
	return err == nil
}
