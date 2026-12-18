package ui

import (
	"strings"
	"testing"

	"github.com/cnf/arbiter/internal/store"
)

// lineRow builds a row for the folding tests. Defaults are a streamed client
// request in session "s1", user turn 1, served by one provider/model, so a test
// only states the field it is varying.
func lineRow(id int64, mutate func(*store.RequestRow)) requestRowView {
	r := store.RequestRow{
		ID:         id,
		Ts:         "2026-09-20 12:00:00.000000000 +0000 UTC",
		TsRaw:      "2026-09-20 12:00:00.000000000 +0000 UTC",
		SessionKey: "s1",
		Provider:   "openrouter",
		Model:      "m",
		StatusCode: 200,
		Stream:     true,
		Kind:       "client",
		UserTurn:   1,
	}
	if mutate != nil {
		mutate(&r)
	}
	return requestRowView{RequestRow: r, ShortSession: r.SessionKey}
}

// TestFoldRequestsGroupsTurns is the feature: a run of *contiguous* requests
// serving one user turn becomes one line with a count, and
// everything that makes a request a *different event* — including one
// intervening row of a different event — starts a line of its own.
//
// Each case below is a field the user named as a distinct event, so the
// assertion per case is "these two do NOT fold together, even indirectly":
// the differing row in the middle breaks the run into three lines, not two,
// because folding is no longer allowed to gather across whatever sits
// between two matching rows (see foldRequestLines' contiguous-run doc).
func TestFoldRequestsGroupsTurns(t *testing.T) {
	tests := []struct {
		name  string
		rows  []requestRowView
		lines int
		count int // count on the first line
	}{
		{
			name:  "one request is one line",
			rows:  []requestRowView{lineRow(1, nil)},
			lines: 1,
			count: 1,
		},
		{
			name:  "a run of requests in one user turn folds to one line",
			rows:  []requestRowView{lineRow(4, nil), lineRow(3, nil), lineRow(2, nil), lineRow(1, nil)},
			lines: 1,
			count: 4,
		},
		{
			name: "a different session is a different event",
			rows: []requestRowView{
				lineRow(3, nil),
				lineRow(2, func(r *store.RequestRow) { r.SessionKey = "s2" }),
				lineRow(1, nil),
			},
			lines: 3,
			count: 1,
		},
		{
			name: "a non-200 is a different event",
			rows: []requestRowView{
				lineRow(3, nil),
				lineRow(2, func(r *store.RequestRow) { r.StatusCode = 502 }),
				lineRow(1, nil),
			},
			lines: 3,
			count: 1,
		},
		{
			name: "a destination change is a different event",
			rows: []requestRowView{
				lineRow(3, nil),
				lineRow(2, func(r *store.RequestRow) { r.Model = "other" }),
				lineRow(1, nil),
			},
			lines: 3,
			count: 1,
		},
		{
			name: "a provider change is a different event",
			rows: []requestRowView{
				lineRow(3, nil),
				lineRow(2, func(r *store.RequestRow) { r.Provider = "anthropic" }),
				lineRow(1, nil),
			},
			lines: 3,
			count: 1,
		},
		{
			name: "an alias change is a different event",
			rows: []requestRowView{
				lineRow(3, func(r *store.RequestRow) { r.AliasUsed = "cheap" }),
				lineRow(2, func(r *store.RequestRow) { r.AliasUsed = "fast" }),
			},
			lines: 2,
			count: 1,
		},
		{
			name: "a request kind change is a different event",
			rows: []requestRowView{
				lineRow(3, nil),
				lineRow(2, func(r *store.RequestRow) { r.RequestKind = "title" }),
				lineRow(1, nil),
			},
			lines: 3,
			count: 1,
		},
		{
			name: "streaming does not split a turn (#123)",
			rows: []requestRowView{
				lineRow(4, nil),
				lineRow(3, func(r *store.RequestRow) { r.Stream = false }),
				lineRow(2, nil),
				lineRow(1, func(r *store.RequestRow) { r.Stream = false }),
			},
			lines: 1,
			count: 4,
		},
		{
			name: "non-streamed requests of one turn fold too",
			rows: []requestRowView{
				lineRow(3, func(r *store.RequestRow) { r.Stream = false }),
				lineRow(2, func(r *store.RequestRow) { r.Stream = false }),
			},
			lines: 1,
			count: 2,
		},
		{
			name: "the next user turn is a different event",
			rows: []requestRowView{
				lineRow(4, func(r *store.RequestRow) { r.UserTurn = 2 }),
				lineRow(3, func(r *store.RequestRow) { r.UserTurn = 2 }),
				lineRow(2, nil),
				lineRow(1, nil),
			},
			lines: 2,
			count: 2,
		},
		{
			name: "rows with no user turn never fold (pre-#123 rows)",
			rows: []requestRowView{
				lineRow(3, func(r *store.RequestRow) { r.UserTurn = 0 }),
				lineRow(2, func(r *store.RequestRow) { r.UserTurn = 0 }),
				lineRow(1, func(r *store.RequestRow) { r.UserTurn = 0 }),
			},
			lines: 3,
			count: 1,
		},
		{
			name: "unpinned requests never fold together",
			rows: []requestRowView{
				lineRow(3, func(r *store.RequestRow) { r.SessionKey = "" }),
				lineRow(2, func(r *store.RequestRow) { r.SessionKey = "" }),
				lineRow(1, func(r *store.RequestRow) { r.SessionKey = "" }),
			},
			lines: 3,
			count: 1,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			lines := foldRequestLines(tc.rows)
			if len(lines) != tc.lines {
				t.Fatalf("folded %d rows into %d lines, want %d", len(tc.rows), len(lines), tc.lines)
			}
			if lines[0].Count != tc.count {
				t.Errorf("first line count = %d, want %d", lines[0].Count, tc.count)
			}
			// Every row must land in exactly one line: the count is a summary of
			// the list, not a filter on it, and a row silently dropped would make
			// the page disagree with the pager and the tail.
			total := 0
			for _, line := range lines {
				total += len(line.Rows)
			}
			if total != len(tc.rows) {
				t.Errorf("lines cover %d of %d rows; folding dropped traffic", total, len(tc.rows))
			}
		})
	}
}

// TestFoldRequestsDoesNotGatherAcrossAGap is the fix itself: `A A B A A` is
// `A(2) B A(2)`, not `A(4) B`. A run only extends to the *next* row in page
// order; a different event in between starts the second A run over from
// scratch, because gathering across it would erase that the B event ever
// happened in between — see foldRequestLines' doc comment. (This replaces
// the identity-map "gather anywhere on the page" behavior #25 shipped for
// the old flat /admin/ui/requests page, which was never decided for lanes
// and read as dishonest once lanes went single-session.)
func TestFoldRequestsDoesNotGatherAcrossAGap(t *testing.T) {
	rows := []requestRowView{
		lineRow(5, nil), // A
		lineRow(4, nil), // A
		lineRow(3, func(r *store.RequestRow) { r.SessionKey = "s2" }), // B
		lineRow(2, nil), // A
		lineRow(1, nil), // A
	}
	lines := foldRequestLines(rows)
	if len(lines) != 3 {
		t.Fatalf("got %d lines, want 3 (A(2), B, A(2) — not gathered across the gap)", len(lines))
	}
	if lines[0].Count != 2 || !lines[0].Run {
		t.Errorf("first A run: count=%d run=%v, want count=2 run=true", lines[0].Count, lines[0].Run)
	}
	if lines[1].Count != 1 || lines[1].Run {
		t.Errorf("the B line should be a single non-run line; got count=%d run=%v", lines[1].Count, lines[1].Run)
	}
	if lines[2].Count != 2 || !lines[2].Run {
		t.Errorf("second A run: count=%d run=%v, want count=2 run=true (a separate run from the first)", lines[2].Count, lines[2].Run)
	}
}

// TestFoldRequestsTotalCostUSDIsTheSumNotHeadsOwnCost is the fix for the
// mislabeled stack total: a folded run's TotalCostUSD must be every row's
// cost added up, not the newest row's cost alone. The template renders this
// as "N requests · 1 turn · $X total" (laneRow.html) — before this field
// existed it rendered Head.CostUSD there, which is one turn's spend wearing
// a "total" label; on a 110-turn stack observed live this understated the
// true cost by roughly 99x.
func TestFoldRequestsTotalCostUSDIsTheSumNotHeadsOwnCost(t *testing.T) {
	rows := []requestRowView{
		lineRow(3, func(r *store.RequestRow) { r.CostUSD = 0.01 }),
		lineRow(2, func(r *store.RequestRow) { r.CostUSD = 0.02 }),
		lineRow(1, func(r *store.RequestRow) { r.CostUSD = 0.03 }),
	}
	lines := foldRequestLines(rows)
	if len(lines) != 1 || !lines[0].Run {
		t.Fatalf("got %d lines, run=%v; want one folded run", len(lines), lines[0].Run)
	}
	const want = 0.06
	if got := lines[0].TotalCostUSD; got != want {
		t.Errorf("TotalCostUSD = %v, want %v (sum of every folded row, not just Head's %v)",
			got, want, lines[0].Head.CostUSD)
	}
}

// TestFoldRequestsOnlyRunsAreCollapsedAndKeyed is the boundary between a line that
// stands for many requests and one that stands for itself.
//
// Two separate properties live here and they are easy to conflate. Run (the
// count badge) is about the *page*: only a group of several requests in one
// turn collapses into a summary line. The group key is about the *row*: a
// session-pinned request with a user turn carries it even when it is alone, because a later
// poll's arrival needs to find it and join it. Gating the key on Run is the
// defect this test now guards: it left every single-row line keyless, so the
// first new turn of a conversation on screen could not join its line and was
// prepended as a duplicate.
//
// The open link itself (OpenHref) is no longer foldRequestLines' concern — it
// is filled in by the caller (sessionNodeHref, see sessions_test.go) once the
// line is placed on a page; folding only decides Run and the group key.
func TestFoldRequestsOnlyRunsAreCollapsedAndKeyed(t *testing.T) {
	lines := foldRequestLines([]requestRowView{
		lineRow(3, nil),
		lineRow(2, nil),
		lineRow(1, func(r *store.RequestRow) { r.StatusCode = 500 }),
	})
	if len(lines) != 2 {
		t.Fatalf("got %d lines, want 2", len(lines))
	}
	if !lines[0].Run {
		t.Errorf("the folded run should be Run; got run=%v", lines[0].Run)
	}
	if got := lineAttr(lines[0].Head); got == "" {
		t.Error("a row of a collapsed line travels with no group key, so the tail cannot find it")
	}
	if lines[1].Run {
		t.Errorf("a single-row line must not be flagged as a run; got run=%v", lines[1].Run)
	}
	// The single row is not a run, but it is still a request that belongs
	// to a conversation: it must carry its group so a later arrival can join it.
	if got := lineAttr(lines[1].Head); got == "" {
		t.Error("a lone request travels with no group key, so a later request of its turn cannot join its line")
	}
	if lines[1].Attr != lineAttr(lines[1].Head) {
		t.Errorf("the line's own markup key %q and the row key %q differ; the client could never match the row to its line",
			lines[1].Attr, lineAttr(lines[1].Head))
	}
}

// TestOnlyFoldableRowsCarryAKey is the other half of the boundary: a row that can
// never share a line must carry no key at all, or the client would fold an
// unrelated request into a line it does not belong to.
func TestOnlyFoldableRowsCarryAKey(t *testing.T) {
	noTurn := lineRow(3, func(r *store.RequestRow) { r.UserTurn = 0 })
	unpinned := lineRow(4, func(r *store.RequestRow) { r.SessionKey = "" })

	if got := lineAttr(noTurn); got != "" {
		t.Errorf("a request with no user turn carries group key %q; it cannot share a line", got)
	}
	if got := lineAttr(unpinned); got != "" {
		t.Errorf("an unpinned request carries group key %q; it has no demonstrated relationship to any line", got)
	}
}

// TestFoldRequestsDoesNotHideRowsInANonCollapsedGroup is the safety property, and
// it is the one that is easy to get wrong by rendering a group's head only: a group
// of rows that does not fold — rows with no user turn, or unpinned rows — must still
// render every one of its rows. Folding is a summary of the list, not a filter on
// it, so the line count may never be lower than the number of distinct requests
// that are not part of a folded run.
func TestFoldRequestsDoesNotHideRowsInANonCollapsedGroup(t *testing.T) {
	// Four pre-#123 requests in one session (no user turn): nothing to fold
	// them on, so four lines.
	rows := make([]requestRowView, 0, 4)
	for i := int64(4); i >= 1; i-- {
		rows = append(rows, lineRow(i, func(r *store.RequestRow) { r.UserTurn = 0 }))
	}
	lines := foldRequestLines(rows)
	if len(lines) != 4 {
		t.Fatalf("four requests with no user turn rendered as %d lines; folding hid traffic", len(lines))
	}
	seen := map[int64]bool{}
	for _, line := range lines {
		if seen[line.Head.ID] {
			t.Errorf("request %d rendered twice", line.Head.ID)
		}
		seen[line.Head.ID] = true
	}
}

// TestLineKeyAttrIsStableAndHidesTheSeparator. The group key contains a NUL and a
// full session hash, so it cannot ride in an attribute; the hashed form must be
// stable (the tail compares a freshly computed key against one already on screen,
// across processes) and must not contain anything needing escaping.
func TestLineKeyAttrIsStableAndHidesTheSeparator(t *testing.T) {
	a := requestLineKey(lineRow(1, nil).RequestRow)
	b := requestLineKey(lineRow(2, nil).RequestRow) // same group, different row
	if a != b {
		t.Fatalf("two rows of one group produced different keys:\n%s\n%s", a, b)
	}
	attr := lineKeyAttr(a)
	if attr != lineKeyAttr(b) {
		t.Error("the attribute form is not stable for one group")
	}
	if strings.ContainsAny(attr, `"<>& `) {
		t.Errorf("attribute form %q needs escaping", attr)
	}
	if other := lineKeyAttr(requestLineKey(lineRow(1, func(r *store.RequestRow) { r.SessionKey = "s2" }).RequestRow)); other == attr {
		t.Error("two different groups hashed to the same attribute")
	}
}

// classifierRow builds a classifier row for #8's trace-nesting tests. A
// classifier call is never streamed and has no session key of its own
// derivation reasons (see PICKUP's landmines), so a distinct helper is
// clearer than threading a lot of overrides through lineRow.
func classifierRow(id int64, traceID string, mutate func(*store.RequestRow)) requestRowView {
	r := store.RequestRow{
		ID:         id,
		TraceID:    traceID,
		Ts:         "2026-09-20 12:00:00.000000000 +0000 UTC",
		TsRaw:      "2026-09-20 12:00:00.000000000 +0000 UTC",
		Provider:   "openrouter-decisions",
		Model:      "~typesafe/jev-latest",
		StatusCode: 200,
		Kind:       "classifier",
	}
	if mutate != nil {
		mutate(&r)
	}
	return requestRowView{RequestRow: r}
}

// TestAttachTraceChildrenNestsUnderItsParent is #8's core case: a classifier
// call and the client request that spawned it share a trace_id, and the
// classifier must render as the client line's child rather than as an
// unrelated top-level row — regardless of which one's ts sorts first, which
// is the whole reason nesting exists (see attachTraceChildren's doc comment).
func TestAttachTraceChildrenNestsUnderItsParent(t *testing.T) {
	parent := lineRow(2, func(r *store.RequestRow) { r.TraceID = "t1" })
	child := classifierRow(1, "t1", nil)

	// Classifier finishes (and is written) after the client row here, i.e.
	// it would sort *above* its parent under plain ts DESC — the #8 bug.
	lines := foldRequestLines([]requestRowView{child, parent})
	if len(lines) != 1 {
		t.Fatalf("got %d top-level lines, want 1 (the child must nest, not stand alone)", len(lines))
	}
	if lines[0].Head.ID != parent.ID {
		t.Fatalf("top-level line is %d, want the parent (%d)", lines[0].Head.ID, parent.ID)
	}
	if len(lines[0].Children) != 1 || lines[0].Children[0].Head.ID != child.ID {
		t.Fatalf("parent's children = %+v, want exactly the classifier row (%d)", lines[0].Children, child.ID)
	}
	if !lines[0].Children[0].IsChild {
		t.Error("the nested classifier line is not marked IsChild")
	}
}

// TestAttachTraceChildrenLeavesOrphansAtTopLevel covers #19's own finding: a
// classifier row whose parent client row never landed (a rejected/failed
// request) has no trace sibling on the page. It must still render — folding
// is a summary of the list, not a filter on it — just unnested.
func TestAttachTraceChildrenLeavesOrphansAtTopLevel(t *testing.T) {
	orphan := classifierRow(1, "no-such-trace", nil)
	lines := foldRequestLines([]requestRowView{orphan})
	if len(lines) != 1 {
		t.Fatalf("got %d lines, want 1 (the orphaned classifier row, unnested)", len(lines))
	}
	if lines[0].Head.ID != orphan.ID || lines[0].IsChild {
		t.Errorf("orphan rendered as %+v, want the classifier row itself, not marked as a child", lines[0])
	}
}

// TestAttachTraceChildrenMatchesAnyTurnOfAFoldedRun is the folded-run edge
// case in attachTraceChildren's own doc comment: a client line can stand for
// several streamed turns, each with its own trace_id, and only the newest
// (Head) is shown. A classifier tied to an *older* folded turn must still
// find its parent line rather than being reported as an orphan.
func TestAttachTraceChildrenMatchesAnyTurnOfAFoldedRun(t *testing.T) {
	older := lineRow(1, func(r *store.RequestRow) { r.TraceID = "older-turn" })
	newer := lineRow(2, func(r *store.RequestRow) { r.TraceID = "newer-turn" })
	child := classifierRow(3, "older-turn", nil)

	lines := foldRequestLines([]requestRowView{child, newer, older})
	if len(lines) != 1 {
		t.Fatalf("got %d top-level lines, want 1 (the folded run, with the classifier nested)", len(lines))
	}
	if !lines[0].Run {
		t.Fatalf("the two client rows should have folded into one run; got Run=%v", lines[0].Run)
	}
	if len(lines[0].Children) != 1 || lines[0].Children[0].Head.ID != child.ID {
		t.Fatalf("the run's children = %+v, want the classifier tied to its older turn", lines[0].Children)
	}
}

// titleRow builds a row for the title-nesting tests — a title-gen request:
// still Kind="client" (a real HTTP call the client made), tagged
// RequestKind="title", with its own session_key distinct from the session it
// is titling (the common case: a title call rarely shares session_key with
// its parent unless the client sent a session-affinity header on both).
func titleRow(id int64, ownSession string, mutate func(*store.RequestRow)) requestRowView {
	r := store.RequestRow{
		ID:          id,
		Ts:          "2026-09-20 12:00:00.000000000 +0000 UTC",
		TsRaw:       "2026-09-20 12:00:00.000000000 +0000 UTC",
		SessionKey:  ownSession,
		Provider:    "openrouter",
		Model:       "cheap-claude",
		StatusCode:  200,
		Kind:        "client",
		RequestKind: "title",
	}
	if mutate != nil {
		mutate(&r)
	}
	return requestRowView{RequestRow: r, ShortSession: r.SessionKey}
}

// resolverFor builds an attachTitleChildren resolver from a plain map, for
// tests that don't need a real store.Reader.
func resolverFor(byRequestID map[int64]string) func(int64) (string, bool) {
	return func(id int64) (string, bool) {
		sk, ok := byRequestID[id]
		return sk, ok
	}
}

// TestAttachTitleChildrenNestsUnderResolvedParent is the feature: a title
// line nests under the client line for the session ParentSessionForTitle
// resolved to, the same visual pattern attachTraceChildren uses for a
// classifier call — but keyed on the resolver's session_key, not trace_id,
// since a title request shares no trace with the session it titles.
func TestAttachTitleChildrenNestsUnderResolvedParent(t *testing.T) {
	parent := lineRow(2, func(r *store.RequestRow) { r.SessionKey = "real-session" })
	title := titleRow(1, "title-own-session", nil)

	lines := foldRequestLines([]requestRowView{title, parent})
	lines = attachTitleChildren(lines, true, resolverFor(map[int64]string{1: "real-session"}))

	if len(lines) != 1 {
		t.Fatalf("got %d top-level lines, want 1 (the title must nest, not stand alone)", len(lines))
	}
	if lines[0].Head.ID != parent.ID {
		t.Fatalf("top-level line is %d, want the parent (%d)", lines[0].Head.ID, parent.ID)
	}
	if len(lines[0].Children) != 1 || lines[0].Children[0].Head.ID != title.ID {
		t.Fatalf("parent's children = %+v, want exactly the title row (%d)", lines[0].Children, title.ID)
	}
	if !lines[0].Children[0].IsChild {
		t.Error("the nested title line is not marked IsChild")
	}
	if lines[0].Children[0].TitleParentState != titleParentNested {
		t.Errorf("nested title's TitleParentState = %v, want titleParentNested (zero value — Children/IsChild already say it nested)", lines[0].Children[0].TitleParentState)
	}
}

// TestAttachTitleChildrenLeavesUnresolvedAtTopLevel covers ok=false from the
// resolver with capture_content on — neither tier of ParentSessionForTitle
// found anything, including tier 2, which could actually run. The title
// still renders, same as an orphaned classifier call: folding is a summary
// of the list, not a filter on it. TitleParentState must say the join
// genuinely searched and missed, not that it couldn't run.
func TestAttachTitleChildrenLeavesUnresolvedAtTopLevel(t *testing.T) {
	title := titleRow(1, "lonely-session", nil)
	lines := foldRequestLines([]requestRowView{title})
	lines = attachTitleChildren(lines, true, resolverFor(nil))

	if len(lines) != 1 {
		t.Fatalf("got %d lines, want 1 (the unresolved title row, unnested)", len(lines))
	}
	if lines[0].Head.ID != title.ID || lines[0].IsChild {
		t.Errorf("unresolved title rendered as %+v, want the title row itself, not marked as a child", lines[0])
	}
	if lines[0].TitleParentState != titleParentNotFound {
		t.Errorf("TitleParentState = %v, want titleParentNotFound (capture was on, tier 2 ran and missed)", lines[0].TitleParentState)
	}
}

// TestAttachTitleChildrenLeavesUnresolvedCaptureOff covers the same ok=false
// case, but with capture_content off: tier 2 (content-hash) could not run at
// all, so this is an expected gap, not a failed search, and the state must
// say so distinctly from TestAttachTitleChildrenLeavesUnresolvedAtTopLevel.
// This is piece 3 of #11.
func TestAttachTitleChildrenLeavesUnresolvedCaptureOff(t *testing.T) {
	title := titleRow(1, "lonely-session", nil)
	lines := foldRequestLines([]requestRowView{title})
	lines = attachTitleChildren(lines, false, resolverFor(nil))

	if len(lines) != 1 {
		t.Fatalf("got %d lines, want 1 (the unresolved title row, unnested)", len(lines))
	}
	if lines[0].Head.ID != title.ID || lines[0].IsChild {
		t.Errorf("unresolved title rendered as %+v, want the title row itself, not marked as a child", lines[0])
	}
	if lines[0].TitleParentState != titleParentNotFoundCaptureOff {
		t.Errorf("TitleParentState = %v, want titleParentNotFoundCaptureOff (tier 2 could not run)", lines[0].TitleParentState)
	}
}

// TestAttachTitleChildrenLeavesUnplaceableAtTopLevel covers a resolved
// parent session_key with no line on this page (the parent session's
// requests aren't in the current window/filter) — the title must stay
// top-level rather than being silently dropped, and the state must say this
// is a paging fact, not a capture-config one, regardless of capture_content.
func TestAttachTitleChildrenLeavesUnplaceableAtTopLevel(t *testing.T) {
	title := titleRow(1, "title-own-session", nil)
	lines := foldRequestLines([]requestRowView{title})
	lines = attachTitleChildren(lines, false, resolverFor(map[int64]string{1: "session-not-on-page"}))

	if len(lines) != 1 {
		t.Fatalf("got %d lines, want 1 (the unplaceable title row, unnested)", len(lines))
	}
	if lines[0].Head.ID != title.ID || lines[0].IsChild {
		t.Errorf("unplaceable title rendered as %+v, want the title row itself, not marked as a child", lines[0])
	}
	if lines[0].TitleParentState != titleParentFound {
		t.Errorf("TitleParentState = %v, want titleParentFound (resolved, just not on this page) even with capture off", lines[0].TitleParentState)
	}
}

// TestAttachTitleChildrenDoesNotNestUnderAnotherTitle guards the self-
// collision case at the rendering layer too: bySession is only built from
// non-title client lines, so a title line can never become another title
// line's parent even if they happen to share a session_key.
func TestAttachTitleChildrenDoesNotNestUnderAnotherTitle(t *testing.T) {
	title1 := titleRow(1, "shared-key", nil)
	title2 := titleRow(2, "shared-key", nil)

	lines := foldRequestLines([]requestRowView{title2, title1})
	lines = attachTitleChildren(lines, true, resolverFor(map[int64]string{2: "shared-key"}))

	if len(lines) != 2 {
		t.Fatalf("got %d top-level lines, want 2 (titles must not nest under each other)", len(lines))
	}
	for _, l := range lines {
		if l.IsChild {
			t.Errorf("line %d marked IsChild, want no title nested under another title", l.Head.ID)
		}
	}
}

// TestAttachTitleChildrenComposesWithTraceChildren checks the two nesting
// passes stack rather than clobber each other: a run-of-the-mill client
// request can have both a classifier child (trace_id) and a title child
// (resolved session) on the same page, and both must end up under it.
func TestAttachTitleChildrenComposesWithTraceChildren(t *testing.T) {
	parent := lineRow(3, func(r *store.RequestRow) { r.SessionKey = "real-session"; r.TraceID = "t1" })
	classifier := classifierRow(2, "t1", nil)
	title := titleRow(1, "title-own-session", nil)

	lines := foldRequestLines([]requestRowView{title, classifier, parent})
	lines = attachTitleChildren(lines, true, resolverFor(map[int64]string{1: "real-session"}))

	if len(lines) != 1 {
		t.Fatalf("got %d top-level lines, want 1", len(lines))
	}
	if len(lines[0].Children) != 2 {
		t.Fatalf("parent's children = %+v, want both the classifier and the title", lines[0].Children)
	}
}
