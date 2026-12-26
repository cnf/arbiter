package store

import (
	"context"
	"testing"
	"time"

	"github.com/cnf/arbiter/pkg/types"
)

func dailyEvent(ts time.Time, kind, billing string, status int, ttft int64, cost float64) Event {
	return Event{TraceID: "t", Ts: ts, Format: "openai", Provider: "p", Model: "m", RoutingRationale: "r",
		Kind: kind, Billing: billing, StatusCode: status, LatencyMs: 10, TTFTMs: ttft, Stream: true,
		Usage: types.Usage{InputTokens: 100, OutputTokens: 10, CacheRead: 300, CostUSD: cost}}
}

// Days follow the caller's time zone, not the UTC date the rows are stored
// with, and the 25-hour day at the end of summer time is one day.
func TestDailyUsesTheGivenDayBounds(t *testing.T) {
	loc, err := time.LoadLocation("Europe/Brussels")
	if err != nil {
		t.Skip("no time zone database")
	}
	at := func(d, h, m, ns int) time.Time { return time.Date(2026, 10, d, h, m, 0, ns, loc).UTC() }
	r := openSeeded(t,
		dailyEvent(at(24, 23, 59, 5), "client", "", 200, 100, 1),
		dailyEvent(at(25, 0, 0, 500), "client", "", 200, 200, 1), // still the 24th in UTC
		dailyEvent(at(25, 23, 30, 0), "client", "", 200, 400, 1), // the 25th hour
		dailyEvent(at(26, 0, 0, 0), "client", "", 200, 900, 1),
	)
	var days []Window
	for d := 24; d <= 27; d++ {
		days = append(days, Window{Since: time.Date(2026, 10, d, 0, 0, 0, 0, loc), Until: time.Date(2026, 10, d+1, 0, 0, 0, 0, loc)})
	}
	got, err := r.Daily(context.Background(), days)
	if err != nil {
		t.Fatal(err)
	}
	for i, want := range []struct{ requests, ttft int64 }{{1, 100}, {2, 300}, {1, 900}, {0, 0}} {
		if d := got[i]; d.Requests != want.requests || d.MedianTTFTMs != want.ttft {
			t.Errorf("day %d: %d requests, ttft %d; want %d, %d", 24+i, d.Requests, d.MedianTTFTMs, want.requests, want.ttft)
		}
	}
}

// Classifier calls count towards spend and nothing else; a client hang-up is
// not an error; subscription traffic is virtual spend.
func TestDailyCountsSpendForEveryKind(t *testing.T) {
	day := time.Date(2026, 9, 20, 0, 0, 0, 0, time.UTC)
	r := openSeeded(t,
		dailyEvent(day.Add(time.Hour), "client", "metered", 200, 0, 1),
		dailyEvent(day.Add(2*time.Hour), "client", "subscription", 200, 0, 5),
		dailyEvent(day.Add(3*time.Hour), "client", "metered", 500, 0, 0),
		dailyEvent(day.Add(4*time.Hour), "client", "metered", 499, 0, 0),
		dailyEvent(day.Add(5*time.Hour), "classifier", "metered", 200, 70, 0.25),
	)
	got, err := r.Daily(context.Background(), []Window{{Since: day, Until: day.AddDate(0, 0, 1)}})
	if err != nil {
		t.Fatal(err)
	}
	d := got[0]
	if d.Requests != 4 || d.Errors != 1 || d.InputTokens != 400 || d.TTFTSamples != 0 {
		t.Errorf("client figures: %+v", d)
	}
	if d.SpendUSD != 6.25 || d.RealSpendUSD != 1.25 || d.VirtualSpendUSD() != 5 {
		t.Errorf("spend %v, paid %v; want 6.25, 1.25", d.SpendUSD, d.RealSpendUSD)
	}
	models, err := r.DailyModels(context.Background(), []Window{{Since: day, Until: day.AddDate(0, 0, 1)}})
	if err != nil {
		t.Fatal(err)
	}
	var sum ModelTotals
	for _, m := range models[0] {
		sum.Add(m)
	}
	if want := (ModelTotals{Requests: d.Requests, Tokens: d.Tokens, InputTokens: d.InputTokens,
		CacheReadTokens: d.CacheReadTokens, CostUSD: d.SpendUSD, RealCostUSD: d.RealSpendUSD}); sum != want {
		t.Errorf("models add up to %+v, the day is %+v", sum, want)
	}
	if c := models[0][ClassifierModel]; c != (ModelTotals{CostUSD: 0.25, RealCostUSD: 0.25}) {
		t.Errorf("classifiers = %+v", c)
	}
	if d.CacheHitRate() != 0.75 {
		t.Errorf("cache hit = %v, want 0.75", d.CacheHitRate())
	}
}

func TestFirstRecorded(t *testing.T) {
	if _, ok, err := openSeeded(t).FirstRecorded(context.Background()); ok || err != nil {
		t.Errorf("empty store: ok=%v err=%v", ok, err)
	}
	ts := time.Date(2026, 9, 20, 1, 2, 3, 456, time.UTC)
	r := openSeeded(t, dailyEvent(ts.Add(time.Hour), "client", "", 200, 0, 0), dailyEvent(ts, "client", "", 200, 0, 0))
	got, ok, err := r.FirstRecorded(context.Background())
	if err != nil || !ok || !got.Truncate(time.Second).Equal(ts.Truncate(time.Second)) {
		t.Errorf("got %v ok=%v err=%v, want %v", got, ok, err, ts)
	}
}

// OpenAI-style upstreams report cached tokens inside the input, Anthropic apart
// from it. Both must count each token once.
func TestDailyCountsCachedTokensOnce(t *testing.T) {
	day := time.Date(2026, 9, 20, 0, 0, 0, 0, time.UTC)
	inside, apart := dailyEvent(day, "client", "", 200, 0, 1), dailyEvent(day, "client", "", 200, 0, 1)
	inside.Usage = types.Usage{InputTokens: 1000, OutputTokens: 10, CacheRead: 600, CacheWrite: 100, CostUSD: 1}
	apart.Usage = types.Usage{InputTokens: 300, OutputTokens: 10, CacheRead: 600, CacheWrite: 100, CostUSD: 1}
	for name, ev := range map[string]Event{"inside": inside, "apart": apart} {
		r := openSeeded(t, ev)
		w := Window{Since: day, Until: day.AddDate(0, 0, 1)}
		days, err := r.Daily(context.Background(), []Window{w})
		if err != nil {
			t.Fatal(err)
		}
		models, err := r.DailyModels(context.Background(), []Window{w})
		if err != nil {
			t.Fatal(err)
		}
		routes, err := r.RoutesOn(context.Background(), w)
		if err != nil || len(routes) != 1 {
			t.Fatalf("%s: %d routes, %v", name, len(routes), err)
		}
		want := ModelTotals{Requests: 1, Tokens: 1010, InputTokens: 300, CacheReadTokens: 600, CostUSD: 1, RealCostUSD: 1}
		if d := days[0]; d.Tokens != 1010 || d.InputTokens != 300 {
			t.Errorf("%s: day has %d tokens, %d input", name, d.Tokens, d.InputTokens)
		}
		if models[0]["m"] != want || routes[0].ModelTotals != want {
			t.Errorf("%s: model %+v, route %+v", name, models[0]["m"], routes[0].ModelTotals)
		}
	}
}

// The Stats page and the other pages must say the same about the same traffic:
// they come from separate queries.
func TestDailyAgreesWithOtherPages(t *testing.T) {
	day := time.Date(2026, 9, 20, 0, 0, 0, 0, time.UTC)
	inside, apart := dailyEvent(day, "client", "", 200, 0, 1), dailyEvent(day, "client", "", 500, 0, 2)
	inside.Usage.InputTokens, inside.Usage.CacheRead = 1000, 600
	apart.Usage.InputTokens, apart.Usage.CacheRead = 300, 900
	r := openSeeded(t, inside, apart)
	ctx, w := context.Background(), Window{Since: day, Until: day.AddDate(0, 0, 1)}
	days, err := r.Daily(ctx, []Window{w})
	if err != nil {
		t.Fatal(err)
	}
	overview, err := r.SummarizeWindow(ctx, w)
	if err != nil {
		t.Fatal(err)
	}
	models, err := r.ModelUsage(ctx, w)
	if err != nil || len(models) != 1 {
		t.Fatalf("%d models, %v", len(models), err)
	}
	for page, m := range map[string]Measures{"overview": overview.Measures, "models": models[0].Measures()} {
		d := days[0]
		if m.Tokens != d.Tokens || m.InputTokens != d.InputTokens || m.Errors != d.Errors || m.CacheHitRate() != d.CacheHitRate() {
			t.Errorf("%s: %+v, stats: %+v", page, m, d.Measures)
		}
	}
}
