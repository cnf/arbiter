package quota

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"
)

var openAINow = time.Date(2026, 12, 9, 14, 30, 0, 0, time.UTC)

// Shapes per OpenAI's API reference (values made up). The second bucket is
// openAINow's day and quotes its amount as a string.
var openAICostsBody = fmt.Sprintf(`{"object":"page","data":[
 {"object":"bucket","start_time":%d,"results":[{"amount":{"value":20.5,"currency":"usd"}},{"amount":{"value":2,"currency":"usd"}}]},
 {"object":"bucket","start_time":%d,"results":[{"amount":{"value":"2.5","currency":"usd"}}]}
],"has_more":false,"next_page":null}`,
	time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC).Unix(),
	time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC).Unix())

const openAILimitBody = `{"object":"organization.spend_limit","threshold_amount":10000,"currency":"USD","interval":"month","enforcement":{"status":"inactive"}}`

func fetchFakeOpenAI(t *testing.T, costs string, limitStatus int, limit string) (Snapshot, error) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer admin" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/v1/organization/costs":
			start := strconv.FormatInt(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC).Unix(), 10)
			if q := r.URL.Query(); q.Get("start_time") != start || q.Get("limit") != "31" {
				t.Errorf("costs query = %q, want the UTC month start and a whole month of buckets", r.URL.RawQuery)
			}
			_, _ = w.Write([]byte(costs))
		case "/v1/organization/spend_limit":
			w.WriteHeader(limitStatus)
			_, _ = w.Write([]byte(limit))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	snaps, err := fetchOpenAI(context.Background(), srv.Client(), srv.URL+"/v1/", "admin", "openai", openAINow)
	if err != nil {
		return Snapshot{}, err
	}
	if len(snaps) != 1 {
		t.Fatalf("got %d snapshots, want 1", len(snaps))
	}
	return snaps[0], nil
}

func TestFetchOpenAISpendAndLimit(t *testing.T) {
	s, err := fetchFakeOpenAI(t, openAICostsBody, http.StatusOK, openAILimitBody)
	if err != nil {
		t.Fatalf("fetch: %v", err)
	}
	if !s.Metered || s.Provider != "openai" || s.Upstream != "openai" || s.Err != "" || s.Balance != nil {
		t.Errorf("snapshot = %+v, want metered, no error and no balance", s)
	}
	if s.UsageMonth == nil || *s.UsageMonth != 25 {
		t.Errorf("UsageMonth = %v, want 25", s.UsageMonth)
	}
	if s.UsageToday == nil || *s.UsageToday != 2.5 {
		t.Errorf("UsageToday = %v, want 2.5", s.UsageToday)
	}
	if len(s.Windows) != 1 {
		t.Fatalf("windows = %+v, want the monthly limit", s.Windows)
	}
	w := s.Windows[0]
	if w.Name != "monthly" || w.Limit != 100 || w.Remaining != 75 || math.Abs(w.Utilization-0.25) > 1e-9 || w.Status != "" {
		t.Errorf("window = %+v, want monthly, $75 of $100 left", w)
	}
	if want := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC); !w.ResetAt.Equal(want) {
		t.Errorf("ResetAt = %v, want %v", w.ResetAt, want)
	}
}

func TestFetchOpenAIEnforcedLimit(t *testing.T) {
	s, err := fetchFakeOpenAI(t, openAICostsBody, http.StatusOK,
		`{"threshold_amount":2000,"currency":"USD","interval":"month","enforcement":{"status":"enforcing"}}`)
	if err != nil {
		t.Fatalf("fetch: %v", err)
	}
	if len(s.Windows) != 1 || s.Windows[0].Status != "rejected" || s.Windows[0].Remaining != 0 {
		t.Errorf("windows = %+v, want a rejected window with nothing left", s.Windows)
	}
}

// Neither a missing nor an unreadable limit costs us the spend figures; only
// the unreadable one is a failure.
func TestFetchOpenAIWithoutLimitKeepsSpend(t *testing.T) {
	for status, wantErr := range map[int]bool{http.StatusNotFound: false, http.StatusForbidden: true} {
		s, err := fetchFakeOpenAI(t, openAICostsBody, status, `{}`)
		if err != nil {
			t.Fatalf("HTTP %d: fetch: %v", status, err)
		}
		if s.UsageMonth == nil || len(s.Windows) != 0 || (s.Err != "") != wantErr {
			t.Errorf("HTTP %d: snapshot = %+v, want spend, no window, error=%v", status, s, wantErr)
		}
	}
}

// No bucket for today means "not reported", not "$0".
func TestFetchOpenAITodayUnreported(t *testing.T) {
	s, err := fetchFakeOpenAI(t, `{"data":[],"has_more":false}`, http.StatusOK, openAILimitBody)
	if err != nil {
		t.Fatalf("fetch: %v", err)
	}
	if s.UsageToday != nil {
		t.Errorf("UsageToday = %v, want nil", *s.UsageToday)
	}
}

// Costs that cannot be totalled correctly fail rather than understate.
func TestFetchOpenAIRejectsUnusableCosts(t *testing.T) {
	for name, body := range map[string]string{
		"more pages":     `{"data":[],"has_more":true}`,
		"other currency": `{"data":[{"results":[{"amount":{"value":1,"currency":"eur"}}]}]}`,
		"no amount":      `{"data":[{"results":[{"amount":{"currency":"usd"}}]}]}`,
	} {
		if _, err := fetchFakeOpenAI(t, body, http.StatusOK, openAILimitBody); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
}

func TestTrackerPollsOpenAI(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer admin" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.URL.Path == "/organization/costs" {
			_, _ = w.Write([]byte(openAICostsBody))
			return
		}
		_, _ = w.Write([]byte(openAILimitBody))
	}))
	defer srv.Close()
	tr := NewTracker(nil)
	defer tr.Stop()
	tr.Configure([]Source{{Provider: "openai", Kind: SourceOpenAI, URL: srv.URL, ManagementKey: "admin", PollEvery: time.Hour}})
	waitFor(t, func() bool { s := tr.Snapshots(); return len(s) == 1 && s[0].UsageMonth != nil })
}
