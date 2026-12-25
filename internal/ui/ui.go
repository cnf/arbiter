// Package ui serves Arbiter's admin web UI: a read-only browser over the same
// sqlite event store the JSON /admin/* surface exposes.
//
// It is deliberately not part of internal/http. That package is proxy ingress —
// wire formats, SSE flushing, the request hot path — and the UI shares none of
// it; the UI brings its own embedded asset tree and its own rendering, and its
// dependencies are exactly StatsHandler's: a *store.Reader and a logger.
package ui

import (
	"bytes"
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"fmt"
	stdhtml "html/template"
	"io/fs"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cnf/arbiter/internal/config"
	"github.com/cnf/arbiter/internal/logging"
	"github.com/cnf/arbiter/internal/pipeline"
	"github.com/cnf/arbiter/internal/quota"
	"github.com/cnf/arbiter/internal/router"
	"github.com/cnf/arbiter/internal/store"
	arbitererrors "github.com/cnf/arbiter/pkg/errors"
	"github.com/cnf/arbiter/pkg/types"
)

// assets holds the templates and the static tree. They are embedded rather
// than read from disk so a deployed binary cannot be missing its own UI, and
// so a template that does not parse fails at process start (the template.Must
// in parseTemplates) rather than on the first request in production.
//
//go:embed templates static
var assets embed.FS

// blockPreviewBytes caps how much of one captured block a page renders before
// offering the full text. Captured bodies are client prompts and model output,
// and a single one can be megabytes: rendering it whole makes the page
// unusable rather than merely slow, and the transcript can hold dozens.
const blockPreviewBytes = 8 * 1024

// Handler serves the UI. A nil reader means the event store is disabled
// (storage.path unset); every page then explains that in HTML rather than
// serving the JSON 503 the admin API uses — a browser landing on {"error":…}
// is a dead end, while a fragment request gets a short HTML note because htmx
// is about to swap it into the page.
type Handler struct {
	reader *store.Reader
	logger logging.Logger

	// pages and fragments are built once, in New. Pages need one template set
	// each (see parseTemplates); fragments are rendered from the partials
	// alone.
	pages     map[string]*stdhtml.Template
	fragments map[string]*stdhtml.Template

	// assetsFS is the embedded tree rooted at static/, served by staticHandler.
	assetsFS fs.FS

	// assetVersion changes whenever any embedded asset byte changes, so asset
	// URLs are self-invalidating. An embed.FS reports a zero ModTime, which
	// makes Last-Modified and ETag useless; a content-derived query parameter
	// is the only mechanism available.
	assetVersion string

	// captureContent mirrors storage.capture_content (see
	// pipeline.Pipeline.captureContent) — the UI's own copy rather than a
	// read through the pipeline, since the two packages don't otherwise
	// depend on each other. atomic.Bool because SetCaptureContent is called
	// from a config reload, which runs concurrently with request handling.
	//
	// It exists so the request list can tell "title-gen's parent session
	// couldn't be inferred because nothing was captured to join on" apart
	// from "content was captured and still no parent was found" — the same
	// distinction content.html already draws for one request's own body,
	// extended to the cross-request join piece 1 added. Tier 1 of
	// ParentSessionForTitle (the session_key match) needs no capture at all,
	// so this only changes how a *miss* is explained, never whether a hit is
	// shown.
	captureContent atomic.Bool

	// quota feeds the Overview's quota card (#90); nil hides it.
	quota QuotaSource

	// cooldowns feeds the Models page's cooling marker (#134); nil shows none.
	cooldowns CooldownSource

	// ledger answers which caps (#14) rule a provider out now.
	ledger LedgerSource

	// tracer runs a dry run of a request against the live config (#106);
	// nil hides the dry-run form.
	tracer TraceFunc

	// fastest lists the `select: fastest` groups for the Models page (#137);
	// nil hides that section.
	fastest FastestFunc

	// cfg is the live config, shown read-only by the config page (#77 phase
	// 1). Same reasoning as captureContent: it is written once at wiring
	// time and again on every reload, and read concurrently by request
	// handling, so it needs the same atomic-pointer treatment rather than a
	// plain field. A nil value (only possible before the first SetConfig
	// call) means the page has nothing to show yet.
	cfg atomic.Pointer[config.Config]

	// loaded says which config is live and since when, for the header's
	// Config stat and the config page. Written with cfg.
	loaded atomic.Pointer[configLoad]

	// rejected is the last config load that failed (#107): shown as a banner
	// on every page and in detail on the config page, until a load succeeds.
	// Same concurrency as cfg: written by a reload, read by every render.
	rejected atomic.Pointer[RejectedConfig]

	// shellGen counts changes to the in-memory state the shell shows on
	// every page (the rejected-config banner, the Models nav stat): bumped
	// by SetConfig and SetRejected. shell.js polls with the generation its
	// page was rendered at and gets a 204 until it moves (#113), so a check
	// costs one atomic load and no store query.
	shellGen atomic.Uint64

	// discoveryUnseen is the nav's Discovery "N new" count, kept in memory
	// rather than queried per page load (#113): it changes only when the
	// rollup folds new content in (DiscoveryChanged) or a pattern is marked
	// (DiscoverySetStateHandler), never with the passage of time. -1 means
	// not yet known (or the last count failed), and the next read computes
	// it. discoveryMu serialises recounts so a slow stale one cannot
	// overwrite a newer result.
	discoveryUnseen atomic.Int64
	discoveryMu     sync.Mutex

	// discoveryCache holds the Discovery ledger's expensive query result
	// per parameter combination — see discovery.go's discoveryCache doc
	// comment for why a TTL cache is the right shape here.
	discoveryCache *discoveryCache

	// version is the build identity shown on the Overview, set once at wiring
	// time (see SetVersion). Empty renders as "unknown build".
	version string

	// basePath is admin.base_path (#129): the subpath a reverse proxy serves
	// Arbiter under, "" at the root. Set once at wiring time (see
	// SetBasePath) and read by the templates' base func.
	basePath string
}

// New builds the UI around an already-open Reader. A nil reader is the
// disabled-store case, not an error.
func New(reader *store.Reader, l logging.Logger) *Handler {
	sub, err := fs.Sub(assets, "static")
	if err != nil {
		panic("ui: embedded static tree: " + err.Error())
	}
	h := &Handler{
		reader:         reader,
		logger:         l,
		assetsFS:       sub,
		assetVersion:   versionOf(assets),
		discoveryCache: newDiscoveryCache(),
	}
	fm := h.templateFuncs()
	h.pages, h.fragments = parseTemplates(fm), parsePartials(fm)
	h.discoveryUnseen.Store(-1)
	return h
}

// templateFuncs is funcs plus base, the one helper that reads the handler:
// templates write every URL as {{base}}/admin/ui/..., so a reverse proxy can
// serve the UI under a subpath (#129). Go code builds app paths ("/admin/ui/
// session?…") and leaves the prefix to the template that emits them, so there
// is one place a URL gets its prefix rather than one per builder.
func (h *Handler) templateFuncs() stdhtml.FuncMap {
	fm := make(stdhtml.FuncMap, len(funcs)+1)
	for k, v := range funcs {
		fm[k] = v
	}
	fm["base"] = func() string { return h.basePath }
	return fm
}

// SetCaptureContent records whether storage.capture_content is on, so the
// request list can explain a title-gen line with no resolvable parent
// correctly. Like Pipeline.SetCaptureContent, it is a setter called once at
// wiring time and again on every config reload — capture_content can change
// between wiring and this session's traffic, whereas the request list is
// rendered per-request, so the two write and read at different times and via
// different goroutines. The atomic makes that safe without a mutex.
func (h *Handler) SetCaptureContent(on bool) {
	h.captureContent.Store(on)
}

// SetVersion records the build identity the Overview shows. Called once, before
// the handler serves anything, so it needs no synchronisation.
func (h *Handler) SetVersion(v string) {
	h.version = v
}

// SetBasePath records admin.base_path, the subpath every UI URL is prefixed
// with (#129). Called once, before the handler serves anything, so it needs no
// synchronisation; config validation has already checked its shape.
func (h *Handler) SetBasePath(p string) {
	h.basePath = p
}

// SetConfig records the live config for the read-only config page. Called
// once at wiring time and again on every reload — see cfg's field comment.
func (h *Handler) SetConfig(cfg *config.Config) {
	h.cfg.Store(cfg)
	h.loaded.Store(&configLoad{Epoch: shortEpoch(cfg.Epoch()), At: time.Now().UTC()})
	h.shellGen.Add(1)
}

// QuotaSource is what the Overview reads quota windows from (#90);
// *quota.Tracker in production.
type QuotaSource interface {
	Snapshots() []quota.Snapshot
	// Gen moves whenever Snapshots may return something new, so the
	// Overview's live refresh (#113) can skip re-rendering an unchanged card.
	Gen() uint64
}

// SetQuota installs the quota source. Called once at wiring time; nil (the
// default) hides the quota card.
func (h *Handler) SetQuota(q QuotaSource) {
	h.quota = q
}

// CooldownSource is what the Models page reads cooling providers from (#134);
// *pipeline.CooldownStore in production. An entry is one provider and the
// instant its 429 backoff ends; expired entries are not returned.
type CooldownSource interface {
	Active() []pipeline.Cooling
}

// SetCooldowns installs the cooldown source. Called once at wiring time; nil
// (the default) shows no provider status on the Models page.
func (h *Handler) SetCooldowns(c CooldownSource) {
	h.cooldowns = c
}

// LedgerSource is what the Models page asks which caps (#14) keep requests
// away from a provider now; *pipeline.UsageLedger in production.
type LedgerSource interface {
	Blocked(provider, billing string, own, total types.Budget) *arbitererrors.LimitError
	LimitsReached(provider string, limits []types.RequestLimit) []*arbitererrors.LimitError
	BudgetMeters(provider string, b types.Budget) []pipeline.CapMeter
	LimitMeters(provider string, limits []types.RequestLimit) []pipeline.CapMeter
}

// SetLedger installs the cap source. Called once at wiring time; nil (the
// default) shows no cap markers.
func (h *Handler) SetLedger(l LedgerSource) {
	h.ledger = l
}

// RejectedConfig is a config load that failed (#107): the previous config
// keeps serving, and this says why the new one did not.
type RejectedConfig struct {
	At      time.Time
	Path    string
	Message string
	// Hint is the loader's indentation hint (#109), split out of Message so
	// it can be shown on its own line; empty when there is none.
	Hint string
	// Line is the 1-based line the error is about, 0 when unknown.
	Line int
	// Snippet is a few lines of the file around Line, numbered.
	Snippet []SnippetLine
}

// SnippetLine is one numbered line of a rejected config.
type SnippetLine struct {
	N    int
	Text string
	Hit  bool
}

// NewRejectedConfig describes a failed load of the config at path: raw is
// the file as read (nil if it could not be read), line the located line (0
// if unknown). A few lines around line become the snippet.
func NewRejectedConfig(path string, raw []byte, msg string, line int) *RejectedConfig {
	rc := &RejectedConfig{At: time.Now().UTC(), Path: path, Message: msg, Line: line}
	if i := strings.Index(msg, " — `"); i >= 0 {
		rc.Message, rc.Hint = msg[:i], strings.TrimSpace(msg[i+len(" — "):])
	}
	if line <= 0 || raw == nil {
		return rc
	}
	lines := strings.Split(string(raw), "\n")
	for n := line - 3; n <= line+3; n++ {
		if n < 1 || n > len(lines) {
			continue
		}
		rc.Snippet = append(rc.Snippet, SnippetLine{N: n, Text: lines[n-1], Hit: n == line})
	}
	return rc
}

// SetRejected records (or, with nil, clears) a failed config load.
func (h *Handler) SetRejected(r *RejectedConfig) {
	h.rejected.Store(r)
	h.shellGen.Add(1)
}

// FastestFunc reports how every `select: fastest` group in cfg ranks now
// (#137), from the process-wide latency measurements.
type FastestFunc func(cfg *config.Config) []router.FastestGroup

// SetFastest installs the fastest-group source. Called once at wiring time;
// like the tracer it reads the config it is given, so a reload needs no
// second call. nil (the default) hides the section.
func (h *Handler) SetFastest(f FastestFunc) {
	h.fastest = f
}

// SetTracer installs the dry-run function (#106). Called once at wiring
// time; it builds from whatever config is live when it runs, so a reload
// needs no second call. nil (the default) hides the dry-run form.
func (h *Handler) SetTracer(t TraceFunc) {
	h.tracer = t
}

// versionOf hashes the whole embedded tree. Hashing everything rather than per
// file means adding or editing any asset invalidates every asset URL at once —
// intended: these are a handful of files served immutably, not a CDN.
func versionOf(fsys fs.FS) string {
	sum := sha256.New()
	// WalkDir reports entries in lexical order, so the digest is stable.
	err := fs.WalkDir(fsys, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := fs.ReadFile(fsys, path)
		if err != nil {
			return err
		}
		_, _ = sum.Write([]byte(path))
		_, _ = sum.Write(b)
		return nil
	})
	if err != nil {
		panic("ui: hash embedded assets: " + err.Error())
	}
	return hex.EncodeToString(sum.Sum(nil))[:12]
}

// pageFiles are the page templates, each rendered only inside its own set.
//
// Greenfielded incrementally as of #55: every old page template was deleted
// in the newui rebuild (design/REDESIGN.md, DESIGN.md) — the old admin UI's
// HTML/CSS/JS was ripped out and is being rebuilt page by page, not ported
// incrementally. "sessions" landed first (#52); "session" (the transcript,
// #53) next; "discovery"/"block" (DiscoveryHandler, BlockRequestsHandler)
// landed in #50; "overview" landed in #54.
//
// "requests"/"request" have no template and no longer have handlers either —
// the merged Sessions page (#52) replaced that split, and #54's rip-out removed
// the dead handlers rather than leaving them to 500.
var pageFiles = []string{"sessions", "session", "discovery", "block", "overview", "config", "models", "endpoints"}

// parseTemplates builds one template set per page, each from the layout, every
// partial, and that one page. Go's html/template cannot redefine a block name
// within a single set, so a shared {{define "content"}} per page is only
// reachable with a set per page. Parsing happens here, at construction, so a
// broken template fails at process start and in every test that builds a
// Handler.
func parseTemplates(fm stdhtml.FuncMap) map[string]*stdhtml.Template {
	shared := globFiles("templates/partials/*.html")
	layout := readFile("templates/layout.html")

	out := make(map[string]*stdhtml.Template, len(pageFiles))
	for _, page := range pageFiles {
		src := layout + readFile("templates/pages/"+page+".html")
		for _, s := range shared {
			src += s
		}
		out[page] = stdhtml.Must(stdhtml.New(page).Funcs(fm).Parse(src))
	}
	return out
}

// parsePartials builds the one set the partials are rendered from, for the
// htmx fragment responses. The layout is deliberately absent: a fragment is
// swapped into an existing page and must not carry a second <html> element.
func parsePartials(fm stdhtml.FuncMap) map[string]*stdhtml.Template {
	var src string
	for _, s := range globFiles("templates/partials/*.html") {
		src += s
	}
	return map[string]*stdhtml.Template{
		"fragments": stdhtml.Must(stdhtml.New("fragments").Funcs(fm).Parse(src)),
	}
}

func globFiles(pattern string) []string {
	names, err := fs.Glob(assets, pattern)
	if err != nil {
		panic("ui: glob " + pattern + ": " + err.Error())
	}
	out := make([]string, 0, len(names))
	for _, n := range names {
		out = append(out, readFile(n))
	}
	return out
}

func readFile(name string) string {
	b, err := fs.ReadFile(assets, name)
	if err != nil {
		panic("ui: read " + name + ": " + err.Error())
	}
	return string(b)
}

// fragmentsRequested reports whether htmx made this request.
func fragmentsRequested(r *http.Request) bool {
	return r.Header.Get("HX-Request") == "true"
}

// render writes a view. An htmx request gets just the named fragment; anything
// else gets the whole page, so a fragment's URL is still shareable, a reload
// still works, and the back button needs no bookkeeping. This is the only
// place the two response shapes are distinguished — there is no parallel
// /fragment/… route table.
func (h *Handler) render(w http.ResponseWriter, r *http.Request, page, fragment string, data interface{}) {
	if fragmentsRequested(r) {
		if fragment == "" {
			h.fail(w, r, http.StatusBadRequest, "this URL has no fragment form")
			return
		}
		h.exec(w, r, h.fragments, "fragments", fragment, data)
		return
	}
	h.exec(w, r, h.pages, page, "layout", data)
}

// exec renders one template into a buffer and then writes it, so a failure
// part-way through cannot emit half a page under an already-committed 200.
func (h *Handler) exec(w http.ResponseWriter, r *http.Request, set map[string]*stdhtml.Template, setKey, name string, data interface{}) {
	tpl, ok := set[setKey]
	if !ok {
		h.fail(w, r, http.StatusInternalServerError, "no template set named "+setKey)
		return
	}
	var buf bytes.Buffer
	if err := tpl.ExecuteTemplate(&buf, name, data); err != nil {
		h.logger.LogError(r.Context(), "error", err,
			map[string]interface{}{"phase": "admin_ui_render", "template": name})
		h.fail(w, r, http.StatusInternalServerError, "rendering failed: "+err.Error())
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	// A UI response is never cacheable: it is a live view of a store that a
	// running request may have just changed.
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	if _, err := w.Write(buf.Bytes()); err != nil {
		h.logger.LogError(r.Context(), "warn", err,
			map[string]interface{}{"phase": "admin_ui_write", "template": name})
	}
}

// fail writes an error response as HTML. It does not go through the template
// sets: a renderer failure must not be reported by the renderer.
func (h *Handler) fail(w http.ResponseWriter, r *http.Request, code int, msg string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if !fragmentsRequested(r) {
		w.Header().Set("Cache-Control", "no-store")
	}
	w.WriteHeader(code)
	body := `<p class="error">` + stdhtml.HTMLEscapeString(msg) + `</p>`
	if !fragmentsRequested(r) {
		body = `<!doctype html><meta charset="utf-8"><title>Arbiter</title>` +
			`<link rel="stylesheet" href="` + h.basePath + `/admin/ui/static/app.css"><body class="fail"><h1>` +
			fmt.Sprint(code) + `</h1>` + body + `</body>`
	}
	if _, err := w.Write([]byte(body)); err != nil {
		h.logger.LogError(r.Context(), "warn", err, map[string]interface{}{"phase": "admin_ui_write_error"})
	}
}

// storeDisabled reports the disabled-store case, having already written the
// response for it: a 503 carrying a short HTML note for a fragment request,
// otherwise nothing (the caller renders its page with Base.StoreDisabled set,
// which the layout turns into a banner). Returns true when it handled the
// request.
func (h *Handler) storeDisabled(w http.ResponseWriter, r *http.Request) bool {
	if h.reader == nil && fragmentsRequested(r) {
		h.fail(w, r, http.StatusServiceUnavailable, storeDisabledNote)
		return true
	}
	return h.reader == nil
}

// storeDisabledNote is the one wording for "there is nothing to read", used by
// both the banner and the fragment note so they cannot drift.
const storeDisabledNote = "the event store is disabled: set storage.path in the config to record and browse requests"

// disabledReason returns the banner text only in the disabled case, so an
// enabled store renders no banner at all.
func disabledReason(disabled bool) string {
	if !disabled {
		return ""
	}
	return storeDisabledNote
}

// viewBase is carried by every page's view: what the layout needs for its
// chrome, plus the store-disabled state so any page can explain itself.
type viewBase struct {
	Title               string
	Nav                 []navItem
	Active              string
	AssetVersion        string
	Version             string
	StoreDisabled       bool
	StoreDisabledReason string
	// Rejected is the last failed config load, if any (#107).
	Rejected *RejectedConfig
	// ConfigStat is the header's Config entry.
	ConfigStat configStat
	// ShellGen is the shell-state generation this page was rendered at;
	// shell.js polls from it (#113).
	ShellGen uint64
}

// navItem is one entry in the header navigation.
//
// Stat/Unit is the "live" glanceable value shown beneath the label
// (`OVERVIEW → $18/24h`, `SESSIONS → 3 active`, `DISCOVERY → 2 gaps`) — the
// shell's settled design per DESIGN.md's "App chrome" section. It is the same
// placeholder-but-intentional value the accepted mockups carry, not a live
// query: see design/REDESIGN.md §8 item 5.
type navItem struct {
	// Key names the stat for scripts that refresh it (data-nav-stat).
	Key    string
	Name   string
	Href   string
	Stat   string
	Unit   string
	ErrVal bool
	// StatHref, when set, makes the stat value (and the nav label) link to a
	// view of exactly what it counts rather than to the plain destination.
	StatHref string
}

// base builds the common view state for a page.
//
// Three nav items — Overview, Sessions, Discovery — matching the accepted
// shell mockups (transcript-D-merged.html, f3-overview-styled.html), plus
// Models, added after the mockups. Sessions
// already covers what used to be a separate Requests page (#52).
//
// All three stats are real queries: Sessions' active count, Overview's 24h
// spend, and Discovery's unseen-pattern count, following #54's "real or
// absent" rule for the other two — the mockup's "$18/24h"/"2 gaps" were
// placeholders that are no longer needed once every stat has a query.
func (h *Handler) base(ctx context.Context, active string) viewBase {
	// Read the generation before the state it covers: a change landing in
	// between then shows as a newer generation on the next poll, never as
	// a stale page that claims to be current.
	gen := h.shellGen.Load()
	sessionsStat := "—"
	if h.reader != nil {
		n, err := h.reader.ActiveSessionCount(ctx)
		if err != nil {
			h.logger.LogError(ctx, "warn", err, map[string]interface{}{"phase": "admin_ui_nav_active_sessions"})
		} else {
			sessionsStat = strconv.FormatInt(n, 10)
		}
	}
	overviewStat, overviewUnit := "—", ""
	if cost, ok := h.overviewCostFor24h(ctx); ok {
		overviewStat, overviewUnit = cost, "/24h"
	}
	endpointsStat := "—"
	if n, ok := h.endpointsCallsFor24h(ctx); ok {
		endpointsStat = n
	}
	discoveryStat, discoveryErrVal := "—", false
	if n, ok := h.discoveryCount(ctx); ok {
		discoveryStat = strconv.FormatInt(n, 10)
		discoveryErrVal = n > 0
	}
	return viewBase{
		Nav: []navItem{
			{Name: "Overview", Key: "overview", Href: "/admin/ui/overview", Stat: overviewStat, Unit: overviewUnit},
			{Name: "Sessions", Key: "sessions", Href: "/admin/ui/sessions", Stat: sessionsStat, Unit: "active"},
			{Name: "Discovery", Key: "discovery", Href: "/admin/ui/content/repeated", Stat: discoveryStat, Unit: "new", ErrVal: discoveryErrVal,
				StatHref: "/admin/ui/content/repeated?unseen=1"},
			// Models reads the config, not the store, so its stat is always
			// available: how many models the providers declare.
			{Name: "Models", Key: "models", Href: "/admin/ui/models", Stat: strconv.Itoa(configuredModelCount(h.cfg.Load())), Unit: "declared"},
			// Endpoints (#127): the one-shot calls (embeddings, rerank), which
			// have no session lane. Its stat is their count over the last day.
			{Name: "Endpoints", Key: "endpoints", Href: "/admin/ui/endpoints", Stat: endpointsStat, Unit: "/24h"},
		},
		Active:        active,
		Rejected:      h.rejected.Load(),
		ConfigStat:    h.configStat(time.Now()),
		ShellGen:      gen,
		AssetVersion:  h.assetVersion,
		Version:       h.version,
		StoreDisabled: h.reader == nil,
		// The reason string is set here rather than in the template so the
		// banner and the fragment note cannot drift apart.
		StoreDisabledReason: disabledReason(h.reader == nil),
	}
}
