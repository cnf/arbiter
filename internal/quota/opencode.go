package quota

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// OpenCode sells two things with separate accounting: Go, a subscription with
// 5-hour, weekly and monthly windows, and pay-as-you-go models (Zen) paid from
// a prepaid workspace balance. Each is its own source, because they are
// separate endpoints (so separate providers) and need different keys. Both
// are account lookups; polling them sends no inference.
//
// Ref: https://opencode.ai/docs/go (usage endpoint). The billing endpoint is
// not in OpenCode's published API document; its maintainers' bot gives it in
// https://github.com/anomalyco/opencode/issues/10448.

// OpenCodeBaseURL is where OpenCode's account endpoints live. The provider's
// own endpoint is not used: it may be a gateway.
const OpenCodeBaseURL = "https://opencode.ai"

// microCentsPerUSD is OpenCode's money unit.
const microCentsPerUSD = 100_000_000

type goMeter struct {
	Status   string    `json:"status"`  // "ok" or "rate-limited"
	Percent  *float64  `json:"percent"` // used, 0..100
	ResetsAt time.Time `json:"resetsAt"`
}

// FetchOpenCodeGo reads the Go subscription's usage windows with the key the
// traffic uses.
func FetchOpenCodeGo(ctx context.Context, client *http.Client, baseURL, apiKey, provider string) ([]Snapshot, error) {
	var body struct {
		Usage struct {
			Rolling goMeter `json:"rolling"`
			Weekly  goMeter `json:"weekly"`
			Monthly goMeter `json:"monthly"`
		} `json:"usage"`
	}
	if err := getJSON(ctx, client, strings.TrimRight(baseURL, "/")+"/inference/go/v1/usage", apiKey, &body); err != nil {
		return nil, fmt.Errorf("opencode go usage: %w", err)
	}
	snap := Snapshot{
		Provider:   provider,
		Credential: "subscription",
		Upstream:   "opencode-go",
		Live:       true,
		ObservedAt: time.Now(),
	}
	for _, m := range []struct {
		name  string
		meter goMeter
	}{{"5h", body.Usage.Rolling}, {"weekly", body.Usage.Weekly}, {"monthly", body.Usage.Monthly}} {
		// A window without a reset would never expire, so a routing guard
		// could rest on it for good: refuse it rather than keep it.
		if m.meter.Percent == nil || m.meter.ResetsAt.IsZero() {
			return nil, fmt.Errorf("opencode go usage: %s window has no percent or reset time", m.name)
		}
		w := Window{Name: m.name, Utilization: *m.meter.Percent / 100, ResetAt: m.meter.ResetsAt}
		if m.meter.Status == "rate-limited" {
			w.Status = "rejected"
		}
		snap.Windows = append(snap.Windows, w)
	}
	return []Snapshot{snap}, nil
}

// FetchOpenCodeZen reads the workspace's prepaid balance. billingKey needs
// billing read access; a key that only calls models gets HTTP 403.
func FetchOpenCodeZen(ctx context.Context, client *http.Client, baseURL, billingKey, provider string) ([]Snapshot, error) {
	var status struct {
		// A string of micro-cents.
		Balance json.Number `json:"balanceMicroCents"`
	}
	if err := getJSON(ctx, client, strings.TrimRight(baseURL, "/")+"/console/api/billing/status", billingKey, &status); err != nil {
		return nil, fmt.Errorf("opencode billing: %w", err)
	}
	microCents, err := status.Balance.Int64()
	if err != nil {
		return nil, errors.New("opencode billing: no usable balanceMicroCents")
	}
	balance := float64(microCents) / microCentsPerUSD
	return []Snapshot{{
		Provider:   provider,
		Credential: "workspace",
		Upstream:   "opencode",
		Metered:    true,
		ObservedAt: time.Now(),
		Balance:    &balance,
	}}, nil
}
