package store

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/cnf/arbiter/pkg/types"
)

// #165: flags are stored with or without captured content, and their excerpts
// go when the content does.
func TestReplyFlagsRoundTripAndExpire(t *testing.T) {
	w, r := captureFixture(t)
	ctx := context.Background()
	flags := []types.ReplyFlag{
		{Guardrail: "own", Phrase: "ToS", Place: "reasoning", Excerpt: "breaks the ToS"},
		{Guardrail: "own", Phrase: "unethical", Place: "tool call Task", Excerpt: "it is unethical"},
	}
	for _, ts := range []time.Time{time.Now().UTC().Add(-48 * time.Hour), time.Now().UTC(), time.Now().UTC()} {
		w.Record(Event{TraceID: "t", Ts: ts, Format: "openai", Provider: "p", Model: "m", StatusCode: 200, Flags: flags})
	}
	w.Record(Event{TraceID: "none", Format: "openai", Provider: "p", Model: "m", StatusCode: 200})
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	read := func() map[int64][]types.ReplyFlag {
		t.Helper()
		got, err := r.ReplyFlags(ctx, []int64{1, 2, 3, 4})
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	if got := read(); len(got) != 3 || !reflect.DeepEqual(got[1], flags) {
		t.Fatalf("flags = %+v", got)
	}
	if _, _, err := r.SweepContent(ctx, 24*time.Hour); err != nil {
		t.Fatal(err)
	}
	if _, err := r.ForgetRequests(ctx, []int64{3}); err != nil {
		t.Fatal(err)
	}
	got := read()
	for id, kept := range map[int64]bool{1: false, 2: true, 3: false} {
		if len(got[id]) != 2 || (got[id][0].Excerpt != "") != kept {
			t.Errorf("request %d: %+v, want both flags and excerpt kept = %v", id, got[id], kept)
		}
	}
}
