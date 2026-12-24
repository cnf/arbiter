package ui

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/cnf/arbiter/internal/quota"
	"github.com/cnf/arbiter/internal/store"
)

// quotaRow is one credential's quota windows on the Overview (#90).
type quotaRow struct {
	Provider string
	// Upstream is the account's vendor ("Anthropic"); the long credential
	// name goes in the tooltip only.
	Upstream   string
	Credential string
	Windows    []quotaWindow
	// AsOf says how old the numbers are: they come from the last real request
	// through that credential, not from a live reading.
	AsOf  string
	Stale bool // no real traffic for over an hour
	Err   string
	// Metered marks pay-per-use credit (OpenRouter, #97): labelled as such,
	// with dollar figures rather than a subscription window.
	Metered bool
	Balance string // "$12.34 balance", "" when not read
	Today   string // "$1.20 today", "" when not reported
	Month   string // "$25.00 this month", "" when not reported
}

type quotaWindow struct {
	Name     string
	Pct      string // percentage LEFT ("5% left"), or "" when the window has reset since
	Reset    string // "resets 14:40" / "reset at 14:40 — no newer data"
	Level    string // "ok", "warn", "err", or "" (reset, unknown)
	Limiting bool
	// Spark is the SVG path drawing this window's recorded utilization over
	// the CURRENT window (samples that share its reset instant), #133; empty
	// when fewer than two samples exist. SparkTitle is its tooltip.
	Spark      string
	SparkTitle string
}

// quotaSparkSVG builds a sparkline path for one window's samples, in a 64x16
// box: x is time from the first sample to the window's reset (or to the last
// sample, when the reset is unknown), y is utilization 0..1. ok=false when
// fewer than two points exist — one point is not a curve.
func quotaSparkSVG(samples []store.QuotaSample, resetAt time.Time) (path, title string, ok bool) {
	if len(samples) < 2 {
		return "", "", false
	}
	t0 := samples[0].ObservedAt
	t1 := samples[len(samples)-1].ObservedAt
	if !resetAt.IsZero() && resetAt.After(t1) {
		t1 = resetAt
	}
	span := t1.Sub(t0)
	if span <= 0 {
		return "", "", false
	}
	const w, h = 64.0, 16.0
	var b strings.Builder
	for i, s := range samples {
		x := w * float64(s.ObservedAt.Sub(t0)) / float64(span)
		u := s.Utilization
		if u < 0 {
			u = 0
		}
		if u > 1 {
			u = 1
		}
		y := h * (1 - u)
		if i == 0 {
			b.WriteString("M")
		} else {
			b.WriteString(" L")
		}
		fmt.Fprintf(&b, "%.1f %.1f", x, y)
	}
	first := samples[0].Utilization * 100
	last := samples[len(samples)-1].Utilization * 100
	title = fmt.Sprintf("%d samples this window: %.0f%% → %.0f%% used", len(samples), first, last)
	return b.String(), title, true
}

// quotaRows builds the Overview's quota card rows from the live snapshots and
// the recorded sample history (#133). With no reader (store disabled) the card
// renders without sparklines. A history read failure is logged and does not
// take the card down: the live numbers are still worth showing.
func (h *Handler) quotaRows(ctx context.Context, now time.Time) []quotaRow {
	if h.quota == nil {
		return nil
	}
	var samples []store.QuotaSample
	if h.reader != nil {
		s, err := h.reader.QuotaSampleHistory(ctx, now.Add(-quotaSampleLookback))
		if err != nil {
			h.logger.LogError(ctx, "warn", err,
				map[string]interface{}{"phase": "admin_ui_quota_samples"})
		} else {
			samples = s
		}
	}
	return quotaRows(h.quota.Snapshots(), samples, now)
}

// quotaSampleLookback bounds the sample history read behind the Overview's
// sparklines. Longer than the longest window Anthropic reports (7d), so the
// current weekly window always has its points.
const quotaSampleLookback = 8 * 24 * time.Hour

// quotaRowSamples picks the samples belonging to the window that is currently
// in play. Samples carry the reset instant of the window they were read in, so
// the current window's samples are the ones sharing its ResetAt; with no
// ResetAt to match on, every sample in the history is used.
func quotaRowSamples(all []store.QuotaSample, provider, credential, window string, resetAt time.Time) []store.QuotaSample {
	var out []store.QuotaSample
	for _, s := range all {
		if s.Provider != provider || s.Credential != credential || s.Window != window {
			continue
		}
		if !resetAt.IsZero() && !s.ResetAt.Equal(resetAt) {
			continue
		}
		out = append(out, s)
	}
	return out
}

func quotaRows(snaps []quota.Snapshot, samples []store.QuotaSample, now time.Time) []quotaRow {
	rows := make([]quotaRow, 0, len(snaps))
	for _, s := range snaps {
		row := quotaRow{Provider: s.Provider, Upstream: upstreamName(s.Upstream), Credential: s.Credential, Err: s.Err, Metered: s.Metered}
		if s.Metered {
			// A live reading, not the residue of the last request: say when it
			// was read, and never mark it stale for lack of traffic.
			if s.Balance != nil {
				row.Balance = fmtDollars(*s.Balance) + " balance"
			}
			if s.UsageToday != nil {
				row.Today = fmtDollars(*s.UsageToday) + " today"
			}
			if s.UsageMonth != nil {
				row.Month = fmtDollars(*s.UsageMonth) + " this month"
			}
			if !s.PolledAt.IsZero() {
				row.AsOf = "read " + fmtAge(now.Sub(s.PolledAt))
			}
		} else if !s.ObservedAt.IsZero() {
			age := now.Sub(s.ObservedAt)
			row.AsOf = "as of " + fmtAge(age) + " (last request)"
			if s.Live {
				row.AsOf = "read " + fmtAge(age)
			}
			row.Stale = age > time.Hour
		}
		for _, w := range s.Windows {
			qw := quotaWindow{Name: w.Name, Limiting: w.Name == s.Limiting}
			if w.Expired(now) {
				qw.Reset = "reset at " + fmtResetTime(w.ResetAt, now) + " — no newer data"
			} else {
				left := 1 - w.Utilization
				if left < 0 {
					left = 0
				}
				qw.Pct = fmt.Sprintf("%.0f%% left", left*100)
				if w.Limit > 0 {
					qw.Pct = fmtDollars(w.Remaining) + " of " + fmtDollars(w.Limit) + " left"
				}
				qw.Level = quotaLevel(w)
				if !w.ResetAt.IsZero() {
					qw.Reset = "resets " + fmtResetTime(w.ResetAt, now)
				}
				// The sparkline is drawn only for the current window: samples
				// that share its reset instant. A window already reset shows
				// no percentage, so a curve of the old window would sit next to
				// nothing.
				if sp, title, ok := quotaSparkSVG(quotaRowSamples(samples, s.Provider, s.Credential, w.Name, w.ResetAt), w.ResetAt); ok {
					qw.Spark, qw.SparkTitle = sp, title
				}
			}
			row.Windows = append(row.Windows, qw)
		}
		rows = append(rows, row)
	}
	return rows
}

// upstreamName is the vendor behind a CLIProxyAPI provider id, for display.
// An id not listed shows as-is.
func upstreamName(id string) string {
	switch id {
	case "claude":
		return "Anthropic"
	case "codex", "openai":
		return "OpenAI"
	case "gemini", "gemini-cli", "aistudio", "vertex":
		return "Google"
	case "qwen":
		return "Qwen"
	case "iflow":
		return "iFlow"
	case "opencode":
		return "OpenCode"
	case "opencode-go":
		return "OpenCode Go"
	case "openrouter":
		return "OpenRouter"
	}
	return id
}

// quotaLevel colours a window by what Anthropic says about it first, and by
// its utilization only when it gives no status.
func quotaLevel(w quota.Window) string {
	switch w.Status {
	case "rejected":
		return "err"
	case "allowed_warning":
		return "warn"
	case "allowed":
		return "ok"
	}
	switch {
	case w.Utilization >= 1:
		return "err"
	case w.Utilization >= 0.8:
		return "warn"
	}
	return "ok"
}

// fmtResetTime is local wall-clock time, with the weekday when not today, or
// the date from six days on, where a weekday alone could mean this week's.
func fmtResetTime(t, now time.Time) string {
	t, now = t.Local(), now.Local()
	if t.YearDay() == now.YearDay() && t.Year() == now.Year() {
		return t.Format("15:04")
	}
	if t.Sub(now) >= 6*24*time.Hour {
		return t.Format("2 Jan 15:04")
	}
	return t.Format("Mon 15:04")
}

// fmtDollars is an account-level amount: cents are enough, unlike fmtUSD's
// per-request precision.
func fmtDollars(v float64) string {
	return fmt.Sprintf("$%.2f", v)
}

func fmtAge(d time.Duration) string {
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%d min ago", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	}
	return fmt.Sprintf("%dd ago", int(d.Hours()/24))
}
