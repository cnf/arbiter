package quota

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// Shape per https://opencode.ai/docs/go.
const goUsageBody = `{"usage":{
 "rolling":{"status":"ok","percent":30,"resetsAt":"2099-11-21T15:00:00.000Z"},
 "weekly":{"status":"rate-limited","percent":100,"resetsAt":"2099-11-23T00:00:00.000Z"},
 "monthly":{"status":"ok","percent":50,"resetsAt":"2099-12-01T00:00:00.000Z"}}}`

func fakeOpenCode(t *testing.T, path, body string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != path || r.Header.Get("Authorization") != "Bearer k" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestFetchOpenCodeGoWindows(t *testing.T) {
	srv := fakeOpenCode(t, "/inference/go/v1/usage", goUsageBody)
	snaps, err := FetchOpenCodeGo(context.Background(), srv.Client(), srv.URL, "k", "go")
	if err != nil {
		t.Fatalf("fetch: %v", err)
	}
	if len(snaps) != 1 || snaps[0].Metered || !snaps[0].Live || snaps[0].Provider != "go" {
		t.Fatalf("snapshots = %+v, want one live subscription", snaps)
	}
	want := []Window{
		{Name: "5h", Utilization: 0.3, ResetAt: time.Date(2099, 11, 21, 15, 0, 0, 0, time.UTC)},
		{Name: "weekly", Utilization: 1, Status: "rejected", ResetAt: time.Date(2099, 11, 23, 0, 0, 0, 0, time.UTC)},
		{Name: "monthly", Utilization: 0.5, ResetAt: time.Date(2099, 12, 1, 0, 0, 0, 0, time.UTC)},
	}
	if len(snaps[0].Windows) != len(want) {
		t.Fatalf("windows = %+v, want %+v", snaps[0].Windows, want)
	}
	for i, w := range want {
		if snaps[0].Windows[i] != w {
			t.Errorf("window %d = %+v, want %+v", i, snaps[0].Windows[i], w)
		}
	}
}

// A window with no reset would never expire under a routing guard, and one
// with no percent must not read as empty.
func TestFetchOpenCodeGoRejectsIncompleteWindows(t *testing.T) {
	for name, body := range map[string]string{
		"no windows": `{}`,
		"no reset":   `{"usage":{"rolling":{"percent":100},"weekly":{"percent":1},"monthly":{"percent":1}}}`,
		"no percent": `{"usage":{"rolling":{"resetsAt":"2099-01-01T00:00:00Z"}}}`,
	} {
		srv := fakeOpenCode(t, "/inference/go/v1/usage", body)
		if _, err := FetchOpenCodeGo(context.Background(), srv.Client(), srv.URL, "k", "go"); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
}

func TestFetchOpenCodeZenBalance(t *testing.T) {
	const path = "/console/api/billing/status"
	srv := fakeOpenCode(t, path, `{"balanceMicroCents":"4250000000","availableMicroCents":"4250000000","creditLimitMicroCents":null}`)
	snaps, err := FetchOpenCodeZen(context.Background(), srv.Client(), srv.URL, "k", "zen")
	if err != nil {
		t.Fatalf("fetch: %v", err)
	}
	if len(snaps) != 1 || !snaps[0].Metered || snaps[0].Balance == nil || *snaps[0].Balance != 42.5 {
		t.Errorf("snapshots = %+v, want a metered $42.50 balance", snaps)
	}
	if _, err := FetchOpenCodeZen(context.Background(), srv.Client(), srv.URL, "models-only", "zen"); err == nil {
		t.Error("want an error for a key without billing access")
	}
	srv = fakeOpenCode(t, path, `{}`)
	if _, err := FetchOpenCodeZen(context.Background(), srv.Client(), srv.URL, "k", "zen"); err == nil {
		t.Error("a missing balance must be an error, not $0")
	}
}

// Go's windows answer a quota_used_below guard; the balance never does.
func TestTrackerPollsOpenCode(t *testing.T) {
	goSrv := fakeOpenCode(t, "/inference/go/v1/usage", goUsageBody)
	zenSrv := fakeOpenCode(t, "/console/api/billing/status", `{"balanceMicroCents":"100000000"}`)
	tr := NewTracker(nil)
	defer tr.Stop()
	tr.Configure([]Source{
		{Provider: "go", Kind: SourceOpenCodeGo, URL: goSrv.URL, APIKey: "k", PollEvery: time.Hour},
		{Provider: "zen", Kind: SourceOpenCodeZen, URL: zenSrv.URL, ManagementKey: "k", PollEvery: time.Hour},
	})
	waitFor(t, func() bool { return len(tr.Snapshots()) == 2 })
	if u, ok := tr.WindowUtilization("go", "5h"); !ok || u != 0.3 {
		t.Errorf("go 5h = (%v, %v), want (0.3, true)", u, ok)
	}
	if s := tr.Snapshots()[1]; s.Balance == nil || *s.Balance != 1 {
		t.Errorf("zen = %+v, want a $1 balance", s)
	}
}
