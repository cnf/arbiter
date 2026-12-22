package ui

import (
	"net/http"
)

// toolDefsView is the newest turn's tool definitions, one row per tool, sized
// by captured bytes — the list behind the session overview's "tools offered"
// card. It answers "which tools is this conversation carrying, and how big is
// each one" for the same prompt the context card describes.
//
// Share is of the offered tools' summed bytes (exact); Tokens is the
// tool-definitions category's estimated token count scaled by that share — the
// caveat the context card already states (Arbiter has no tokenizer, so
// category tokens are the reported prompt size split by byte share).
type toolDefsView struct {
	Total  int
	Bytes  int
	Tokens int64 // estimated tokens for the whole tool-definitions category; 0 when there was no context breakdown
	Rows   []toolDefRow
}

type toolDefRow struct {
	Name   string
	Bytes  int
	Tokens int64
	Share  float64 // 0..1 of the offered tools' summed bytes
}

// DisplayName is the name as rendered: an empty one (a body that is not the
// canonical JSON, or an unnamed schema) is still a row, just named.
func (r toolDefRow) DisplayName() string {
	if r.Name == "" {
		return "(unnamed tool)"
	}
	return r.Name
}

// requestToolDefs reads the newest turn's per-tool sizes, largest first (the
// store query's own order). ctx is the same turn's context breakdown, read
// only for the tool-definitions category's token estimate, so the two cards
// cannot disagree about that category's total. Degrades to nil on failure or
// nothing captured — the section simply doesn't render, like the context card.
func (h *Handler) requestToolDefs(r *http.Request, id int64, ctx *contextUsageView) *toolDefsView {
	parts, err := h.reader.ToolDefsUsage(r.Context(), id)
	if err != nil {
		h.logger.LogError(r.Context(), "warn", err, map[string]interface{}{
			"phase": "admin_ui_transcript_overview_tools", "id": id,
		})
		return nil
	}
	v := &toolDefsView{Total: len(parts)}
	for _, p := range parts {
		v.Bytes += int(p.Bytes)
	}
	if v.Total == 0 || v.Bytes == 0 {
		return nil
	}
	if ctx != nil {
		for _, row := range ctx.Rows {
			if row.Class == "tool-definitions" {
				v.Tokens = row.Tokens
				break
			}
		}
	}
	for _, p := range parts {
		row := toolDefRow{Name: p.Name, Bytes: int(p.Bytes)}
		row.Share = float64(row.Bytes) / float64(v.Bytes)
		if v.Tokens > 0 {
			row.Tokens = int64(float64(v.Tokens)*row.Share + 0.5)
		}
		v.Rows = append(v.Rows, row)
	}
	return v
}
