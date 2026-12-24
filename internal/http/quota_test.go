package http

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cnf/arbiter/internal/logging"
	"github.com/cnf/arbiter/internal/pipeline"
	"github.com/cnf/arbiter/internal/quota"
)

type fixedQuota []quota.Snapshot

func (f fixedQuota) Snapshots() []quota.Snapshot { return f }

func f64(v float64) *float64 { return &v }

// TestQuotaReportHeadlineAndExpiry proves the headline is the most-used
// current window, and that a window reset since it was observed reports no
// numbers rather than the old reading.
func TestQuotaReportHeadlineAndExpiry(t *testing.T) {
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	snaps := []quota.Snapshot{
		{
			Provider: "claude", Credential: "a", Upstream: "claude",
			ObservedAt: now.Add(-2 * time.Hour), PolledAt: now, Limiting: "5h",
			Windows: []quota.Window{
				{Name: "5h", Utilization: 0.99, Status: "allowed", ResetAt: now.Add(-time.Minute)}, // expired
				{Name: "7d", Utilization: 0.42, Status: "allowed", ResetAt: now.Add(48 * time.Hour)},
			},
		},
		{
			Provider: "openrouter", Credential: "k", Upstream: "openrouter", Metered: true,
			ObservedAt: now, PolledAt: now, Balance: f64(12.34), UsageToday: f64(1.2), UsageMonth: f64(9.5),
			Windows: []quota.Window{{Name: "daily", Utilization: 0.25, Limit: 4, Remaining: 3}},
		},
	}
	rep := buildQuotaReport(snaps, now)

	if rep.Headline == nil || rep.Headline.Provider != "claude" || rep.Headline.Window != "7d" {
		t.Fatalf("headline = %+v, want claude 7d (the expired 5h must not count)", rep.Headline)
	}
	if got := rep.Headline.Remaining; got < 0.579 || got > 0.581 {
		t.Errorf("headline remaining = %v, want 0.58", got)
	}
	c := rep.Credentials[0]
	if c.Kind != "subscription" || !c.Stale {
		t.Errorf("claude kind/stale = %q/%v, want subscription/true", c.Kind, c.Stale)
	}
	if w := c.Windows[0]; !w.Expired || w.Used != nil || w.Remaining != nil {
		t.Errorf("expired window = %+v, want expired with null used/remaining", w)
	}
	or := rep.Credentials[1]
	if or.Kind != "metered" || or.Stale || or.BalanceUSD == nil || *or.BalanceUSD != 12.34 {
		t.Errorf("openrouter = %+v, want metered, not stale, balance 12.34", or)
	}
	if or.UsageMonthUSD == nil || *or.UsageMonthUSD != 9.5 {
		t.Errorf("usage_month_usd = %v, want 9.5", or.UsageMonthUSD)
	}
	if w := or.Windows[0]; w.RemainingUSD == nil || *w.RemainingUSD != 3 {
		t.Errorf("openrouter window = %+v, want remaining_usd 3", w)
	}
}

// TestQuotaHandlerJSON proves the handler serves the report as JSON, and
// that an empty tracker yields an empty list with a null headline.
func TestQuotaHandlerJSON(t *testing.T) {
	h := NewStatsHandler(nil, logging.NewStdoutLogger("error"))
	h.SetQuota(fixedQuota(nil))
	resp := httptest.NewRecorder()
	h.QuotaHandler(resp, httptest.NewRequest(http.MethodGet, "/admin/quota", nil))
	if resp.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (the quota endpoint does not need the event store)", resp.Code)
	}
	var got map[string]json.RawMessage
	if err := json.Unmarshal(resp.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if string(got["headline"]) != "null" || string(got["credentials"]) != "[]" {
		t.Errorf("body = %s, want null headline and [] credentials", resp.Body.String())
	}
}

func TestQuotaHandlerUnwiredReturns503(t *testing.T) {
	h := NewStatsHandler(nil, logging.NewStdoutLogger("error"))
	resp := httptest.NewRecorder()
	h.QuotaHandler(resp, httptest.NewRequest(http.MethodGet, "/admin/quota", nil))
	if resp.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503 with no tracker", resp.Code)
	}
}

// Arbiter's own caps (#14) are a separate list: a full budget must not take
// over the headline, which clients read as the upstream's quota.
func TestQuotaHandlerReportsCaps(t *testing.T) {
	h := NewStatsHandler(nil, logging.NewStdoutLogger("error"))
	h.SetQuota(fixedQuota(nil))
	body := func() string {
		rec := httptest.NewRecorder()
		h.QuotaHandler(rec, httptest.NewRequest("GET", "/admin/quota", nil))
		return rec.Body.String()
	}
	if got := body(); !strings.Contains(strings.ReplaceAll(got, " ", ""), `"caps":[]`) {
		t.Errorf("no caps should be an empty list: %s", got)
	}
	h.SetCaps(func() []pipeline.CapMeter {
		return []pipeline.CapMeter{
			{Kind: "budget", Period: "month", Used: 5, Limit: 5, ResetsAt: time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)},
			{Provider: "or", Kind: "requests", Period: "minute", Models: []string{"*:free"}, Used: 1, Limit: 20},
		}
	})
	var rep QuotaReport
	if err := json.Unmarshal([]byte(body()), &rep); err != nil {
		t.Fatal(err)
	}
	if len(rep.Caps) != 2 || !rep.Caps[0].Reached || rep.Caps[0].ResetsAt == nil || rep.Caps[1].Reached || rep.Caps[1].ResetsAt != nil {
		t.Errorf("caps = %+v", rep.Caps)
	}
	if rep.Headline != nil {
		t.Errorf("headline = %+v, want it left to upstream quota", rep.Headline)
	}
}
