package store

import (
	"context"
	"testing"
	"time"
)

// TTFTMedians must take the median over measured client rows only, per
// provider/model, inside the window, and leave out pairs with no measurement.
func TestTTFTMedians(t *testing.T) {
	r, db := newTestReader(t)
	now := time.Now().UTC()

	for _, v := range []int64{100, 300, 200, 5000} {
		insertRow(t, db, Event{Ts: now, Provider: "or", Model: "fast", TTFTMs: v})
	}
	insertRow(t, db, Event{Ts: now, Provider: "or", Model: "fast"})                                 // not measured
	insertRow(t, db, Event{Ts: now, Provider: "or", Model: "fast", Kind: "classifier", TTFTMs: 1})  // classifier
	insertRow(t, db, Event{Ts: now.Add(-48 * time.Hour), Provider: "or", Model: "fast", TTFTMs: 1}) // outside window
	insertRow(t, db, Event{Ts: now, Provider: "claude", Model: "sonnet", TTFTMs: 700})
	insertRow(t, db, Event{Ts: now, Provider: "claude", Model: "haiku"}) // never measured

	got, err := r.TTFTMedians(context.Background(), WindowFrom(24*time.Hour))
	if err != nil {
		t.Fatalf("TTFTMedians: %v", err)
	}
	byModel := map[string]LatencyMedian{}
	for _, m := range got {
		byModel[m.Provider+"/"+m.Model] = m
	}
	if len(byModel) != 2 {
		t.Fatalf("got %d pairs, want 2 (unmeasured pair absent): %+v", len(byModel), got)
	}
	if f := byModel["or/fast"]; f.MedianMs != 250 || f.Samples != 4 {
		t.Errorf("or/fast = %d ms over %d, want 250 over 4", f.MedianMs, f.Samples)
	}
	if s := byModel["claude/sonnet"]; s.MedianMs != 700 || s.Samples != 1 {
		t.Errorf("claude/sonnet = %d ms over %d, want 700 over 1", s.MedianMs, s.Samples)
	}
}

// Classifier medians use total latency of successful classifier calls only.
func TestWholeReplyMediansClassifier(t *testing.T) {
	r, db := newTestReader(t)
	now := time.Now().UTC()

	for _, v := range []int64{300, 100, 200} {
		insertRow(t, db, Event{Ts: now, Provider: "or", Model: "small", Kind: "classifier", LatencyMs: v})
	}
	insertRow(t, db, Event{Ts: now, Provider: "or", Model: "small", Kind: "classifier", LatencyMs: 5, StatusCode: 503}) // failed
	insertRow(t, db, Event{Ts: now, Provider: "or", Model: "small", LatencyMs: 9999, TTFTMs: 50})                       // client
	insertRow(t, db, Event{Ts: now.Add(-48 * time.Hour), Provider: "or", Model: "small", Kind: "classifier", LatencyMs: 1})

	got, err := r.WholeReplyMedians(context.Background(), WindowFrom(24*time.Hour))
	if err != nil {
		t.Fatalf("WholeReplyMedians: %v", err)
	}
	if len(got) != 1 || got[0].MedianMs != 200 || got[0].Samples != 3 {
		t.Fatalf("got %+v, want or/small 200 ms over 3", got)
	}
}

// Failed calls count as failures (#138), per kind; a pair that only failed is
// reported with no samples, so it can be told apart from one never tried.
func TestLatencyMediansCountFailures(t *testing.T) {
	r, db := newTestReader(t)
	now := time.Now().UTC()
	for i := 0; i < 3; i++ {
		insertRow(t, db, Event{Ts: now, Provider: "oc", Model: "jev-1.16", Kind: "classifier", LatencyMs: 40, StatusCode: 404})
	}
	insertRow(t, db, Event{Ts: now, Provider: "or", Model: "jev-latest", Kind: "classifier", LatencyMs: 250})
	insertRow(t, db, Event{Ts: now, Provider: "or", Model: "jev-latest", Kind: "classifier", LatencyMs: 30, StatusCode: 503})
	insertRow(t, db, Event{Ts: now, Provider: "oc", Model: "jev-1.16", LatencyMs: 10, StatusCode: 500, Stream: true}) // client, other table

	got, err := r.WholeReplyMedians(context.Background(), WindowFrom(24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	by := map[string]LatencyMedian{}
	for _, m := range got {
		by[m.Model] = m
	}
	if f := by["jev-1.16"]; f.Samples != 0 || f.Failures != 3 {
		t.Errorf("jev-1.16 = %+v, want 0 samples, 3 failures (the client failure is not counted here)", f)
	}
	if l := by["jev-latest"]; l.Samples != 1 || l.Failures != 1 || l.MedianMs != 250 {
		t.Errorf("jev-latest = %+v, want 250 ms over 1, 1 failure", l)
	}

	client, err := r.TTFTMedians(context.Background(), WindowFrom(24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(client) != 1 || client[0].Model != "jev-1.16" || client[0].Failures != 1 || client[0].Samples != 0 {
		t.Errorf("client medians = %+v, want only jev-1.16 with 1 failure", client)
	}
}

// Non-streamed client requests are measured on their time at the provider
// (#146), not on latency_ms, and apart from streamed ones: samples and
// failures of one kind never reach the other's medians.
func TestWholeReplyMediansNonStreamed(t *testing.T) {
	r, db := newTestReader(t)
	now := time.Now().UTC()
	add := func(ev Event) {
		ev.Ts, ev.Provider, ev.Model = now, "or", "free"
		insertRow(t, db, ev)
	}
	for _, ms := range []int64{100, 300, 200} {
		add(Event{UpstreamMs: ms, LatencyMs: 9000})
	}
	add(Event{LatencyMs: 50})                                // from before the column: not a sample
	add(Event{LatencyMs: 10, StatusCode: 503})               // its own failure
	add(Event{TTFTMs: 40, LatencyMs: 800, Stream: true})     // streamed
	add(Event{LatencyMs: 10, StatusCode: 500, Stream: true}) // streamed failure
	add(Event{LatencyMs: 10, StatusCode: 500, Stream: true})

	got, err := r.WholeReplyMedians(context.Background(), WindowFrom(24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].MedianMs != 200 || got[0].Samples != 3 || got[0].Failures != 1 {
		t.Errorf("non-streamed = %+v, want 200 ms over 3, 1 failure", got)
	}
	streamed, err := r.TTFTMedians(context.Background(), WindowFrom(24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(streamed) != 1 || streamed[0].MedianMs != 40 || streamed[0].Samples != 1 || streamed[0].Failures != 2 {
		t.Errorf("streamed = %+v, want 40 ms over 1, 2 failures", streamed)
	}
}

// A classifier call and a non-streamed client request are the same statistic,
// send to whole reply, so they feed one median: the first from latency_ms, the
// second from upstream_ms, never the other way round.
func TestWholeReplyMediansPoolsBothKinds(t *testing.T) {
	r, db := newTestReader(t)
	now := time.Now().UTC()
	insertRow(t, db, Event{Ts: now, Provider: "p", Model: "m", Kind: "classifier", LatencyMs: 100, UpstreamMs: 7000})
	insertRow(t, db, Event{Ts: now, Provider: "p", Model: "m", UpstreamMs: 300, LatencyMs: 9000})
	insertRow(t, db, Event{Ts: now, Provider: "p", Model: "m", UpstreamMs: 200, LatencyMs: 9000})
	insertRow(t, db, Event{Ts: now, Provider: "p", Model: "m", TTFTMs: 1, LatencyMs: 9000, Stream: true})
	got, err := r.WholeReplyMedians(context.Background(), WindowFrom(24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].MedianMs != 200 || got[0].Samples != 3 || got[0].Failures != 0 {
		t.Errorf("got %+v, want 200 ms over 3", got)
	}
}

// A classifier reply with nothing usable in it is a failure, not a fast
// success (#144). A decisions call that answered only some of its questions
// has an error on its row too, and stays a success.
func TestUnusableClassifierReplyIsAFailure(t *testing.T) {
	r, db := newTestReader(t)
	now := time.Now().UTC()
	add := func(model string, ms int64, errText string, unusable bool) {
		insertRow(t, db, Event{Ts: now, Provider: "p", Model: model, Kind: "classifier", LatencyMs: ms, StatusCode: 200, Error: errText, Unusable: unusable})
	}
	for i := 0; i < 3; i++ {
		add("nonsense", 5, `reply "" did not match any configured label`, true)
	}
	add("partial", 300, "question workload: no answer", false)
	add("good", 200, "", false)

	rows, err := r.WholeReplyMedians(context.Background(), WindowFrom(24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]LatencyMedian{}
	for _, m := range rows {
		got[m.Model] = m
	}
	if m := got["nonsense"]; m.Samples != 0 || m.Failures != 3 {
		t.Errorf("nonsense = %+v, want 0 samples, 3 failures", m)
	}
	if m := got["partial"]; m.Samples != 1 || m.MedianMs != 300 || m.Failures != 0 {
		t.Errorf("partial = %+v, want 300 ms over 1, no failure", m)
	}
	if m := got["good"]; m.Samples != 1 || m.Failures != 0 {
		t.Errorf("good = %+v, want 1 sample, no failure", m)
	}

	usage, err := r.ClassifierUsage(context.Background(), WindowFrom(24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	for _, u := range usage {
		if want := map[string]int64{"nonsense": 3}[u.Model]; u.Errors != want {
			t.Errorf("%s: %d failed calls on the Models page, want %d", u.Model, u.Errors, want)
		}
	}
}
