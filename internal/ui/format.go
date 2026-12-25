package ui

import (
	"fmt"
	stdhtml "html/template"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/cnf/arbiter/internal/store"
)

// funcs are the template helpers. Every one of them is a *formatter*: nothing
// here marks a value safe, and nothing here reads the store. The rule the
// templates depend on is that no stored body is ever marked safe in any
// context — see TestNoUnsafeContentConversions.
var funcs = stdhtml.FuncMap{
	"usd":         fmtUSD,
	"cost":        fmtCost,
	"cost2":       fmtCost2,
	"costMark":    fmtCostMark,
	"costCents":   fmtCostCents,
	"vusd":        fmtVirtualUSD,
	"tokens":      fmtTokens,
	"dur":         fmtDur,
	"ago":         fmtAgo,
	"ts":          fmtTs,
	"clock":       fmtClock,
	"statusClass": statusClass,
	"outcome":     outcomeLabel,
	"statusWord":  statusWord,
	"trunc":       truncBody,
	"wasCut":      wasCut,
	"clampLong":   visualClampLen,
	"clampSnip":   snippetClampLen,
	"pct":         fmtPct,
	"inc":         func(i int) int { return i + 1 },
	"avgCost":     fmtAvgCost,
	"splitList":   splitList,
	"sessionsNav": func(raw string) string { return sessionsNavHref(raw) },
	"sinceLabel":  sinceLabel,
	"chars":       fmtChars,
	"bytes":       fmtBytes,
	"trace8":      fmtTrace,
	"splitEsc":    splitNewlineEscapes,
	// Overview (#54). cacheClass/pctWidth exist so the drawer's gauge can be
	// coloured and sized without the template doing arithmetic or holding the
	// thresholds; nodeURL keeps query-string assembly out of the template,
	// same reason requestsForBlock does.
	"cacheClass":    cacheGaugeClass,
	"pctWidth":      pctWidth,
	"nodeURL":       nodeURL,
	"sinceChoices":  sinceChoices,
	"endpointRoute": endpointRoute,
	"per1kItems":    fmtPer1kItems,
	"items":         fmtItems,
	"activeSince":   activeSince,
	"sinceLabelFor": sinceLabelFor,
	// requestsForBlock builds the drill-down link from a repeated block to the
	// requests containing it. A func rather than an inline expression because a
	// template must not be assembling a query string by hand.
	"requestsForBlock": requestsForBlockURL,
	// discoveryState builds the state-cycle POST url for one block — see
	// discoveryStateURL's own comment for why it takes two explicit args.
	"discoveryState": discoveryStateURL,
	// blockPreviewBytes is the truncation cap as a number, so the block page can
	// say what it cut at instead of naming a constant in prose that could drift.
	"blockPreviewBytes": func() int { return blockPreviewBytes },
	"preview":           previewText,
	"whitespaceOnly":    isWhitespaceOnly,
	// Models page.
	"perMTok":    fmtPerMTok,
	"tokenLimit": fmtTokenLimit,
}

// fmtTrace returns a trace id's short form for display. A trace id is a
// client-supplied identifier and may be long; the inspector shows a prefix
// because the full value is not meant to be read, and the tooltip carries the
// whole one (see the template).
func fmtTrace(id string) string {
	if len(id) <= 8 {
		return id
	}
	return id[:8]
}

// fmtChars renders a character count compactly ("9.2k chars"). Transcript
// entries are sized in characters rather than tokens because a character count
// is exact for text the page is about to render or hide, while a token count
// would be an estimate Arbiter did not make.
func fmtChars(n int) string {
	switch {
	case n < 1000:
		return fmt.Sprintf("%d chars", n)
	case n < 1000*1000:
		return fmt.Sprintf("%.1fk chars", float64(n)/1000)
	default:
		return fmt.Sprintf("%.1fM chars", float64(n)/1_000_000)
	}
}

// fmtBytes renders a byte count with SI (decimal, 1000-based) prefixes —
// "1.2 kB", not the binary "1.2 KiB" — matching how the rest of this page
// already sizes things (fmtChars, fmtTokens) in round human units rather
// than power-of-two ones. Used where a real token count isn't available (see
// toolDefsSize): Arbiter has no tokenizer, only a char/4 routing heuristic
// (internal/classifier.estimateTokens) that was never meant to be shown as a
// fact, so a captured body's byte size is the honest fallback.
func fmtBytes(n int) string {
	switch {
	case n < 1000:
		return fmt.Sprintf("%d B", n)
	case n < 1000*1000:
		return fmt.Sprintf("%.1f kB", float64(n)/1000)
	case n < 1000*1000*1000:
		return fmt.Sprintf("%.1f MB", float64(n)/1_000_000)
	default:
		return fmt.Sprintf("%.1f GB", float64(n)/1_000_000_000)
	}
}

// fmtAvgCost is cost-per-turn, the figure that makes two conversations of
// different length comparable at a glance — the same reason /admin/stats/epochs
// reports avg_cost_usd.
func fmtAvgCost(cost float64, turns int64) string {
	if turns <= 0 {
		return ""
	}
	return fmtUSD(cost / float64(turns))
}

// splitList splits a comma-joined column (group_concat's output) for rendering.
// It is a display helper for values the store joined, not a parser for
// structured data.
func splitList(s string) []string {
	if s == "" {
		return nil
	}
	return strings.Split(s, ",")
}

// sinceLabel names a window for a link: the configured default when unset,
// else the raw duration the operator typed.
func sinceLabel(raw string) string {
	if raw == "" {
		return "last 168h (default)"
	}
	return "last " + raw
}

// sessionsNavHref preserves the window across a link back to the index.
func sessionsNavHref(raw string) string {
	if raw == "" {
		return "/admin/ui/sessions"
	}
	return "/admin/ui/sessions?since=" + url.QueryEscape(raw)
}

// fmtUSD renders a cost. Per-request costs are fractions of a cent, so two
// decimals would render most rows as $0.00 and hide the differences the page
// exists to show.
func fmtUSD(v float64) string { return fmtMoney("$", v) }

// fmtMoney is fmtUSD with the currency sign as a parameter, so a virtual
// amount can carry ¤ at full precision (see fmtCostMark).
func fmtMoney(sign string, v float64) string {
	if v == 0 {
		return sign + "0"
	}
	if v < 0.01 {
		return fmt.Sprintf("%s%.6f", sign, v)
	}
	return fmt.Sprintf("%s%.4f", sign, v)
}

// fmtCostMark is fmtCost's compact form at full precision: the virtual part
// is written in ¤ instead of labelled — "$0.0185 (+¤5.0952)", or "¤5.0952"
// when nothing was paid. For per-request figures, where fmtCost2's cent
// rounding would hide the differences; the word "virtual" belongs in the
// hover title (fmtCost).
func fmtCostMark(list, real float64) string {
	virtual := list - real
	switch {
	case virtual <= 0:
		return fmtUSD(real)
	case real == 0:
		return fmtMoney(virtualSign, virtual)
	}
	return fmtUSD(real) + " (+" + fmtMoney(virtualSign, virtual) + ")"
}

// fmtCostCents is fmtCostMark for the transcript's turn rows: an amount under
// a cent is written in cents to three decimals ("¢0.077" for $0.000767), so a
// row reads a short number instead of a run of zeros. A virtual sub-cent
// amount carries both marks ("¤¢0.077"). From a cent up it is fmtCostMark's
// own form. Scoped to the transcript list; other pages keep fmtCostMark.
func fmtCostCents(list, real float64) string {
	virtual := list - real
	switch {
	case virtual <= 0:
		return fmtMoneyCents("$", "¢", real)
	case real == 0:
		return fmtMoneyCents(virtualSign, virtualSign+"¢", virtual)
	}
	return fmtMoneyCents("$", "¢", real) + " (+" + fmtMoneyCents(virtualSign, virtualSign+"¢", virtual) + ")"
}

// fmtMoneyCents is fmtMoney with sub-cent amounts in cents. A nonzero amount
// that rounds to ¢0.000 says "<¢0.001", never a zero that reads as free.
func fmtMoneyCents(sign, centSign string, v float64) string {
	if v == 0 || v >= 0.01 {
		return fmtMoney(sign, v)
	}
	if c := v * 100; c >= 0.0005 {
		return fmt.Sprintf("%s%.3f", centSign, c)
	}
	return "<" + centSign + "0.001"
}

// fmtVirtualUSD renders a wholly virtual amount at full precision: "¤2.1000".
func fmtVirtualUSD(v float64) string { return fmtMoney(virtualSign, v) }

// fmtCost renders a cost that may be partly or wholly virtual (#89): list is
// the list price of everything counted, real the part actually paid. The two
// are never blended into one number — "$0.40 (+$2.10 virtual)", or
// "$2.10 virtual" when nothing was paid. Everything metered renders as plain
// fmtUSD.
func fmtCost(list, real float64) string {
	virtual := list - real
	switch {
	case virtual <= 0:
		return fmtUSD(real)
	case real == 0:
		return fmtUSD(virtual) + " virtual"
	}
	return fmtUSD(real) + " (+" + fmtUSD(virtual) + " virtual)"
}

// fmtUSD2 renders a cost rounded to cents, for summary figures (the Sessions
// lane header and in-view totals, #114) where fractions of a cent are noise.
// A nonzero amount that would round to $0.00 renders "<$0.01" so it never
// reads as free. Per-request detail (node tooltips, the detail panel) keeps
// fmtUSD's full precision.
func fmtUSD2(v float64) string { return fmtMoney2("$", v) }

// fmtMoney2 is fmtUSD2 with the currency sign as a parameter, so the virtual
// part of a cost can carry ¤ instead of $.
func fmtMoney2(sign string, v float64) string {
	if v > 0 && v < 0.005 {
		return "<" + sign + "0.01"
	}
	return fmt.Sprintf("%s%.2f", sign, v)
}

// virtualSign marks a virtual (list-price, not paid) amount in the compact
// Sessions figures: "¤2.10" instead of "$2.10 virtual" (#114). The word
// "virtual" lives in the hover title instead (the full fmtCost form).
const virtualSign = "\u00a4"

// fmtCost2 is fmtCost with fmtUSD2 rounding and the compact virtual form:
// the real/virtual split is kept, but the virtual part is written in ¤
// rather than labelled — "$0.40 (+¤2.10)", or "¤2.10" when nothing was paid.
func fmtCost2(list, real float64) string {
	virtual := list - real
	switch {
	case virtual <= 0:
		return fmtUSD2(real)
	case real == 0:
		return fmtMoney2(virtualSign, virtual)
	}
	return fmtUSD2(real) + " (+" + fmtMoney2(virtualSign, virtual) + ")"
}

// fmtPct renders a 0–1 ratio as a percentage.
func fmtPct(v float64) string { return fmt.Sprintf("%.1f%%", v*100) }

// cacheGaugeClass grades a cache-hit rate for the Overview drawer's gauge.
//
// The thresholds are a judgement about this deployment's traffic, not styling,
// which is why they live in Go: on the live store a well-cached route sits above
// 95% and the deepseek routes sit near 48%, so "good" starts high deliberately —
// a 60% cache hit on a hot route is real money left on the table, and colouring
// it green would defeat the point of showing the number.
func cacheGaugeClass(rate float64) string {
	switch {
	case rate >= 0.7:
		return "ok"
	case rate >= 0.35:
		return "warn"
	default:
		return "err"
	}
}

// pctWidth renders a 0–1 ratio as a CSS width, clamped so a rounding artefact
// cannot push a gauge fill past its track.
func pctWidth(v float64) string {
	switch {
	case v <= 0:
		return "0%"
	case v >= 1:
		return "100%"
	default:
		return fmt.Sprintf("%.1f%%", v*100)
	}
}

// fmtTokens abbreviates a token count: exact below 10k, then 12.3k / 1.2M.
// Exactness matters at the low end (a 300-token request is a different animal
// from a 3,000-token one), readability at the high end.
func fmtTokens(n int64) string {
	switch {
	case n < 10_000:
		return fmt.Sprintf("%d", n)
	case n < 1_000_000:
		return fmt.Sprintf("%.1fk", float64(n)/1_000)
	default:
		return fmt.Sprintf("%.1fM", float64(n)/1_000_000)
	}
}

// fmtDur renders a latency in ms as a short human duration.
func fmtDur(ms int64) string {
	switch {
	case ms <= 0:
		return "—"
	case ms < 1000:
		return fmt.Sprintf("%dms", ms)
	case ms < 60_000:
		return fmt.Sprintf("%.1fs", float64(ms)/1000)
	default:
		return fmt.Sprintf("%dm%02ds", ms/60_000, (ms%60_000)/1000)
	}
}

// fmtAgo renders how long ago a stored timestamp was, relative to now. The
// absolute time is rendered next to it (fmtClock), because "3h ago" alone
// cannot be reconciled with anything else.
func fmtAgo(ts string) string {
	t, ok := parseTS(ts)
	if !ok {
		return ""
	}
	d := time.Since(t)
	switch {
	case d < 0:
		return "in the future"
	case d < 60*time.Second:
		return fmt.Sprintf("%ds ago", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	default:
		return fmt.Sprintf("%dd ago", int(d.Hours()/24))
	}
}

// fmtClock renders a stored timestamp as a UTC clock time, truncating the
// fractional seconds: the store keeps nanoseconds, nothing here is measured to
// them, and the noise makes a column of timestamps unreadable.
func fmtClock(ts string) string {
	t, ok := parseTS(ts)
	if !ok {
		return ts
	}
	return t.Format("2006-01-02 15:04:05")
}

// fmtTs renders a stored timestamp as RFC3339 in UTC, for the tooltip that
// carries the exact value.
func fmtTs(ts string) string {
	t, ok := parseTS(ts)
	if !ok {
		return ts
	}
	return t.Format(time.RFC3339)
}

// parseTS parses what the store hands back. reader.formatTime already
// normalises to RFC3339 in UTC, but a raw sqlite value can reach a template if
// a query is added without going through it, so the driver's own layout is
// accepted too rather than rendered as garbage.
//
// The layouts live in the store (store.ParseStoredTime), which is the package
// that knows what the column actually holds — the UI should not carry its own
// copy that can drift from it.
func parseTS(s string) (time.Time, bool) {
	return store.ParseStoredTime(s)
}

// statusClass maps an HTTP status to a CSS class. It returns an identifier
// (never a body), which is the one kind of stored-ish value a template may use
// in a class attribute. A client hang-up (499, #115) is not a failure and gets
// its own neutral class rather than the 4xx warn colour.
func statusClass(code int64) string {
	switch {
	case code == store.StatusClientClosed:
		return "s-cancel"
	case code >= 500:
		return "s-err"
	case code >= 400:
		return "s-warn"
	case code >= 300:
		return "s-note"
	case code >= 200:
		return "s-ok"
	default:
		return "s-none"
	}
}

// upstreamErrorLabel is outcomeLabel's generic "an upstream failed" wording
// — kept as a constant so statusWord can recognise it and prefer the
// standard HTTP name instead (a 404 from an upstream says "Not Found").
const upstreamErrorLabel = "Upstream error"

// statusWord says what a status code means *for this request*: an
// origin-aware outcomeLabel when it names something specific (a 402 can be
// Arbiter's budget cap, not "Payment Required"; a legacy 502 is a cause we
// can't tell), else the standard HTTP name. The one generic label that must
// yield, "Upstream error", is dropped for the standard name so a 404 from an
// upstream still reads "Not Found". Empty when neither knows the code.
func statusWord(code int64, errText, origin string) string {
	if l := outcomeLabel(code, errText, origin); l != "" && l != upstreamErrorLabel {
		return l
	}
	if s := http.StatusText(int(code)); s != "" {
		return s
	}
	return outcomeLabel(code, errText, origin)
}

// outcomeLabel says, in words, who ended a request that did not succeed
// (#115). Arbiter must not let a status number imply something that didn't
// happen: a 502 reads as "upstream failed", so a row whose origin is known is
// labelled by that origin, and a pre-#115 "context canceled" 502, whose cause
// can no longer be told, says so instead of guessing. Empty for a success or a
// failure with nothing to add beyond its status.
func outcomeLabel(code int64, errText, origin string) string {
	switch {
	case code == store.StatusClientClosed:
		return "Cancelled by client"
	case origin == "arbiter" && code == 504:
		return "Arbiter stopped the stream: no data from upstream"
	case origin == "arbiter" && code == 402:
		return "Arbiter refused: budget cap reached"
	case origin == "arbiter" && code == 429:
		return "Arbiter refused: request limit reached"
	case origin == "arbiter":
		return "Arbiter error"
	case origin == "upstream":
		return upstreamErrorLabel
	case origin == "" && code == 502 && strings.Contains(errText, "context canceled"):
		return "Cause unknown (recorded before #115)"
	}
	return ""
}

// truncBody cuts a stored body to the preview cap on a rune boundary, so a
// multi-byte character is never split into a broken rune. The caller renders
// the full text from the same block's own URL — this returns a prefix, not
// something to further process.
func truncBody(s string) string {
	if len(s) <= blockPreviewBytes {
		return s
	}
	cut := s[:blockPreviewBytes]
	for len(cut) > 0 && !utf8.ValidString(cut) {
		cut = cut[:len(cut)-1]
	}
	return cut
}

// wasCut reports whether a body was truncated, so the template can offer the
// full text only when there is more of it.
func wasCut(s string) bool { return len(s) > blockPreviewBytes }

// visualClampLen is how long a rendered body has to be before the inspector
// clips it to a fixed height with a fade and an expand-link — independent of
// wasCut/blockPreviewBytes, which caps what goes on the wire (8KB) for an
// entirely different reason (never bloat the document with a multi-megabyte
// body). Gating the visual clip on wasCut, as an earlier version of this
// file did, meant almost nothing ever qualified: a body has to run past 8KB
// before the class — and therefore the only way to un-clip it — appeared at
// all, so a merely-long user message or reasoning block sat clipped inside a
// 220px box with no "show full" link. These are the mockup's own numbers
// (clampedBlock/clampedBlockPre): 900 characters for a message or reasoning
// block, 500 for a tool call's snippet.
func visualClampLen(s string) bool  { return len(s) > 900 }
func snippetClampLen(s string) bool { return len(s) > 500 }

// whitespaceOnlyNote stands in for a body that carries no printable text.
//
// It is not cosmetic. A block whose body is "\n\n" — a real case in ordinary
// traffic, where a client separates messages with blank lines — renders as an
// empty cell, which is exactly what a broken render looks like. The page's
// previews exist so a block is recognisable at a glance, and a blank one is not
// recognisable as anything: it reads as a bug rather than as two newlines.
const whitespaceOnlyNote = "(whitespace only)"

// previewText renders a block preview, naming the whitespace-only case rather
// than showing an empty cell. It returns the stored text unchanged otherwise —
// this is a display fallback, not a parser, and the value still goes through the
// template's contextual escaper as an ordinary string.
func previewText(s string) string {
	if strings.TrimSpace(s) == "" {
		return whitespaceOnlyNote
	}
	return s
}

// isWhitespaceOnly reports the same case for a body rendered in full, so the
// block page can say why its <pre> is blank.
func isWhitespaceOnly(s string) bool { return strings.TrimSpace(s) == "" }
