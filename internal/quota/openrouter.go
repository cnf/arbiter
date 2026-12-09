package quota

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// OpenRouter credit tracking (#97). Unlike a CLIProxyAPI subscription, this is
// metered credit: a key may carry a spending limit that resets daily, weekly or
// monthly (or never), and the account has a dollar balance. Both are read-only
// account lookups; polling them sends no inference.
//
// Ref: https://openrouter.ai/docs/api_reference/limits

// orKey is the part of GET /key's "data" used here.
type orKey struct {
	Label          string   `json:"label"`
	Limit          *float64 `json:"limit"`
	LimitRemaining *float64 `json:"limit_remaining"`
	LimitReset     *string  `json:"limit_reset"`
	UsageDaily     *float64 `json:"usage_daily"`
}

// orCredits is GET /credits's "data".
type orCredits struct {
	TotalCredits float64 `json:"total_credits"`
	TotalUsage   float64 `json:"total_usage"`
}

// FetchOpenRouter reads the inference key's limit state (GET /key) and, when a
// management key is given, the account balance (GET /credits, which OpenRouter
// documents as management-key only). baseURL is the provider's own endpoint
// ("https://openrouter.ai/api/v1"). It returns one snapshot for the provider.
//
// A failing /credits does not fail the snapshot: the key limit is still worth
// showing, and the failure is reported in Err.
func FetchOpenRouter(ctx context.Context, client *http.Client, baseURL, apiKey, managementKey, provider string) ([]Snapshot, error) {
	base := strings.TrimRight(baseURL, "/")
	var key orKey
	if err := getOpenRouter(ctx, client, base+"/key", apiKey, &key); err != nil {
		return nil, fmt.Errorf("openrouter key: %w", err)
	}
	now := time.Now()
	snap := Snapshot{
		Provider:   provider,
		Credential: key.Label,
		Upstream:   "openrouter",
		Metered:    true,
		ObservedAt: now,
		UsageToday: key.UsageDaily,
	}
	if key.Limit != nil && *key.Limit > 0 && key.LimitRemaining != nil {
		reset := ""
		if key.LimitReset != nil {
			reset = *key.LimitReset
		}
		w := Window{
			Name:        limitWindowName(reset),
			Utilization: 1 - *key.LimitRemaining / *key.Limit,
			ResetAt:     nextLimitReset(reset, now),
			Limit:       *key.Limit,
			Remaining:   *key.LimitRemaining,
		}
		if w.Utilization < 0 {
			w.Utilization = 0
		}
		snap.Windows = append(snap.Windows, w)
	}
	if managementKey != "" {
		var credits orCredits
		if err := getOpenRouter(ctx, client, base+"/credits", managementKey, &credits); err != nil {
			snap.Err = fmt.Sprintf("openrouter credits: %v", err)
		} else {
			left := credits.TotalCredits - credits.TotalUsage
			snap.Balance = &left
		}
	}
	return []Snapshot{snap}, nil
}

func getOpenRouter(ctx context.Context, client *http.Client, url, bearer string, into any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+bearer)
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return fmt.Errorf("read: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	var env struct {
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(body, &env); err != nil || len(env.Data) == 0 {
		return fmt.Errorf("decode: unexpected body")
	}
	if err := json.Unmarshal(env.Data, into); err != nil {
		return fmt.Errorf("decode: %w", err)
	}
	return nil
}

// limitWindowName names a key-limit window by its reset period; a limit that
// never resets is "total".
func limitWindowName(reset string) string {
	if reset == "" {
		return "total"
	}
	return reset
}

// nextLimitReset is when a key limit next resets. OpenRouter resets on UTC
// boundaries; a week starts on Monday. An unknown or empty period never resets.
func nextLimitReset(reset string, now time.Time) time.Time {
	u := now.UTC()
	day := time.Date(u.Year(), u.Month(), u.Day(), 0, 0, 0, 0, time.UTC)
	switch reset {
	case "daily":
		return day.AddDate(0, 0, 1)
	case "weekly":
		// Days until next Monday: Monday → 7, Sunday → 1.
		days := (8 - int(u.Weekday())) % 7
		if days == 0 {
			days = 7
		}
		return day.AddDate(0, 0, days)
	case "monthly":
		return time.Date(u.Year(), u.Month()+1, 1, 0, 0, 0, 0, time.UTC)
	}
	return time.Time{}
}
