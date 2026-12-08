package store

import (
	"context"
	"testing"
)

// TestContextUsageCountsWholeResentHistory is #51's core property: the
// breakdown sums every block the request carried — every resent msg_index,
// not the newest-message view ContentForRequests narrows to — prefers the
// guardrailed form when one exists (what actually went upstream), and keeps
// bodiless blocks visible as uncaptured instead of dropping them.
func TestContextUsageCountsWholeResentHistory(t *testing.T) {
	w, r := captureFixture(t)
	ctx := context.Background()

	w.Record(Event{
		TraceID: "t1", Format: "openai", Provider: "p", Model: "m", StatusCode: 200,
		Content: &CapturedContent{
			Request: []Block{
				{Kind: "tool_def", Role: "tool_def", MsgIndex: -1, Position: 0, Body: []byte(`{"name":"x"}`)},
				textBlock("system", 0, 0, "sys"),
				textBlock("user", 1, 0, "hello"),
				textBlock("assistant", 2, 0, "hi there"),
				{Kind: "image", Role: "user", MsgIndex: 3, Position: 0},
				textBlock("user", 3, 1, "and now"),
			},
			Response: []Block{textBlock("assistant", 0, 0, "the reply is not input")},
		},
	})
	w.Record(Event{
		TraceID: "t2", Format: "openai", Provider: "p", Model: "m", StatusCode: 200,
		Content: &CapturedContent{
			Request:            []Block{textBlock("system", 0, 0, "client")},
			RequestGuardrailed: []Block{textBlock("system", 0, 0, "injected by arbiter")},
		},
	})
	w.Record(Event{TraceID: "t3", Format: "openai", Provider: "p", Model: "m", StatusCode: 200})
	if err := w.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	rows, err := r.ListRequests(ctx, RequestFilter{})
	if err != nil || len(rows) != 3 {
		t.Fatalf("ListRequests = %v, %v", rows, err)
	}
	ids := map[string]int64{}
	all := make([]int64, 0, 3)
	for _, row := range rows {
		ids[row.TraceID] = row.ID
		all = append(all, row.ID)
	}

	got, err := r.ContextUsage(ctx, all)
	if err != nil {
		t.Fatalf("ContextUsage: %v", err)
	}

	type key struct{ role, typ string }
	sum := func(id int64) map[key]ContextPart {
		m := map[key]ContextPart{}
		for _, p := range got[id] {
			m[key{p.Role, p.BlockType}] = p
		}
		return m
	}

	t1 := sum(ids["t1"])
	if p := t1[key{"user", "text"}]; p.Blocks != 2 || p.Bytes != int64(len("hello")+len("and now")) {
		t.Errorf("t1 user text = %+v, want both resent user messages counted", p)
	}
	if p := t1[key{"assistant", "text"}]; p.Bytes != int64(len("hi there")) {
		t.Errorf("t1 assistant = %+v, want only the resent history, not the response", p)
	}
	if p := t1[key{"tool_def", "tool_def"}]; p.Bytes != int64(len(`{"name":"x"}`)) {
		t.Errorf("t1 tool_def = %+v", p)
	}
	if p := t1[key{"user", "image"}]; p.Blocks != 1 || p.Uncaptured != 1 || p.Bytes != 0 {
		t.Errorf("t1 image = %+v, want one uncaptured block", p)
	}

	t2 := sum(ids["t2"])
	if p := t2[key{"system", "text"}]; p.Blocks != 1 || p.Bytes != int64(len("injected by arbiter")) {
		t.Errorf("t2 system = %+v, want the guardrailed form only", p)
	}

	if _, ok := got[ids["t3"]]; ok {
		t.Errorf("t3 has no capture and must be absent, got %+v", got[ids["t3"]])
	}
}
