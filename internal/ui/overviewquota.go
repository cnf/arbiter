package ui

import (
	"fmt"
	"time"

	"github.com/cnf/arbiter/internal/quota"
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
}

type quotaWindow struct {
	Name     string
	Pct      string // percentage LEFT ("5% left"), or "" when the window has reset since
	Reset    string // "resets 14:40" / "reset at 14:40 — no newer data"
	Level    string // "ok", "warn", "err", or "" (reset, unknown)
	Limiting bool
}

func quotaRows(snaps []quota.Snapshot, now time.Time) []quotaRow {
	rows := make([]quotaRow, 0, len(snaps))
	for _, s := range snaps {
		row := quotaRow{Provider: s.Provider, Upstream: upstreamName(s.Upstream), Credential: s.Credential, Err: s.Err}
		if !s.ObservedAt.IsZero() {
			age := now.Sub(s.ObservedAt)
			row.AsOf = "as of " + fmtAge(age) + " (last request)"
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
				qw.Level = quotaLevel(w)
				if !w.ResetAt.IsZero() {
					qw.Reset = "resets " + fmtResetTime(w.ResetAt, now)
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
	case "codex":
		return "OpenAI"
	case "gemini", "gemini-cli", "aistudio", "vertex":
		return "Google"
	case "qwen":
		return "Qwen"
	case "iflow":
		return "iFlow"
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

// fmtResetTime is local wall-clock time, with the weekday when not today.
func fmtResetTime(t, now time.Time) string {
	t, now = t.Local(), now.Local()
	if t.YearDay() == now.YearDay() && t.Year() == now.Year() {
		return t.Format("15:04")
	}
	return t.Format("Mon 15:04")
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
