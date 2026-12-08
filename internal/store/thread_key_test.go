package store

import (
	"context"
	"database/sql"
	"testing"
	"time"
)

// thread_key is written at record time (pipeline.ThreadKey) and NULL for the
// main thread. The read side lands with the nested Sessions display; this
// proves the column exists on a fresh database and is written. The upgrade
// path is covered by TestMigrationAddsRequestKindToAnExistingTable, whose
// legacy table predates thread_key and whose insert would fail without it.
// A pin hit skips classification, so the family's request kind has to come
// back from the pin — or every subagent turn after the first loses its kind
// and with it its child thread.
func TestPinPersistsRequestKind(t *testing.T) {
	w, _ := newTestWriter(t)
	ctx := context.Background()
	if err := w.SavePin(ctx, AffinityPin{SessionKey: "s1", PromptHash: "ph-sub", RequestedModel: "auto",
		RequestKind: "subagent", Provider: "p", Model: "m", ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatalf("SavePin: %v", err)
	}
	got, ok, err := w.LoadPin(ctx, "s1", "ph-sub")
	if err != nil || !ok {
		t.Fatalf("LoadPin: ok=%v err=%v", ok, err)
	}
	if got.RequestKind != "subagent" {
		t.Errorf("RequestKind = %q, want subagent", got.RequestKind)
	}
}

func TestRecordPersistsThreadKey(t *testing.T) {
	w, path := newTestWriter(t)
	w.Record(Event{TraceID: "t-main", SessionKey: "s1", Format: "openai", Provider: "p", Model: "m", StatusCode: 200})
	w.Record(Event{TraceID: "t-sub", SessionKey: "s1", ThreadKey: "s1/subagent/01234567", RequestKind: "subagent",
		Format: "openai", Provider: "p", Model: "m", StatusCode: 200})
	if err := w.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	db := reopenReads(t, path)
	for trace, want := range map[string]sql.NullString{
		"t-main": {},
		"t-sub":  {String: "s1/subagent/01234567", Valid: true},
	} {
		var got sql.NullString
		if err := db.QueryRowContext(context.Background(),
			`SELECT thread_key FROM requests WHERE trace_id = ?`, trace).Scan(&got); err != nil {
			t.Fatalf("%s: %v", trace, err)
		}
		if got != want {
			t.Errorf("%s: thread_key = %+v, want %+v", trace, got, want)
		}
	}
}
