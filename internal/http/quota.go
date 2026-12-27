package http

import (
	"net/http"
	"time"

	"github.com/cnf/arbiter/internal/pipeline"
	"github.com/cnf/arbiter/internal/quota"
)

// QuotaSource is the part of quota.Tracker the quota endpoint reads.
type QuotaSource interface {
	Snapshots() []quota.Snapshot
}

// SetQuota installs the quota tracker behind GET /admin/quota (#90). Nil
// leaves the endpoint reporting that no quota source is wired.
func (h *StatsHandler) SetQuota(q QuotaSource) { h.quota = q }

// SetCaps installs the source of the configured caps' use (#14) for the same
// endpoint. Nil reports none.
func (h *StatsHandler) SetCaps(caps func() []pipeline.CapMeter) { h.caps = caps }

// QuotaReport is the body of GET /admin/quota: the live quota snapshots as
// a small machine-readable summary, for a menubar ticker or a client app.
type QuotaReport struct {
	GeneratedAt time.Time `json:"generated_at"`
	// Headline is the window with the least left across every credential,
	// so a ticker can show one number. Nil when no window has a current
	// reading.
	Headline    *QuotaHeadline    `json:"headline"`
	Credentials []QuotaCredential `json:"credentials"`
	// Caps are Arbiter's own budgets and request limits (#14), apart from the
	// upstream's quota above; they do not take part in Headline.
	Caps []CapUse `json:"caps"`
}

// CapUse is how much of one configured cap is used. Used can exceed Limit.
type CapUse struct {
	Provider string     `json:"provider"` // "" = all providers together
	Kind     string     `json:"kind"`     // "budget" (US dollars) or "requests"
	Period   string     `json:"period"`   // "minute", "day" or "month"
	Models   []string   `json:"models,omitempty"`
	Used     float64    `json:"used"`
	Limit    float64    `json:"limit"`
	Raised   bool       `json:"raised"` // Limit is a raise for this period (#156), not the config's
	Reached  bool       `json:"reached"`
	ResetsAt *time.Time `json:"resets_at"` // null for "minute", which slides
}

// QuotaHeadline points at the most-used current window.
type QuotaHeadline struct {
	Provider   string     `json:"provider"`
	Credential string     `json:"credential"`
	Window     string     `json:"window"`
	Used       float64    `json:"used"`
	Remaining  float64    `json:"remaining"`
	ResetsAt   *time.Time `json:"resets_at"`
}

// QuotaCredential is one credential's quota state.
type QuotaCredential struct {
	Provider   string `json:"provider"`
	Credential string `json:"credential"`
	Upstream   string `json:"upstream"`
	// Kind is "subscription" (rolling windows) or "metered" (USD credit).
	Kind string `json:"kind"`
	// ObservedAt is when the upstream last reported these values (the last
	// real request for a subscription); PolledAt when Arbiter last read them.
	ObservedAt *time.Time `json:"observed_at"`
	PolledAt   *time.Time `json:"polled_at"`
	// Stale: a subscription reading older than quota.StaleAfter. A display
	// hint only; the numbers are still the last word on an unreset window.
	Stale         bool          `json:"stale"`
	Error         string        `json:"error,omitempty"`
	Limiting      string        `json:"limiting,omitempty"`
	BalanceUSD    *float64      `json:"balance_usd,omitempty"`
	UsageTodayUSD *float64      `json:"usage_today_usd,omitempty"`
	UsageMonthUSD *float64      `json:"usage_month_usd,omitempty"`
	Windows       []QuotaWindow `json:"windows"`
}

// QuotaWindow is one window. Used and Remaining are fractions 0..1, null
// once the window has reset since it was observed: the old reading no longer
// describes it and nothing newer is known.
type QuotaWindow struct {
	Name         string     `json:"name"`
	Used         *float64   `json:"used"`
	Remaining    *float64   `json:"remaining"`
	Status       string     `json:"status,omitempty"`
	ResetsAt     *time.Time `json:"resets_at"`
	Expired      bool       `json:"expired"`
	LimitUSD     *float64   `json:"limit_usd,omitempty"`
	RemainingUSD *float64   `json:"remaining_usd,omitempty"`
}

// QuotaHandler handles GET /admin/quota. It reads the tracker's memory only:
// no upstream request is made to answer it.
func (h *StatsHandler) QuotaHandler(w http.ResponseWriter, r *http.Request) {
	if h.quota == nil {
		writeError(w, http.StatusServiceUnavailable, "quota tracking not wired")
		return
	}
	rep := buildQuotaReport(h.quota.Snapshots(), time.Now())
	rep.Caps = []CapUse{}
	if h.caps != nil {
		rep.Caps = capUses(h.caps())
	}
	h.writeJSON(w, r, rep)
}

// capUses is meters as JSON; never nil, so no caps is [] and not null.
func capUses(meters []pipeline.CapMeter) []CapUse {
	out := make([]CapUse, 0, len(meters))
	for _, m := range meters {
		out = append(out, CapUse{Provider: m.Provider, Kind: m.Kind, Period: m.Period, Models: m.Models,
			Used: m.Used, Limit: m.Limit, Raised: m.Raised, Reached: m.Used >= m.Limit, ResetsAt: timePtr(m.ResetsAt)})
	}
	return out
}

func buildQuotaReport(snaps []quota.Snapshot, now time.Time) QuotaReport {
	rep := QuotaReport{GeneratedAt: now.UTC(), Credentials: make([]QuotaCredential, 0, len(snaps))}
	for _, s := range snaps {
		c := QuotaCredential{
			Provider:      s.Provider,
			Credential:    s.Credential,
			Upstream:      s.Upstream,
			Kind:          "subscription",
			ObservedAt:    timePtr(s.ObservedAt),
			PolledAt:      timePtr(s.PolledAt),
			Error:         s.Err,
			Limiting:      s.Limiting,
			BalanceUSD:    s.Balance,
			UsageTodayUSD: s.UsageToday,
			UsageMonthUSD: s.UsageMonth,
			Windows:       make([]QuotaWindow, 0, len(s.Windows)),
		}
		if s.Metered {
			c.Kind = "metered"
		} else if !s.ObservedAt.IsZero() {
			c.Stale = now.Sub(s.ObservedAt) > quota.StaleAfter
		}
		for _, win := range s.Windows {
			qw := QuotaWindow{Name: win.Name, Status: win.Status, ResetsAt: timePtr(win.ResetAt), Expired: win.Expired(now)}
			if !qw.Expired {
				used := clamp01(win.Utilization)
				left := 1 - used
				qw.Used, qw.Remaining = &used, &left
				if win.Limit > 0 {
					limit, rem := win.Limit, win.Remaining
					qw.LimitUSD, qw.RemainingUSD = &limit, &rem
				}
				if rep.Headline == nil || used > rep.Headline.Used ||
					(used == rep.Headline.Used && win.Name == s.Limiting) {
					rep.Headline = &QuotaHeadline{
						Provider: s.Provider, Credential: s.Credential, Window: win.Name,
						Used: used, Remaining: left, ResetsAt: qw.ResetsAt,
					}
				}
			}
			c.Windows = append(c.Windows, qw)
		}
		rep.Credentials = append(rep.Credentials, c)
	}
	return rep
}

func timePtr(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	u := t.UTC()
	return &u
}

func clamp01(v float64) float64 {
	switch {
	case v < 0:
		return 0
	case v > 1:
		return 1
	}
	return v
}
