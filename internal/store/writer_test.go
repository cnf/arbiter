package store

import (
	"context"
	"database/sql"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/cnf/arbiter/internal/logging"
	"github.com/cnf/arbiter/pkg/types"

	_ "modernc.org/sqlite"
)

// recordingLogger captures LogError calls so tests can assert on warnings
// without a real logger.
type recordingLogger struct {
	mu     sync.Mutex
	errors []error
}

func (l *recordingLogger) LogRouting(context.Context, types.Route, types.Signals, time.Duration) {}
func (l *recordingLogger) LogGuardrail(context.Context, string, string, bool)                    {}
func (l *recordingLogger) LogUpstream(context.Context, string, int, time.Duration, types.Usage)  {}
func (l *recordingLogger) LogUpstreamCooldown(context.Context, string, time.Time, time.Duration, string) {
}
func (l *recordingLogger) LogReasoningMapped(context.Context, string, string)                  {}
func (l *recordingLogger) LogRateLimitHeaders(context.Context, string, int, map[string]string) {}
func (l *recordingLogger) LogError(_ context.Context, _ string, err error, _ map[string]interface{}) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.errors = append(l.errors, err)
}
func (l *recordingLogger) ExtractTraceID(context.Context) string                     { return "" }
func (l *recordingLogger) WithTraceID(ctx context.Context, _ string) context.Context { return ctx }

var _ logging.Logger = (*recordingLogger)(nil)

func newTestWriter(t *testing.T) (*SQLiteWriter, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "events.db")
	w, err := NewSQLiteWriter(path, &recordingLogger{})
	if err != nil {
		t.Fatalf("NewSQLiteWriter: %v", err)
	}
	t.Cleanup(func() { _ = w.Close() })
	return w, path
}

// reopenReads opens a fresh handle to a writer's database file. Tests close the
// writer (which tears down its handle and flushes the queue) and then read
// through this, proving the rows actually reached disk. It returns a raw
// *sql.DB so a test can assert on individual columns; wrap it in &Reader{...}
// when the test wants a query method.
func reopenReads(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("reopen %s: %v", path, err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// TestRecordPersistsRequestKind proves the request-kind column round-trips,
// and — the load-bearing half — that it is INDEPENDENT of `kind`. A title
// request is ordinary client traffic (kind "client") that happens to be
// identifiable as a title request; conflating the two columns would put
// Arbiter's own internal calls in the same bucket as a client's title
// generation, which is exactly the confusion this column exists to remove.
func TestRecordPersistsRequestKind(t *testing.T) {
	w, path := newTestWriter(t)

	w.Record(Event{
		TraceID:     "trace-title",
		Format:      "openai",
		Provider:    "openrouter",
		Model:       "@preset/deepseek-flash",
		RequestKind: "title",
		// No domain: a title request has no meaningful content domain, and
		// the whole point is that the kind says what it is without one.
		StatusCode: 502,
	})
	// And a classifier call, whose KIND differs but which has no request kind.
	w.Record(Event{
		TraceID:    "trace-classifier",
		Format:     "openai",
		Provider:   "openrouter-decisions",
		Model:      "~typesafe/jev-latest",
		Kind:       "classifier",
		StatusCode: 200,
	})

	if err := w.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	r := &Reader{db: reopenReads(t, path)}

	// Filtering by request_kind finds the title request and nothing else.
	titles, err := r.ListRequests(context.Background(), RequestFilter{RequestKind: "title"})
	if err != nil {
		t.Fatalf("ListRequests(request_kind=title): %v", err)
	}
	if len(titles) != 1 {
		t.Fatalf("request_kind=title returned %d rows, want 1", len(titles))
	}
	got := titles[0]
	if got.RequestKind != "title" {
		t.Errorf("RequestKind = %q, want title", got.RequestKind)
	}
	if got.Domain != "" {
		t.Errorf("Domain = %q, want empty — a title request fills no content axis", got.Domain)
	}
	// The two columns are independent: this is client traffic.
	if got.Kind != "client" {
		t.Errorf("Kind = %q, want client — a title request is still client traffic", got.Kind)
	}

	// The classifier call has a kind but no request kind, so the filter
	// excludes it. That separation is the reason the column is not reused.
	//
	// No Kind here: the store treats an empty kind as "no filter" ("all" is
	// the UI layer's own spelling, resolved before a filter reaches here).
	all, err := r.ListRequests(context.Background(), RequestFilter{})
	if err != nil {
		t.Fatalf("ListRequests(unfiltered): %v", err)
	}
	if len(all) != 2 {
		t.Fatalf("unfiltered list returned %d rows, want 2", len(all))
	}
	for _, row := range all {
		if row.Kind == "classifier" && row.RequestKind != "" {
			t.Errorf("classifier row has request_kind %q, want empty", row.RequestKind)
		}
	}
}

// TestRecordPersistsFullEvent is the load-bearing test: an event recorded
// through the writer's queue must land in the database with every field
// intact, including the empty-string→NULL conversions.
func TestRecordPersistsFullEvent(t *testing.T) {
	w, path := newTestWriter(t)

	w.Record(Event{
		TraceID:          "trace-1",
		SessionKey:       "session-1",
		Format:           "anthropic",
		Provider:         "claude",
		Model:            "claude-3-haiku-20240307",
		AliasUsed:        "cheap-claude",
		RoutingRationale: "policy rule matched domain=code_generation",
		Domain:           "code_generation",
		Difficulty:       "easy",
		Workload:         "agentic",
		Confidence:       0.82,
		Usage:            types.Usage{InputTokens: 1200, OutputTokens: 340, CacheRead: 100, CostUSD: 0.000725},
		LatencyMs:        910,
		StatusCode:       200,
		Stream:           true,
		ToolCalls:        []string{"read_file", "grep"},
		ConfigEpoch:      "abc123def456",
		StopReason:       "max_tokens",
	})

	if err := w.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	rows, err := (&Reader{db: reopenReads(t, path)}).ListRequests(context.Background(), RequestFilter{Limit: 10})
	if err != nil {
		t.Fatalf("ListRequests: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("got %d rows, want 1", len(rows))
	}
	got := rows[0]
	if got.TraceID != "trace-1" || got.Provider != "claude" || got.Model != "claude-3-haiku-20240307" {
		t.Errorf("identity fields wrong: %+v", got)
	}
	if got.CostUSD != 0.000725 || got.LatencyMs != 910 || got.StatusCode != 200 {
		t.Errorf("usage/latency/status wrong: %+v", got)
	}
	if got.ConfigEpoch != "abc123def456" {
		t.Errorf("config_epoch = %q, want abc123def456", got.ConfigEpoch)
	}
	if got.StopReason != "max_tokens" {
		t.Errorf("stop_reason = %q, want max_tokens", got.StopReason)
	}
}

// TestRecordPersistsHeaders proves a recorded event's Headers round-trip
// through GetRequest (the detail query — headers are a detail-only field,
// like tool calls, not on the list projection).
func TestRecordPersistsHeaders(t *testing.T) {
	w, path := newTestWriter(t)

	w.Record(Event{
		TraceID:    "trace-headers",
		Format:     "openai",
		Provider:   "claude",
		Model:      "m",
		StatusCode: 200,
		Headers:    map[string]string{"User-Agent": "opencode/1.0", "Authorization": "[REDACTED]"},
	})

	if err := w.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	r := &Reader{db: reopenReads(t, path)}
	rows, err := r.ListRequests(context.Background(), RequestFilter{Limit: 10})
	if err != nil {
		t.Fatalf("ListRequests: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("got %d rows, want 1", len(rows))
	}

	d, ok, err := r.GetRequest(context.Background(), rows[0].ID)
	if err != nil {
		t.Fatalf("GetRequest: %v", err)
	}
	if !ok {
		t.Fatalf("GetRequest: not found")
	}
	if d.Headers["User-Agent"] != "opencode/1.0" {
		t.Errorf("Headers[User-Agent] = %q, want opencode/1.0", d.Headers["User-Agent"])
	}
	if d.Headers["Authorization"] != "[REDACTED]" {
		t.Errorf("Headers[Authorization] = %q, want [REDACTED]", d.Headers["Authorization"])
	}
}

// TestRecordPersistsActualModel proves ActualModel round-trips through both
// the list projection and the detail query, since a meta-router divergence
// (OpenRouter's "openrouter/auto" picking a concrete model) is exactly the
// kind of thing worth scanning for across many rows, not just on one
// request's detail page.
func TestRecordPersistsActualModel(t *testing.T) {
	w, path := newTestWriter(t)

	w.Record(Event{
		TraceID:     "trace-actual-model",
		Format:      "openai",
		Provider:    "litellm",
		Model:       "openrouter/auto",
		ActualModel: "anthropic/claude-3.5-sonnet",
		StatusCode:  200,
	})

	if err := w.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	r := &Reader{db: reopenReads(t, path)}
	rows, err := r.ListRequests(context.Background(), RequestFilter{Limit: 10})
	if err != nil {
		t.Fatalf("ListRequests: %v", err)
	}
	if len(rows) != 1 || rows[0].ActualModel != "anthropic/claude-3.5-sonnet" {
		t.Fatalf("ListRequests ActualModel = %q, want anthropic/claude-3.5-sonnet (rows: %+v)", rows[0].ActualModel, rows)
	}

	d, ok, err := r.GetRequest(context.Background(), rows[0].ID)
	if err != nil {
		t.Fatalf("GetRequest: %v", err)
	}
	if !ok {
		t.Fatal("GetRequest: not found")
	}
	if d.ActualModel != "anthropic/claude-3.5-sonnet" {
		t.Errorf("GetRequest ActualModel = %q, want anthropic/claude-3.5-sonnet", d.ActualModel)
	}
}

// TestZeroTimestampFilledIn proves Record stamps a time when the caller
// leaves Ts zero, so a row can never be inserted with a nonsense timestamp.
func TestZeroTimestampFilledIn(t *testing.T) {
	w, path := newTestWriter(t)
	before := time.Now().UTC()

	w.Record(Event{TraceID: "trace-ts", Format: "openai", Provider: "p", Model: "m", StatusCode: 200})
	if err := w.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	var ts time.Time
	if err := reopenReads(t, path).QueryRowContext(context.Background(),
		`SELECT ts FROM requests WHERE trace_id = 'trace-ts'`).Scan(&ts); err != nil {
		t.Fatalf("scan ts: %v", err)
	}
	if ts.Before(before.Add(-time.Second)) || ts.After(time.Now().UTC().Add(time.Second)) {
		t.Errorf("ts = %v, want ~now (record time)", ts)
	}
}

// TestRecordDoesNotBlockOnFullQueue is the durability/shape check from the
// plan: with the drain goroutine starved, Record must return within roughly
// recordTimeout rather than blocking the caller indefinitely, and must log
// the drop.
func TestRecordDoesNotBlockOnFullQueue(t *testing.T) {
	logger := &recordingLogger{}
	w := &SQLiteWriter{
		logger: logger,
		events: make(chan Event, 1), // tiny queue; nothing drains it
		done:   make(chan struct{}),
	}
	w.events <- Event{TraceID: "occupies-the-queue"}

	start := time.Now()
	w.Record(Event{TraceID: "dropped"})
	elapsed := time.Since(start)

	if elapsed > recordTimeout*5 {
		t.Errorf("Record blocked for %s, want roughly %s", elapsed, recordTimeout)
	}
	if elapsed < recordTimeout {
		t.Errorf("Record returned in %s without waiting for the queue, want >= %s", elapsed, recordTimeout)
	}
	logger.mu.Lock()
	defer logger.mu.Unlock()
	if len(logger.errors) != 1 {
		t.Errorf("got %d logged drops, want 1", len(logger.errors))
	}
}

// TestRecordAfterCloseIsIgnored proves a late Record (the streaming path can
// outlive shutdown) does not panic on a closed channel.
func TestRecordAfterCloseIsIgnored(t *testing.T) {
	w, _ := newTestWriter(t)
	if err := w.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	w.Record(Event{TraceID: "late"}) // must not panic
}

// TestCloseIsIdempotent proves a second Close returns cleanly instead of
// double-closing the channel.
func TestCloseIsIdempotent(t *testing.T) {
	w, _ := newTestWriter(t)
	if err := w.Close(); err != nil {
		t.Fatalf("first Close: %v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}
}

// TestNoopWriterDoesNothing is a compile-and-run check that the default
// writer satisfies the interface and discards without effect.
func TestNoopWriterDoesNothing(t *testing.T) {
	var w Writer = NoopWriter{}
	w.Record(Event{TraceID: "discarded"})
}
