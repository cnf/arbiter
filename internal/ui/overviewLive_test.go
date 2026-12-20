package ui

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cnf/arbiter/internal/logging"
	"github.com/cnf/arbiter/internal/quota"
	"github.com/cnf/arbiter/internal/store"
)

// movingQuota is a QuotaSource whose generation a test can bump.
type movingQuota struct {
	snaps []quota.Snapshot
	gen   atomic.Uint64
}

func (m *movingQuota) Snapshots() []quota.Snapshot { return m.snaps }
func (m *movingQuota) Gen() uint64                 { return m.gen.Load() }

// liveMarkers reads the refresh URL and markers the Overview rendered.
func liveMarkers(t *testing.T, page string) (src, req, quota string) {
	t.Helper()
	m := regexp.MustCompile(`data-live-src="([^"]+)" data-live-req="(\d+)" data-live-quota="(\d+)"`).FindStringSubmatch(page)
	if m == nil {
		t.Fatalf("Overview carries no live-refresh markers")
	}
	return strings.ReplaceAll(m[1], "&amp;", "&"), m[2], m[3]
}

// seedStore opens a store at a path a test can write to again later.
func seedStore(t *testing.T, evs ...store.Event) (*Handler, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "test.db")
	record(t, path, evs...)
	r, err := store.OpenReader(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	return New(r, logging.NewStdoutLogger("error")), path
}

func record(t *testing.T, path string, evs ...store.Event) {
	t.Helper()
	w, err := store.NewSQLiteWriter(path, logging.NewStdoutLogger("error"))
	if err != nil {
		t.Fatal(err)
	}
	for _, ev := range evs {
		w.Record(ev)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
}

func decodeLive(t *testing.T, rec interface{ Bytes() []byte }) overviewLiveResponse {
	t.Helper()
	var got overviewLiveResponse
	if err := json.Unmarshal(rec.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	return got
}

// #113: the KPI strip follows new requests without a reload, and an idle
// instance answers the poll with a bodiless 204.
func TestOverviewLiveRefreshesKPIsOnNewRequests(t *testing.T) {
	now := time.Now().UTC()
	h, path := seedStore(t, flowEventFor(now.Add(-time.Hour), "coding", "claude", "sonnet-5", 100, 10, 0, 1.0, 200))

	page := serve(t, h, "GET", "/admin/ui/overview?since=24h", false).Body.String()
	src, req, q := liveMarkers(t, page)
	poll := src + "&req=" + req + "&quota=" + q

	rec := serve(t, h, "GET", poll, false)
	if rec.Code != http.StatusNoContent || rec.Body.Len() != 0 {
		t.Fatalf("idle poll = %d %q, want a bodiless 204", rec.Code, rec.Body.String())
	}

	record(t, path, flowEventFor(now.Add(-time.Minute), "coding", "claude", "sonnet-5", 100, 10, 0, 2.0, 200))
	rec = serve(t, h, "GET", poll, false)
	if rec.Code != http.StatusOK {
		t.Fatalf("poll after a new request = %d, want 200", rec.Code)
	}
	got := decodeLive(t, rec.Body)
	if got.KPIs == nil || !strings.Contains(*got.KPIs, `<div class="v">2</div>`) {
		t.Errorf("KPI strip should now count 2 requests, got %v", got.KPIs)
	}
	if got.QuotaHTML != nil {
		t.Error("quota card re-sent though the quota did not move")
	}
	if got.NavCost != "$3" {
		t.Errorf("nav cost = %q, want $3 (the 24h window is the nav's own)", got.NavCost)
	}

	// The refreshed strip is the same markup a fresh page renders.
	fresh := serve(t, h, "GET", "/admin/ui/overview?since=24h", false).Body.String()
	if !strings.Contains(fresh, *got.KPIs) {
		t.Error("polled KPI strip differs from the page's own")
	}
}

// Only the quota card is re-sent when only the quota moved, and that costs
// no summary query.
func TestOverviewLiveRefreshesQuotaOnly(t *testing.T) {
	h, _ := seedStore(t, flowEventFor(time.Now().UTC().Add(-time.Hour), "coding", "claude", "sonnet-5", 100, 10, 0, 1.0, 200))
	mq := &movingQuota{snaps: []quota.Snapshot{{Provider: "claude", PolledAt: time.Now()}}}
	h.SetQuota(mq)

	src, req, q := liveMarkers(t, serve(t, h, "GET", "/admin/ui/overview", false).Body.String())
	mq.gen.Add(1)
	rec := serve(t, h, "GET", src+"&req="+req+"&quota="+q, false)
	got := decodeLive(t, rec.Body)
	if got.KPIs != nil {
		t.Error("KPI strip re-sent though no request landed")
	}
	if got.QuotaHTML == nil || !strings.Contains(*got.QuotaHTML, `class="quota-row`) {
		t.Errorf("quota card missing from the refresh: %v", got.QuotaHTML)
	}
}

// A compare view is history; it gets no refresh hook.
func TestOverviewCompareIsNotLive(t *testing.T) {
	h, _ := seedStore(t)
	page := serve(t, h, "GET", "/admin/ui/overview?anchor=2026-09-16T05:00:00Z", false).Body.String()
	if strings.Contains(page, "data-live-src") {
		t.Error("compare mode should not carry the live-refresh hook")
	}
}

func TestOverviewLiveRejectsBadSince(t *testing.T) {
	h, _ := seedStore(t)
	if got := serve(t, h, "GET", "/admin/ui/overview/live?since=7d", false).Code; got != http.StatusBadRequest {
		t.Errorf("bad since = %d, want 400", got)
	}
}
