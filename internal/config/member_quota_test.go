package config

import (
	"fmt"
	"strings"
	"testing"
)

// memberQuotaYAML is a group whose first member names provider and carries the
// given quota_used_below.
func memberQuotaYAML(provider, guard string) string {
	return fmt.Sprintf(`
providers:
  sub:
    type: "anthropic"
    endpoint: "http://localhost:1"
    models: ["sub-model"]
  metered:
    type: "openai"
    endpoint: "http://localhost:2/v1"
    models: ["metered-model"]
aliases:
  pin: { type: "pinned", provider: "sub", model: "sub-model" }
  inner: { type: "group", select: "ordered", members: [{ provider: "sub", model: "sub-model" }] }
  coding:
    type: "group"
    select: "ordered"
    members:
      - { provider: %q, quota_used_below: %s }
      - { provider: "metered", model: "metered-model" }
routers:
  - name: "primary"
    type: "simple"
    config: { default_provider: "metered" }
`, provider, guard)
}

func TestMemberQuotaUsedBelowLoads(t *testing.T) {
	for _, provider := range []string{"sub", "pin"} {
		cfg := loadConfigOK(t, memberQuotaYAML(provider, `{ "5h": 0.9, "7d": 1 }`))
		got := cfg.Aliases["coding"].Members
		if got[0].QuotaUsedBelow["5h"] != 0.9 || got[0].QuotaUsedBelow["7d"] != 1 || got[1].QuotaUsedBelow != nil {
			t.Errorf("%s: members = %+v", provider, got)
		}
	}
}

func TestMemberQuotaUsedBelowRejected(t *testing.T) {
	for _, tc := range []struct{ name, provider, guard, want string }{
		{"zero", "sub", `{ "5h": 0 }`, "quota_used_below.5h"},
		{"negative", "sub", `{ "5h": -0.5 }`, "quota_used_below.5h"},
		{"a percentage", "sub", `{ "5h": 90 }`, "quota_used_below.5h"},
		{"not a number", "sub", `{ "5h": .nan }`, "quota_used_below.5h"},
		{"text", "sub", `{ "5h": "high" }`, "float64"},
		{"not a map", "sub", `0.9`, "map[string]float64"},
		{"on a group", "inner", `{ "5h": 0.9 }`, "group alias"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := loadConfig(t, memberQuotaYAML(tc.provider, tc.guard))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want one naming %q", err, tc.want)
			}
		})
	}
}
