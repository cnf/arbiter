package main

import (
	"runtime/debug"
	"time"
)

// Link-time VCS stamp, set with -ldflags "-X main.vcsRevision=..." by builds
// that have no .git to stamp from (the Nix flake builds from a store copy of
// the source, so Go's own vcs.* settings are absent). vcsModified is "true"
// for a dirty tree; vcsTime is RFC 3339. Empty means not provided.
var (
	vcsRevision string
	vcsModified string
	vcsTime     string
)

// buildVersion reads the VCS stamp Go's toolchain embeds automatically (as
// of Go 1.18, for a `go build` run inside a git checkout — no ldflags, no
// build step of our own) so a running binary can say which commit it is, not
// just that it started. When that stamp is absent it falls back to the
// link-time vcs* variables above. revision is truncated to a short hash: full 40-char
// SHAs are precise but unreadable in a log line, and `git log --oneline`
// already trained the eye on 7-12 characters elsewhere in this repo's own
// tooling. modified is true when the tree had uncommitted changes at build
// time — worth surfacing, since "which commit" is a different question from
// "was it exactly that commit's code". Not read at package init: a `go test`
// binary and other non-`go build` invocations may not carry VCS settings, so
// this fails soft (empty fields) rather than panicking main before it can
// even load the config.
// versionLabel renders the build identity for display in the same shape the
// Nix flake gives the package version: git-<rev>[-dirty][-<YYYYMMDD>]. Empty
// when there is no stamp.
func versionLabel(revision string, modified bool, buildTime time.Time) string {
	if revision == "" {
		return ""
	}
	if len(revision) > 7 {
		revision = revision[:7]
	}
	v := "git-" + revision
	if modified {
		v += "-dirty"
	}
	if !buildTime.IsZero() {
		v += "-" + buildTime.UTC().Format("20060102")
	}
	return v
}

func buildVersion() (revision string, modified bool, buildTime time.Time) {
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, s := range info.Settings {
			switch s.Key {
			case "vcs.revision":
				revision = s.Value
			case "vcs.modified":
				modified = s.Value == "true"
			case "vcs.time":
				buildTime, _ = time.Parse(time.RFC3339, s.Value)
			}
		}
	}
	if revision == "" {
		revision = vcsRevision
		modified = vcsModified == "true"
		buildTime, _ = time.Parse(time.RFC3339, vcsTime)
	}
	if len(revision) > 12 {
		revision = revision[:12]
	}
	return revision, modified, buildTime
}
