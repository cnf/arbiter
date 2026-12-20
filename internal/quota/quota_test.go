package quota

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// cpaListing is the shape a real CLIProxyAPI v8 credentials listing returned
// (keys and tokens left out; values from an observed response).
const cpaListing = `{"observed_at":"2026-12-08T13:20:20Z","files":[
 {"name":"claude-main.json","provider":"claude","status":"active",
  "quota":{"observed_at":"2026-12-08T14:20:16.004500252+01:00","signals":{
   "Anthropic-Ratelimit-Unified-5h-Reset":"1796737200",
   "Anthropic-Ratelimit-Unified-5h-Status":"allowed_warning",
   "Anthropic-Ratelimit-Unified-5h-Surpassed-Threshold":"0.9",
   "Anthropic-Ratelimit-Unified-5h-Utilization":"0.95",
   "Anthropic-Ratelimit-Unified-7d-Reset":"1797224400",
   "Anthropic-Ratelimit-Unified-7d-Status":"allowed",
   "Anthropic-Ratelimit-Unified-7d-Utilization":"0.15",
   "Anthropic-Ratelimit-Unified-Representative-Claim":"five_hour",
   "Anthropic-Ratelimit-Unified-Status":"allowed_warning"}}},
 {"name":"codex.json","provider":"codex","quota":{"signals":{"X-Codex-Primary-Used-Percent":"2"}}},
 {"name":"claude-idle.json","provider":"claude","quota":{"signals":{}}}
]}`

func fakeCPA(t *testing.T, key string, hits *atomic.Int32) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hits != nil {
			hits.Add(1)
		}
		if r.Method != http.MethodGet || r.URL.Path != "/v8/management/credentials" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("X-Management-Key") != key {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(cpaListing))
	}))
}

func TestFetchCLIProxyAPIReadsClaudeWindows(t *testing.T) {
	srv := fakeCPA(t, "k", nil)
	defer srv.Close()

	snaps, err := FetchCLIProxyAPI(context.Background(), srv.Client(), srv.URL+"/", "k", "claude")
	if err != nil {
		t.Fatalf("fetch: %v", err)
	}
	if len(snaps) != 1 {
		t.Fatalf("got %d snapshots, want 1 (codex and the credential without signals skipped)", len(snaps))
	}
	s := snaps[0]
	if s.Provider != "claude" || s.Credential != "claude-main.json" || s.Upstream != "claude" || s.Limiting != "5h" {
		t.Errorf("snapshot = provider %q credential %q limiting %q", s.Provider, s.Credential, s.Limiting)
	}
	if s.ObservedAt.IsZero() {
		t.Error("observed_at not read")
	}
	if len(s.Windows) != 2 || s.Windows[0].Name != "5h" || s.Windows[1].Name != "7d" {
		t.Fatalf("windows = %+v, want 5h then 7d", s.Windows)
	}
	w5 := s.Windows[0]
	if w5.Utilization != 0.95 || w5.Status != "allowed_warning" || w5.ResetAt.Unix() != 1796737200 {
		t.Errorf("5h window = %+v", w5)
	}
	if s.Windows[1].Utilization != 0.15 {
		t.Errorf("7d utilization = %v, want 0.15", s.Windows[1].Utilization)
	}
}

func TestFetchCLIProxyAPIRejectsBadKey(t *testing.T) {
	srv := fakeCPA(t, "k", nil)
	defer srv.Close()
	if _, err := FetchCLIProxyAPI(context.Background(), srv.Client(), srv.URL, "wrong", "claude"); err == nil {
		t.Fatal("want an error for HTTP 401")
	}
}

// A reachable CPA that reports no signals (e.g. restarted and nothing has
// re-seeded its in-memory snapshot) still shows the provider as tracked, so a
// configured-but-idle source is not indistinguishable from no source at all.
func TestTrackerEmitsPlaceholderWithoutSignals(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"files":[{"name":"claude-main.json","provider":"claude","quota":{"signals":{}}}]}`))
	}))
	defer srv.Close()

	tr := NewTracker(nil)
	defer tr.Stop()
	tr.Configure([]Source{{Provider: "claude", URL: srv.URL, ManagementKey: "k", PollEvery: time.Hour}})

	waitFor(t, func() bool { return len(tr.Snapshots()) == 1 })
	s := tr.Snapshots()[0]
	if s.Provider != "claude" || s.Upstream != "claude" || s.Credential != "" {
		t.Errorf("placeholder snapshot = %+v, want provider claude with no credential", s)
	}
	if len(s.Windows) != 0 || s.Err != "" {
		t.Errorf("placeholder should carry no windows and no error: %+v", s)
	}
}

// The tracker polls at once on Configure, keeps the last good values (marked)
// when a poll fails, and drops a provider that is no longer configured.
func TestTrackerPollsKeepsLastGoodAndReconfigures(t *testing.T) {
	var hits atomic.Int32
	srv := fakeCPA(t, "k", &hits)
	defer srv.Close()

	var failures atomic.Int32
	tr := NewTracker(func(string, error) { failures.Add(1) })
	defer tr.Stop()
	tr.Configure([]Source{{Provider: "claude", URL: srv.URL, ManagementKey: "k", PollEvery: time.Hour}})
	waitFor(t, func() bool { return len(tr.Snapshots()) == 1 && len(tr.Snapshots()[0].Windows) == 2 })
	if got := tr.Snapshots()[0]; got.PolledAt.IsZero() || got.Err != "" {
		t.Errorf("after a good poll: %+v", got)
	}

	// Same provider, now with a wrong key: the 5h/7d values survive, flagged.
	tr.Configure([]Source{{Provider: "claude", URL: srv.URL, ManagementKey: "wrong", PollEvery: time.Hour}})
	waitFor(t, func() bool { s := tr.Snapshots(); return len(s) == 1 && s[0].Err != "" })
	if s := tr.Snapshots()[0]; len(s.Windows) != 2 {
		t.Errorf("a failed poll discarded the last good windows: %+v", s)
	}
	if failures.Load() == 0 {
		t.Error("the failed poll was not reported")
	}

	tr.Configure(nil)
	if n := len(tr.Snapshots()); n != 0 {
		t.Errorf("%d snapshots left after unconfiguring", n)
	}
}

func TestWindowExpired(t *testing.T) {
	reset := time.Unix(1796737200, 0)
	w := Window{ResetAt: reset}
	if w.Expired(reset.Add(-time.Minute)) || !w.Expired(reset.Add(time.Minute)) {
		t.Error("Expired should flip at the reset time")
	}
	if (Window{}).Expired(reset) {
		t.Error("a window with no reset time never expires")
	}
}

// The sample recorder (#133) is told each successful poll's snapshots, with
// PolledAt filled, and is NOT told a failed poll (there is nothing new to
// record, and the kept values are the previous ones, already sampled).
func TestTrackerRecordsSuccessfulPollsOnly(t *testing.T) {
	srv := fakeCPA(t, "k", nil)
	defer srv.Close()

	var mu sync.Mutex
	var got [][]Snapshot
	tr := NewTracker(nil)
	defer tr.Stop()
	tr.SetSampleRecorder(func(snaps []Snapshot) {
		mu.Lock()
		defer mu.Unlock()
		got = append(got, snaps)
	})
	tr.Configure([]Source{{Provider: "claude", URL: srv.URL, ManagementKey: "k", PollEvery: time.Hour}})
	waitFor(t, func() bool { mu.Lock(); defer mu.Unlock(); return len(got) == 1 })

	mu.Lock()
	first := got[0]
	mu.Unlock()
	if len(first) != 1 || first[0].Provider != "claude" || len(first[0].Windows) != 2 {
		t.Fatalf("recorder got %+v, want the one claude snapshot with two windows", first)
	}
	if first[0].PolledAt.IsZero() {
		t.Error("recorded snapshot has no PolledAt")
	}

	// A failing poll must not record: the kept snapshots are the last good
	// ones, which were already recorded when they arrived.
	tr.Configure([]Source{{Provider: "claude", URL: srv.URL, ManagementKey: "wrong", PollEvery: time.Hour}})
	waitFor(t, func() bool { s := tr.Snapshots(); return len(s) == 1 && s[0].Err != "" })
	mu.Lock()
	n := len(got)
	mu.Unlock()
	if n != 1 {
		t.Errorf("recorder called %d times, want 1 (a failed poll records nothing)", n)
	}
}

// #90 phase 3: WindowUtilization is what a policy rule's quota guard reads.
// The fullest credential is the binding one; no reading or a window past its
// reset is ok=false ("no evidence", which routing must read as no reason to
// block). An aged reading still counts — only traffic moves utilisation, and
// traffic refreshes ObservedAt.
func TestTrackerWindowUtilization(t *testing.T) {
	now := time.Now()
	fresh, stale := now.Add(-time.Minute), now.Add(-2*time.Hour)
	tr := NewTracker(nil)
	tr.snapshots = map[string][]Snapshot{
		"claude": {
			{Provider: "claude", Credential: "a", ObservedAt: fresh,
				Windows: []Window{{Name: "5h", Utilization: 0.40, ResetAt: now.Add(time.Hour)}}},
			// The fuller credential is the one that binds.
			{Provider: "claude", Credential: "b", ObservedAt: fresh,
				Windows: []Window{{Name: "5h", Utilization: 0.70, ResetAt: now.Add(time.Hour)}}},
			// An aged reading still counts: utilisation only moves when a
			// request goes through the credential, which refreshes ObservedAt.
			// So this is the last word on the window, and the fullest one.
			{Provider: "claude", Credential: "c", ObservedAt: stale,
				Windows: []Window{{Name: "5h", Utilization: 0.99, ResetAt: now.Add(time.Hour)}}},
			// A window that has already reset describes a period that is over.
			{Provider: "claude", Credential: "d", ObservedAt: fresh,
				Windows: []Window{{Name: "7d", Utilization: 0.95, ResetAt: now.Add(-time.Minute)}}},
		},
		"openrouter": {
			// Metered credit is not a subscription window.
			{Provider: "openrouter", Credential: "k", Metered: true, ObservedAt: fresh,
				Windows: []Window{{Name: "5h", Utilization: 0.99}}},
		},
	}
	if u, ok := tr.WindowUtilization("claude", "5h"); !ok || u != 0.99 {
		t.Errorf("claude 5h = (%v, %v), want (0.99, true): the fullest credential, aged or not", u, ok)
	}
	if _, ok := tr.WindowUtilization("claude", "7d"); ok {
		t.Error("a window past its reset must read as unknown")
	}
	if _, ok := tr.WindowUtilization("claude", "1d"); ok {
		t.Error("a window nobody reports must read as unknown")
	}
	if _, ok := tr.WindowUtilization("openrouter", "5h"); ok {
		t.Error("metered credit must not answer as a subscription window")
	}
	if _, ok := tr.WindowUtilization("nobody", "5h"); ok {
		t.Error("an unknown provider must read as unknown")
	}
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("condition not reached in time")
}
