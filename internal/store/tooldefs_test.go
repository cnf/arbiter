package store

import (
	"context"
	"testing"
)

// The session overview's "tools offered" card reads this: one row per tool
// definition of one request, sized by captured bytes, largest first, with the
// guardrailed capture preferred (the form that went upstream) and a body that
// is not canonical JSON still counted under an empty name rather than dropped.
func TestToolDefsUsageSizesPerTool(t *testing.T) {
	w, r := captureFixture(t)
	ctx := context.Background()

	w.Record(Event{
		TraceID: "t1", Format: "openai", Provider: "p", Model: "m", StatusCode: 200,
		Content: &CapturedContent{
			Request: []Block{
				{Kind: "tool_def", Role: "tool_def", MsgIndex: -1, Position: 0, Body: []byte(`{"name":"small","description":"s"}`)},
				{Kind: "tool_def", Role: "tool_def", MsgIndex: -1, Position: 1, Body: []byte(`{"name":"big","description":"aaaaaaaaaaaaaaaaaaaa"}`)},
				{Kind: "tool_def", Role: "tool_def", MsgIndex: -1, Position: 2, Body: []byte(`not json at all`)},
				textBlock("user", 1, 0, "hello"),
			},
		},
	})
	// A guardrailed variant of the same tool list must win over "request": the
	// sizes are what actually went upstream, and the client copy is not
	// double-counted.
	w.Record(Event{
		TraceID: "t2", Format: "openai", Provider: "p", Model: "m", StatusCode: 200,
		Content: &CapturedContent{
			Request: []Block{
				{Kind: "tool_def", Role: "tool_def", MsgIndex: -1, Position: 0, Body: []byte(`{"name":"client_only","description":"c"}`)},
			},
			RequestGuardrailed: []Block{
				{Kind: "tool_def", Role: "tool_def", MsgIndex: -1, Position: 0, Body: []byte(`{"name":"injected_tool","description":"d"}`)},
			},
		},
	})
	if err := w.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	rows, err := r.ListRequests(ctx, RequestFilter{})
	if err != nil {
		t.Fatalf("ListRequests: %v", err)
	}
	ids := map[string]int64{}
	for _, row := range rows {
		ids[row.TraceID] = row.ID
	}

	got, err := r.ToolDefsUsage(ctx, ids["t1"])
	if err != nil {
		t.Fatalf("ToolDefsUsage: %v", err)
	}
	if len(got) != 3 {
		t.Fatalf("got %d tool rows, want 3: %+v", len(got), got)
	}
	if got[0].Name != "big" || got[0].Bytes != int64(len(`{"name":"big","description":"aaaaaaaaaaaaaaaaaaaa"}`)) {
		t.Errorf("first row = %+v, want the largest tool first", got[0])
	}
	if got[1].Name != "small" || got[1].Bytes != int64(len(`{"name":"small","description":"s"}`)) {
		t.Errorf("second row = %+v, want small", got[1])
	}
	if got[2].Name != "" || got[2].Bytes != int64(len("not json at all")) {
		t.Errorf("third row = %+v, want the non-JSON body kept with an empty name", got[2])
	}

	g, err := r.ToolDefsUsage(ctx, ids["t2"])
	if err != nil {
		t.Fatalf("ToolDefsUsage(t2): %v", err)
	}
	if len(g) != 1 || g[0].Name != "injected_tool" {
		t.Errorf("t2 = %+v, want the guardrailed tool only (never the client's)", g)
	}

	// A request with no tool definitions answers an empty slice, not an error.
	empty, err := r.ToolDefsUsage(ctx, ids["t1"]+1000)
	if err != nil {
		t.Fatalf("ToolDefsUsage(missing): %v", err)
	}
	if len(empty) != 0 {
		t.Errorf("missing request = %+v, want none", empty)
	}
}
