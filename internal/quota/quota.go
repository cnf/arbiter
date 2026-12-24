// Package quota tracks subscription quota windows (#90): how much of a
// provider's rolling 5-hour / weekly allowance is used, and when it resets.
// It also tracks OpenRouter's metered credit (#97, see openrouter.go) and
// OpenAI's API spend (see openai.go), and OpenCode's Go windows and prepaid
// balance (see opencode.go).
//
// The numbers are Anthropic's own (the anthropic-ratelimit-unified-* response
// headers), read second-hand from CLIProxyAPI, which keeps the latest values
// per credential from the traffic it serves. Arbiter never sends a request
// upstream just to learn them: the snapshot is only as fresh as the last real
// request, and it says so (ObservedAt).
package quota

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Window is one quota window of one credential.
type Window struct {
	Name        string    // as Anthropic names it: "5h", "7d", ...
	Utilization float64   // 0..1
	Status      string    // "allowed", "allowed_warning", "rejected"
	ResetAt     time.Time // zero when not reported
	// Limit and Remaining are the window's size and what is left, in USD,
	// for a metered credit limit (OpenRouter, #97). 0 for subscription windows.
	Limit     float64
	Remaining float64
}

// Expired reports that the window has reset since it was observed, so its
// utilization no longer describes it.
func (w Window) Expired(now time.Time) bool {
	return !w.ResetAt.IsZero() && now.After(w.ResetAt)
}

// Snapshot is the quota state of one credential behind a provider.
type Snapshot struct {
	Provider   string
	Credential string
	// Upstream is who the credential is with, as the source names it
	// (CLIProxyAPI: "claude", "codex", "gemini", ...).
	Upstream string
	// ObservedAt is when the upstream last reported these values — the time
	// of the last real request through that credential.
	ObservedAt time.Time
	// PolledAt is when Arbiter last read them from the source.
	PolledAt time.Time
	Windows  []Window
	// Limiting is the window Anthropic says is currently the binding one
	// ("five_hour" → "5h"), "" when not reported.
	Limiting string
	// Err is the last poll's failure, "" when it succeeded.
	Err string

	// Metered marks pay-per-use credit (OpenRouter, #97) rather than a
	// subscription window: shown as dollars, labelled as metered credit.
	Metered bool
	// Live marks subscription windows read from the account itself at each
	// poll (OpenCode Go), so ObservedAt is the poll time and not the last
	// request through the credential.
	Live bool
	// Balance is the account's remaining credit in USD; nil when not read.
	Balance *float64
	// UsageToday is the key's spend so far this UTC day in USD; nil when
	// not reported.
	UsageToday *float64
	// UsageMonth is the spend so far this UTC month in USD (OpenAI); nil when
	// not reported.
	UsageMonth *float64
}

// Source is one provider's quota source.
type Source struct {
	Provider string
	// Kind picks the reader: SourceCLIProxyAPI (the default),
	// SourceOpenRouter, SourceOpenAI, SourceOpenCodeGo or
	// SourceOpenCodeZen.
	Kind string
	URL  string
	// ManagementKey is CLIProxyAPI's management key, OpenAI's Admin API key,
	// or an OpenCode key with billing read access.
	ManagementKey string
	// APIKey is the provider's own key (OpenRouter: GET /key and /credits;
	// OpenCode Go: its usage windows).
	APIKey    string
	PollEvery time.Duration
}

// Source kinds.
const (
	SourceCLIProxyAPI = "cliproxyapi"
	SourceOpenRouter  = "openrouter"
	SourceOpenAI      = "openai"
	SourceOpenCodeGo  = "opencode_go"
	SourceOpenCodeZen = "opencode_zen"
)

// DefaultPollEvery applies when a source sets no interval. Polling reads the
// source's memory only, so a short interval costs nothing upstream.
const DefaultPollEvery = time.Minute

// StaleAfter is the age beyond which the Overview flags a reading stale
// ("no traffic for a while"). It is a display hint only: routing does not
// treat an aged reading as unknown, because utilisation only moves when a
// request goes through the credential — and that request refreshes
// ObservedAt. An aged reading for a window that has not reset is therefore
// still the last word on that window (#90).
const StaleAfter = time.Hour

// Tracker polls the configured sources and keeps their latest snapshots.
// Created once per process; Configure is called again on every reload.
type Tracker struct {
	client *http.Client

	mu        sync.Mutex
	snapshots map[string][]Snapshot // by provider
	// gen counts snapshot changes (every poll result, good or failed, and
	// every reconfigure), so a reader can tell "anything new?" without
	// copying the snapshots. Read under mu.
	gen     uint64
	stop    context.CancelFunc
	onError func(provider string, err error)
	// onSample, when set, is told every snapshot that polled successfully so
	// the caller can persist it (#133). Called with the snapshots as they are
	// kept (PolledAt filled in). The tracker itself never touches a store.
	onSample func([]Snapshot)
}

// NewTracker returns an idle tracker. onError (may be nil) is told about
// failed polls.
func NewTracker(onError func(provider string, err error)) *Tracker {
	return &Tracker{
		client:    &http.Client{Timeout: 10 * time.Second},
		snapshots: map[string][]Snapshot{},
		onError:   onError,
	}
}

// Configure replaces the polled sources: the previous pollers stop, one
// goroutine per source starts (polling immediately, then every PollEvery).
// Snapshots of providers no longer configured are dropped.
func (t *Tracker) Configure(sources []Source) {
	t.mu.Lock()
	if t.stop != nil {
		t.stop()
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.stop = cancel
	keep := map[string][]Snapshot{}
	for _, s := range sources {
		if snap, ok := t.snapshots[s.Provider]; ok {
			keep[s.Provider] = snap
		}
	}
	t.snapshots = keep
	t.gen++
	t.mu.Unlock()

	for _, s := range sources {
		if s.PollEvery <= 0 {
			s.PollEvery = DefaultPollEvery
		}
		go t.run(ctx, s)
	}
}

// Stop ends all polling.
func (t *Tracker) Stop() { t.Configure(nil) }

// Snapshots returns every credential's latest snapshot, ordered by provider
// then credential.
func (t *Tracker) Snapshots() []Snapshot {
	t.mu.Lock()
	defer t.mu.Unlock()
	var out []Snapshot
	for _, snaps := range t.snapshots {
		out = append(out, snaps...)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Provider != out[j].Provider {
			return out[i].Provider < out[j].Provider
		}
		return out[i].Credential < out[j].Credential
	})
	return out
}

// Gen is a counter that moves whenever Snapshots' result may have changed.
func (t *Tracker) Gen() uint64 {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.gen
}

// WindowUtilization reports how much of the named window is used (0..1) for
// provider, as the fullest credential's reading: when several credentials sit
// behind one provider, the most-used window is the binding one (#90).
//
// ok=false means "no evidence": no credential reports a reading for the
// window, or the window has reset since it was observed (the reading then
// describes a period that is over, so the new window is empty). An aged
// reading still counts: utilisation only moves when traffic goes through the
// credential, and that traffic refreshes ObservedAt, so nothing but traffic
// can have moved it since. Metered credit (OpenRouter) is not a subscription
// window and is ignored.
//
// A caller deciding whether to route on this must treat ok=false as "no
// reason to block", never as "full": skipping on unknown stops the traffic
// that is the only thing able to refresh the reading.
func (t *Tracker) WindowUtilization(provider, window string) (float64, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	now := time.Now()
	worst, found := 0.0, false
	for _, s := range t.snapshots[provider] {
		if s.Metered || s.ObservedAt.IsZero() {
			continue
		}
		for _, w := range s.Windows {
			if w.Name != window || w.Expired(now) {
				continue
			}
			if !found || w.Utilization > worst {
				worst, found = w.Utilization, true
			}
		}
	}
	return worst, found
}

func (t *Tracker) run(ctx context.Context, s Source) {
	tick := time.NewTicker(s.PollEvery)
	defer tick.Stop()
	for {
		t.poll(ctx, s)
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

func (t *Tracker) poll(ctx context.Context, s Source) {
	var snaps []Snapshot
	var err error
	var cpa bool
	switch s.Kind {
	case SourceOpenRouter:
		snaps, err = FetchOpenRouter(ctx, t.client, s.URL, s.APIKey, s.Provider)
	case SourceOpenAI:
		snaps, err = FetchOpenAI(ctx, t.client, s.URL, s.ManagementKey, s.Provider)
	case SourceOpenCodeGo:
		snaps, err = FetchOpenCodeGo(ctx, t.client, s.URL, s.APIKey, s.Provider)
	case SourceOpenCodeZen:
		snaps, err = FetchOpenCodeZen(ctx, t.client, s.URL, s.ManagementKey, s.Provider)
	default:
		cpa = true
		snaps, err = FetchCLIProxyAPI(ctx, t.client, s.URL, s.ManagementKey, s.Provider)
	}
	if ctx.Err() != nil {
		return // reconfigured mid-poll: this source's result is no longer wanted
	}
	now := time.Now()
	t.mu.Lock()
	// Captured under the lock; the recorder itself runs after the unlock (see
	// the deferred call below) so a slow store write cannot stall Snapshot
	// reads.
	rec := t.onSample
	// Both defers run LIFO, so the unlock registered second runs first: the
	// recorder is called with the lock already released.
	defer func() {
		if rec != nil && err == nil {
			rec(append([]Snapshot(nil), snaps...))
		}
	}()
	defer t.mu.Unlock()
	t.gen++
	if err != nil {
		// Keep the last good values, marked with the failure, rather than
		// blanking what is still the best information available.
		prev := t.snapshots[s.Provider]
		if len(prev) == 0 {
			prev = []Snapshot{{Provider: s.Provider}}
		}
		for i := range prev {
			prev[i].Err = err.Error()
		}
		t.snapshots[s.Provider] = prev
		if t.onError != nil {
			t.onError(s.Provider, err)
		}
		return
	}
	if len(snaps) == 0 && cpa {
		// The source is configured and reachable, but CPA reported no quota
		// signals for it (e.g. it restarted and no request has re-seeded its
		// in-memory snapshot). Show the provider as tracked with no data
		// rather than silently dropping it, so a configured-but-idle source
		// is not indistinguishable from no source at all.
		snaps = []Snapshot{{Provider: s.Provider, Upstream: "claude"}}
	}
	for i := range snaps {
		snaps[i].PolledAt = now
	}
	t.snapshots[s.Provider] = snaps
}

// SetSampleRecorder installs f, called with each poll's successful snapshots
// (#133). Nil disables recording. Called once at wiring time.
func (t *Tracker) SetSampleRecorder(f func([]Snapshot)) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.onSample = f
}

// cpaCredential is the part of a CLIProxyAPI credentials entry used here.
type cpaCredential struct {
	Name     string `json:"name"`
	Provider string `json:"provider"`
	Quota    struct {
		ObservedAt time.Time         `json:"observed_at"`
		Signals    map[string]string `json:"signals"`
	} `json:"quota"`
}

// FetchCLIProxyAPI reads CLIProxyAPI's credentials listing and returns a
// snapshot per Claude credential that has quota signals. The listing is
// answered from CPA's memory; it causes no upstream request.
func FetchCLIProxyAPI(ctx context.Context, client *http.Client, baseURL, key, provider string) ([]Snapshot, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(baseURL, "/")+"/v8/management/credentials", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("X-Management-Key", key)
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("cliproxyapi credentials: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, fmt.Errorf("cliproxyapi credentials: read: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("cliproxyapi credentials: HTTP %d", resp.StatusCode)
	}
	var listing struct {
		Files       []cpaCredential `json:"files"`
		Credentials []cpaCredential `json:"credentials"`
	}
	if err := json.Unmarshal(body, &listing); err != nil {
		return nil, fmt.Errorf("cliproxyapi credentials: decode: %w", err)
	}
	var out []Snapshot
	for _, c := range append(listing.Files, listing.Credentials...) {
		if !strings.EqualFold(c.Provider, "claude") || len(c.Quota.Signals) == 0 {
			continue
		}
		snap := parseSignals(c.Quota.Signals)
		snap.Provider = provider
		snap.Credential = c.Name
		snap.Upstream = c.Provider
		snap.ObservedAt = c.Quota.ObservedAt
		out = append(out, snap)
	}
	return out, nil
}

var windowHeader = regexp.MustCompile(`^anthropic-ratelimit-unified-([a-z0-9_]+)-utilization$`)

// parseSignals reads the unified quota windows out of Anthropic's headers.
// Every window that reports a utilization is taken, not only 5h/7d, so a
// window Anthropic adds later shows up without a code change.
func parseSignals(signals map[string]string) Snapshot {
	h := map[string]string{}
	for k, v := range signals {
		h[strings.ToLower(k)] = strings.TrimSpace(v)
	}
	var snap Snapshot
	for k, v := range h {
		m := windowHeader.FindStringSubmatch(k)
		if m == nil {
			continue
		}
		util, err := strconv.ParseFloat(v, 64)
		if err != nil {
			continue
		}
		prefix := "anthropic-ratelimit-unified-" + m[1] + "-"
		w := Window{Name: m[1], Utilization: util, Status: h[prefix+"status"]}
		if sec, err := strconv.ParseInt(h[prefix+"reset"], 10, 64); err == nil {
			w.ResetAt = time.Unix(sec, 0)
		}
		snap.Windows = append(snap.Windows, w)
	}
	sort.Slice(snap.Windows, func(i, j int) bool { return windowOrder(snap.Windows[i].Name) < windowOrder(snap.Windows[j].Name) })
	snap.Limiting = claimWindow(h["anthropic-ratelimit-unified-representative-claim"])
	return snap
}

func windowOrder(name string) string {
	switch name {
	case "5h":
		return "0"
	case "7d":
		return "1"
	}
	return "2" + name
}

// claimWindow maps Anthropic's representative-claim to a window name.
func claimWindow(claim string) string {
	switch claim {
	case "five_hour":
		return "5h"
	case "seven_day":
		return "7d"
	}
	return claim
}
