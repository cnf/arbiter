package quota

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// OpenAI API spend tracking. OpenAI has no documented endpoint for the prepaid
// credit balance, so Balance stays nil; what an Admin API key can read is the
// organization's billed cost per UTC day and its monthly hard spend limit.
// Both are account lookups; polling them sends no inference.
//
// Ref: https://developers.openai.com/api/docs/guides/admin-apis

// OpenAIBaseURL is where OpenAI's admin endpoints live. The provider's own
// endpoint is not used: it may be a gateway, which must never be handed an
// organization Admin key.
const OpenAIBaseURL = "https://api.openai.com/v1"

// openAICosts is the part of GET /organization/costs used here. json.Number
// takes the amount whether it arrives as a number or a quoted decimal.
type openAICosts struct {
	Data []struct {
		StartTime int64 `json:"start_time"`
		Results   []struct {
			Amount struct {
				Value    json.Number `json:"value"`
				Currency string      `json:"currency"`
			} `json:"amount"`
		} `json:"results"`
	} `json:"data"`
	HasMore bool `json:"has_more"`
}

// openAISpendLimit is the part of GET /organization/spend_limit used here.
type openAISpendLimit struct {
	ThresholdAmount int64  `json:"threshold_amount"` // cents
	Currency        string `json:"currency"`
	Interval        string `json:"interval"`
	Enforcement     struct {
		Status string `json:"status"` // "enforcing" while it blocks requests
	} `json:"enforcement"`
}

// errNotFound is an HTTP 404 from an account endpoint.
var errNotFound = errors.New("HTTP 404")

// FetchOpenAI reads the organization's spend this UTC month and its monthly
// hard spend limit, with an Admin API key. It returns one snapshot for the
// provider, covering the whole organization.
//
// A failing spend_limit does not fail the snapshot: the spend is still worth
// showing, and the failure is reported in Err.
func FetchOpenAI(ctx context.Context, client *http.Client, baseURL, adminKey, provider string) ([]Snapshot, error) {
	return fetchOpenAI(ctx, client, baseURL, adminKey, provider, time.Now())
}

func fetchOpenAI(ctx context.Context, client *http.Client, baseURL, adminKey, provider string, now time.Time) ([]Snapshot, error) {
	base := strings.TrimRight(baseURL, "/")
	month, today, err := openAISpend(ctx, client, base, adminKey, now)
	if err != nil {
		return nil, fmt.Errorf("openai costs: %w", err)
	}
	snap := Snapshot{
		Provider:   provider,
		Credential: "organization",
		Upstream:   "openai",
		Metered:    true,
		ObservedAt: now,
		UsageToday: today,
		UsageMonth: &month,
	}
	var limit openAISpendLimit
	err = getJSON(ctx, client, base+"/organization/spend_limit", adminKey, &limit)
	switch {
	case errors.Is(err, errNotFound):
		// No spend limit configured: there is no window to show.
	case err != nil:
		snap.Err = fmt.Sprintf("openai spend limit: %v", err)
	case limit.ThresholdAmount <= 0:
	case limit.Interval != "month" || !strings.EqualFold(limit.Currency, "usd"):
		snap.Err = fmt.Sprintf("openai spend limit: unsupported interval %q or currency %q", limit.Interval, limit.Currency)
	default:
		size := float64(limit.ThresholdAmount) / 100
		w := Window{
			Name:        "monthly",
			Utilization: max(0, month/size),
			ResetAt:     nextLimitReset("monthly", now),
			Limit:       size,
			// Enforcement is not instantaneous, so spend can pass the limit.
			Remaining: max(0, size-month),
		}
		if limit.Enforcement.Status == "enforcing" {
			w.Status = "rejected"
		}
		snap.Windows = []Window{w}
	}
	return []Snapshot{snap}, nil
}

// openAISpend sums the organization's daily cost buckets for now's UTC month.
// today is nil when no bucket for the current day was reported.
func openAISpend(ctx context.Context, client *http.Client, base, adminKey string, now time.Time) (month float64, today *float64, err error) {
	u := now.UTC()
	monthStart := time.Date(u.Year(), u.Month(), 1, 0, 0, 0, 0, time.UTC)
	dayStart := time.Date(u.Year(), u.Month(), u.Day(), 0, 0, 0, 0, time.UTC)
	query := url.Values{
		"start_time":   {strconv.FormatInt(monthStart.Unix(), 10)},
		"bucket_width": {"1d"},
		"limit":        {"31"}, // a whole month in one page; the default is 7
	}
	var costs openAICosts
	if err := getJSON(ctx, client, base+"/organization/costs?"+query.Encode(), adminKey, &costs); err != nil {
		return 0, nil, err
	}
	if costs.HasMore {
		return 0, nil, errors.New("more than one page for a month; the total would be too low")
	}
	for _, bucket := range costs.Data {
		sum := 0.0
		for _, r := range bucket.Results {
			if !strings.EqualFold(r.Amount.Currency, "usd") {
				return 0, nil, fmt.Errorf("unsupported currency %q", r.Amount.Currency)
			}
			v, err := r.Amount.Value.Float64()
			if err != nil {
				return 0, nil, fmt.Errorf("decode amount: %w", err)
			}
			sum += v
		}
		month += sum
		if bucket.StartTime == dayStart.Unix() {
			today = &sum
		}
	}
	return month, today, nil
}

// getJSON reads one account endpoint with a bearer key into into.
func getJSON(ctx context.Context, client *http.Client, endpoint, bearer string, into any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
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
	if resp.StatusCode == http.StatusNotFound {
		return errNotFound
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	if err := json.Unmarshal(body, into); err != nil {
		return fmt.Errorf("decode: %w", err)
	}
	return nil
}
