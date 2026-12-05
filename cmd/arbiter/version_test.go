package main

import (
	"runtime/debug"
	"testing"
)

// buildVersion reads runtime/debug.ReadBuildInfo, which only carries VCS
// settings when the test binary itself was built from within a git
// checkout via `go build`/`go test` in module mode (true for this repo's
// devenv, but not guaranteed for every CI/build environment). So this test
// asserts the function never panics and degrades to zero values instead of
// asserting specific non-empty content — the real "does it actually pick up
// vcs.revision" check is the manual smoke test recorded in PICKUP.md, since
// there's no clean way to fake build-time VCS stamps from inside a test.
func TestBuildVersionDoesNotPanic(t *testing.T) {
	revision, modified, buildTime := buildVersion()
	t.Logf("revision=%q modified=%v buildTime=%v", revision, modified, buildTime)
	if len(revision) > 12 {
		t.Errorf("revision %q longer than the 12-char cap", revision)
	}
}

// The link-time fallback (Nix builds have no .git) must apply when Go's own
// VCS stamp is absent, and be truncated like it.
func TestBuildVersionLinkTimeFallback(t *testing.T) {
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, s := range info.Settings {
			if s.Key == "vcs.revision" && s.Value != "" {
				t.Skip("binary carries a Go VCS stamp; fallback not reachable")
			}
		}
	}
	defer func(r, m, ts string) { vcsRevision, vcsModified, vcsTime = r, m, ts }(vcsRevision, vcsModified, vcsTime)
	vcsRevision = "0123456789abcdef0123456789abcdef01234567"
	vcsModified = "true"
	vcsTime = "2026-10-08T09:48:00Z"

	revision, modified, buildTime := buildVersion()
	if revision != "0123456789ab" || !modified || buildTime.IsZero() {
		t.Errorf("got revision=%q modified=%v buildTime=%v", revision, modified, buildTime)
	}
}
