package config

import (
	"fmt"
	"log/slog"
	"sort"
	"strings"

	arbitererrors "github.com/cnf/arbiter/pkg/errors"
	"github.com/cnf/arbiter/pkg/types"
)

// stripRemovedCostClass removes every use of the retired cost_class axis
// (and its older spelling cost_sensitivity) that would otherwise fail
// validation, so a config written before the removal still loads. Each removal
// is recorded in c.Deprecations, which the caller logs as a warning:
//
//   - a classifier with `axis: cost_class` is dropped;
//   - a decisions question on that axis is dropped, and a decisions
//     classifier left with no questions is dropped with it;
//   - a force alias's cost_class key is dropped (the alias stays).
//
// A policy rule's `when: {cost_class: ...}` is NOT stripped: it fails load
// (see validateNoRemovedCostClassRules).
func (c *Config) stripRemovedCostClass() {
	kept := c.Classifiers[:0]
	for _, cc := range c.Classifiers {
		if types.IsRemovedCostClassAxis(cc.Axis) {
			c.deprecate("classifier %q fills the removed axis %q; the classifier is ignored (use %q)", cc.Name, cc.Axis, types.AxisWorkloadName)
			continue
		}
		if cc.Type == "decisions" {
			if qs, ok := cc.Config["questions"].(map[string]interface{}); ok && len(qs) > 0 {
				for _, qname := range sortedMapKeys(qs) {
					q, _ := qs[qname].(map[string]interface{})
					if axis, _ := q["axis"].(string); types.IsRemovedCostClassAxis(axis) {
						c.deprecate("classifier %q: question %q fills the removed axis %q; the question is ignored (use %q)", cc.Name, qname, axis, types.AxisWorkloadName)
						delete(qs, qname)
					}
				}
				if len(qs) == 0 {
					c.deprecate("classifier %q has no questions left after ignoring the removed axis; the classifier is ignored", cc.Name)
					continue
				}
			}
		}
		kept = append(kept, cc)
	}
	c.Classifiers = kept

	for _, name := range sortedMapKeys(c.Aliases) {
		a := c.Aliases[name]
		for _, axis := range []string{types.RemovedCostClassAxis, types.RemovedCostSensitivityAxis} {
			if _, ok := a.Force[axis]; ok {
				c.deprecate("alias %q forces the removed axis %q; the key is ignored (use %q)", name, axis, types.AxisWorkloadName)
				delete(a.Force, axis)
			}
		}
	}
}

// validateNoRemovedCostClassRules fails load on a policy rule that still
// conditions on the removed cost_class axis. Unlike a classifier (ignored with
// a warning), a rule cannot be ignored safely: dropping the predicate widens
// the rule, and dropping the rule changes what the rules after it see.
func (c *Config) validateNoRemovedCostClassRules() error {
	for _, rc := range c.Routers {
		if rc.Type != "policy" {
			continue
		}
		rules, _ := rc.Config["rules"].([]interface{})
		for i, item := range rules {
			rule, _ := item.(map[string]interface{})
			when, _ := rule["when"].(map[string]interface{})
			for _, axis := range []string{types.RemovedCostClassAxis, types.RemovedCostSensitivityAxis} {
				if _, ok := when[axis]; ok {
					return arbitererrors.NewConfigError(fmt.Sprintf("router %q rule %d: `%s` has been removed; use `%s` (%s)", rc.Name, i, axis, types.AxisWorkloadName, strings.Join(types.KnownWorkloads, ", ")), nil)
				}
			}
		}
	}
	return nil
}

func (c *Config) deprecate(format string, args ...interface{}) {
	c.Deprecations = append(c.Deprecations, fmt.Sprintf(format, args...))
}

// LogDeprecations logs every entry of c.Deprecations at warn level. Called
// on startup and on every reload, so a config still naming cost_class keeps
// saying so until it is fixed.
func (c *Config) LogDeprecations(path string) {
	for _, d := range c.Deprecations {
		slog.Warn("config uses a removed setting; it is ignored", "config", path, "problem", d)
	}
}

// validateWorkloadVocabulary enforces the workload axis's CLOSED vocabulary
// (types.KnownWorkloads) everywhere config can name a workload value: what a
// classifier can fill it with, what a force alias forces, and what a `when:`
// rule matches. A value outside the set fails load naming the valid ones.
//
// The escape label of an llm classifier or decisions choice is exempt: it is
// never written to the axis (an escape fills types.UnmatchedValue), so its
// name is free. A `when:` rule may name types.UnmatchedValue for the same
// reason.
func (c *Config) validateWorkloadVocabulary() error {
	check := func(where, v string) error {
		if types.IsKnownWorkload(v) {
			return nil
		}
		return arbitererrors.NewConfigError(fmt.Sprintf("%s: %q is not a workload (want one of %s)", where, v, strings.Join(types.KnownWorkloads, ", ")), nil)
	}
	labelNames := func(where string, raw interface{}, escape string) error {
		labels, _ := types.ParseLabels(raw)
		for _, l := range labels {
			if escape != "" && strings.EqualFold(l.Name, escape) {
				continue
			}
			if err := check(where, l.Name); err != nil {
				return err
			}
		}
		return nil
	}

	for _, cc := range c.Classifiers {
		where := fmt.Sprintf("classifier %q", cc.Name)
		switch cc.Type {
		case "heuristic":
			if cc.Axis != types.AxisWorkloadName {
				continue
			}
			groups, _ := stringListMapKeys(cc.Config, "keywords", "detectors")
			sort.Strings(groups)
			for _, g := range groups {
				if err := check(where+" keyword group", g); err != nil {
					return err
				}
			}
			if v, ok := cc.Config["value"].(string); ok && v != "" {
				if err := check(where+" value", v); err != nil {
					return err
				}
			}
		case "llm":
			if cc.Axis != types.AxisWorkloadName {
				continue
			}
			escape, _ := cc.Config["escape"].(string)
			if err := labelNames(where+" label", cc.Config["labels"], escape); err != nil {
				return err
			}
		case "decisions":
			qs, _ := cc.Config["questions"].(map[string]interface{})
			for _, qname := range sortedMapKeys(qs) {
				q, _ := qs[qname].(map[string]interface{})
				if axis, _ := q["axis"].(string); axis != types.AxisWorkloadName {
					continue
				}
				qwhere := fmt.Sprintf("%s question %q", where, qname)
				qtype, _ := q["type"].(string)
				switch qtype {
				case types.DecisionNoul:
					v, _ := q["value"].(string)
					if err := check(qwhere+" value", v); err != nil {
						return err
					}
				case types.DecisionScore:
					levels, _ := types.ParseScoreLevels(q["levels"])
					for _, l := range levels {
						if err := check(qwhere+" level", l.Name); err != nil {
							return err
						}
					}
				default:
					escape, _ := q["escape"].(string)
					if err := labelNames(qwhere+" label", q["labels"], escape); err != nil {
						return err
					}
				}
			}
		}
	}

	for _, name := range sortedMapKeys(c.Aliases) {
		for _, v := range c.Aliases[name].Force[types.AxisWorkloadName] {
			if err := check(fmt.Sprintf("alias %q force", name), v); err != nil {
				return err
			}
		}
	}

	for _, rc := range c.Routers {
		if rc.Type != "policy" {
			continue
		}
		rules, _ := rc.Config["rules"].([]interface{})
		for i, item := range rules {
			rule, _ := item.(map[string]interface{})
			when, _ := rule["when"].(map[string]interface{})
			v, ok := when[types.AxisWorkloadName].(string)
			if !ok || v == types.UnmatchedValue {
				continue
			}
			if err := check(fmt.Sprintf("router %q rule %d when", rc.Name, i), v); err != nil {
				return err
			}
		}
	}
	return nil
}

func sortedMapKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
