package ui

import (
	"fmt"
	"time"
)

// configLoad identifies the live config: its short epoch and when it was
// loaded, at startup or by a reload.
type configLoad struct {
	Epoch string
	At    time.Time
}

// configStat is the header's Config entry: when the live config was loaded,
// or that the last change to it was rejected.
type configStat struct {
	Stat  string
	Unit  string
	Title string
	Err   bool
}

// configStat reads the state in memory. A rejected change wins over the load
// time: the config on disk is then not the one serving.
func (h *Handler) configStat(now time.Time) configStat {
	if r := h.rejected.Load(); r != nil {
		s := configStat{Stat: "error", Err: true, Title: "last change rejected: " + r.Message}
		if r.Line > 0 {
			s.Unit = fmt.Sprintf("line %d", r.Line)
		}
		return s
	}
	l := h.loaded.Load()
	if l == nil {
		return configStat{Stat: "—", Title: "no config loaded yet"}
	}
	// The time alone for today, the date alone before that; the title has both.
	label := l.At.Format("2006-01-02")
	if label == now.UTC().Format("2006-01-02") {
		label = l.At.Format("15:04")
	}
	return configStat{
		Stat:  label,
		Unit:  "loaded",
		Title: fmt.Sprintf("epoch %s, loaded %s UTC", l.Epoch, l.At.Format("2006-01-02 15:04:05")),
	}
}
