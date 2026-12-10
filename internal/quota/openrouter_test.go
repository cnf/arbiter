package quota

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// Shapes per https://openrouter.ai/docs/api_reference/limits (values made up).
const orKeyBody = `{"data":{"label":"sk-or-v1-abc...xyz","limit":20,"limit_remaining":5,"limit_reset":"daily","include_byok_in_limit":false,"usage":131.5,"usage_daily":15,"usage_weekly":40,"usage_monthly":120,"is_free_tier":false}}`
const orCreditsBody = `{"data":{"total_credits":150,"total_usage":131.5}}`

func fakeOpenRouter(t *testing.T, creditsStatus int) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/v1/key" && r.Header.Get("Authorization") == "Bearer inference-key":
			_, _ = w.Write([]byte(orKeyBody))
		case r.URL.Path == "/api/v1/credits" && r.Header.Get("Authorization") == "Bearer inference-key":
			w.WriteHeader(creditsStatus)
			if creditsStatus == http.StatusOK {
				_, _ = w.Write([]byte(orCreditsBody))
			}
		default:
			w.WriteHeader(http.StatusUnauthorized)
		}
	}))
}

func TestFetchOpenRouterKeyAndCredits(t *testing.T) {
	srv := fakeOpenRouter(t, http.StatusOK)
	defer srv.Close()
	snaps, err := FetchOpenRouter(context.Background(), srv.Client(), srv.URL+"/api/v1/", "inference-key", "openrouter")
	if err != nil {
		t.Fatalf("fetch: %v", err)
	}
	if len(snaps) != 1 {
		t.Fatalf("got %d snapshots, want 1", len(snaps))
	}
	s := snaps[0]
	if !s.Metered || s.Upstream != "openrouter" || s.Provider != "openrouter" || s.Err != "" {
		t.Errorf("snapshot = %+v", s)
	}
	if len(s.Windows) != 1 {
		t.Fatalf("windows = %+v, want the daily key limit", s.Windows)
	}
	w := s.Windows[0]
	if w.Name != "daily" || w.Limit != 20 || w.Remaining != 5 || w.Utilization != 0.75 {
		t.Errorf("window = %+v, want daily 75%% used ($5 of $20 left)", w)
	}
	if w.ResetAt.IsZero() || w.ResetAt.Hour() != 0 || w.ResetAt.Location() != time.UTC {
		t.Errorf("ResetAt = %v, want the next UTC midnight", w.ResetAt)
	}
	if s.Balance == nil || *s.Balance != 18.5 {
		t.Errorf("Balance = %v, want 18.5", s.Balance)
	}
	if s.UsageToday == nil || *s.UsageToday != 15 {
		t.Errorf("UsageToday = %v, want 15", s.UsageToday)
	}
}

// /credits refusing (e.g. OpenRouter starts enforcing its documented
// management-key-only rule) keeps the key limit.
func TestFetchOpenRouterCreditsFailureKeepsKeyLimit(t *testing.T) {
	srv := fakeOpenRouter(t, http.StatusForbidden)
	defer srv.Close()
	snaps, err := FetchOpenRouter(context.Background(), srv.Client(), srv.URL+"/api/v1", "inference-key", "openrouter")
	if err != nil {
		t.Fatalf("fetch: %v", err)
	}
	s := snaps[0]
	if len(s.Windows) != 1 || s.Balance != nil || s.Err == "" {
		t.Errorf("snapshot = %+v, want the window, no balance, and the credits error", s)
	}
}

// /credits is read with the inference key, which OpenRouter accepts in
// practice despite documenting it as management-key only.
func TestFetchOpenRouterCreditsWithInferenceKey(t *testing.T) {
	var creditsAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/credits" {
			creditsAuth = r.Header.Get("Authorization")
			_, _ = w.Write([]byte(orCreditsBody))
			return
		}
		_, _ = w.Write([]byte(orKeyBody))
	}))
	defer srv.Close()
	snaps, err := FetchOpenRouter(context.Background(), srv.Client(), srv.URL, "inference-key", "openrouter")
	if err != nil {
		t.Fatalf("fetch: %v", err)
	}
	if creditsAuth != "Bearer inference-key" {
		t.Errorf("/credits auth = %q, want the inference key", creditsAuth)
	}
	if snaps[0].Balance == nil || *snaps[0].Balance != 18.5 || snaps[0].Err != "" {
		t.Errorf("snapshot = %+v, want balance 18.5 and no error", snaps[0])
	}
}

func TestFetchOpenRouterBadKeyFails(t *testing.T) {
	srv := fakeOpenRouter(t, http.StatusOK)
	defer srv.Close()
	if _, err := FetchOpenRouter(context.Background(), srv.Client(), srv.URL+"/api/v1", "wrong", "openrouter"); err == nil {
		t.Fatal("want an error for a rejected key")
	}
}

// A key with no limit has no window; the snapshot still carries usage.
func TestFetchOpenRouterUnlimitedKey(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"data":{"label":"k","limit":null,"limit_remaining":null,"limit_reset":null,"usage_daily":2.5}}`))
	}))
	defer srv.Close()
	snaps, err := FetchOpenRouter(context.Background(), srv.Client(), srv.URL, "k", "openrouter")
	if err != nil {
		t.Fatalf("fetch: %v", err)
	}
	if len(snaps[0].Windows) != 0 || snaps[0].UsageToday == nil {
		t.Errorf("snapshot = %+v, want no window and today's usage", snaps[0])
	}
}

func TestNextLimitReset(t *testing.T) {
	// Wednesday 2026-12-09 14:30 UTC.
	now := time.Date(2026, 12, 9, 14, 30, 0, 0, time.UTC)
	for reset, want := range map[string]time.Time{
		"daily":   time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC),
		"weekly":  time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC), // Monday
		"monthly": time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC),
		"":        {},
	} {
		if got := nextLimitReset(reset, now); !got.Equal(want) {
			t.Errorf("%q: got %v, want %v", reset, got, want)
		}
	}
	// On a Monday the weekly reset is the next Monday, not today.
	mon := time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)
	if got := nextLimitReset("weekly", mon); !got.Equal(time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("weekly from Monday: got %v", got)
	}
}
