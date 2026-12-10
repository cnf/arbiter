package ui

import (
	"strings"

	"github.com/cnf/arbiter/internal/store"
)

// contextUsageView is one request's input broken down by what it is made of
// (#51): the whole resent conversation, not just the newest message.
//
// Tokens per category are an estimate: Arbiter has no tokenizer (see
// ToolDefsBytes), so each category's share of the captured bytes is scaled to
// the prompt size the upstream reported. The total is real; the split is not.
type contextUsageView struct {
	TotalTokens int64
	TotalBytes  int
	Rows        []contextUsageRow
	// Uncaptured counts blocks referenced without a body (images, documents):
	// they are in the prompt but have no byte size to share by.
	Uncaptured int
}

type contextUsageRow struct {
	Label  string
	Class  string // CSS suffix: the label without spaces
	Blocks int
	Bytes  int
	Tokens int64
	Share  float64 // 0..1 of TotalBytes
}

// contextCategories is the display order. Anything that matches none of them
// (a role a future wire adds) lands in "other" rather than vanishing.
var contextCategories = []string{"system", "tool definitions", "user", "assistant", "tool calls", "tool results", "other"}

func contextCategory(p store.ContextPart) string {
	switch {
	case p.BlockType == "tool_def":
		return "tool definitions"
	case p.BlockType == "tool_use":
		return "tool calls"
	case p.BlockType == "tool_result":
		return "tool results"
	case p.Role == "system":
		return "system"
	case p.Role == "user":
		return "user"
	case p.Role == "assistant":
		return "assistant"
	}
	return "other"
}

// promptTokens is the request's real prompt size. Anthropic reports
// input_tokens excluding cache reads and writes; the OpenAI wire's
// prompt_tokens already includes cached tokens. Which one a row holds depends
// on the upstream provider's wire, not the client's, so it is looked up from
// the live config; a provider no longer in config falls back to "cache reads
// larger than input means they were reported separately".
func promptTokens(providerType string, input, cacheRead, cacheWrite int64) int64 {
	switch providerType {
	case "anthropic":
		return input + cacheRead + cacheWrite
	case "":
		if cacheRead > input {
			return input + cacheRead + cacheWrite
		}
	}
	return input
}

// buildContextUsage returns nil when there is nothing honest to show: no
// captured bytes, or no reported prompt size to scale them to.
func buildContextUsage(parts []store.ContextPart, total int64) *contextUsageView {
	if total <= 0 || len(parts) == 0 {
		return nil
	}
	v := &contextUsageView{TotalTokens: total}
	byCat := make(map[string]*contextUsageRow, len(contextCategories))
	for _, p := range parts {
		v.Uncaptured += p.Uncaptured
		if p.Bytes == 0 {
			continue
		}
		cat := contextCategory(p)
		r := byCat[cat]
		if r == nil {
			r = &contextUsageRow{Label: cat, Class: strings.ReplaceAll(cat, " ", "-")}
			byCat[cat] = r
		}
		r.Blocks += p.Blocks - p.Uncaptured
		r.Bytes += int(p.Bytes)
		v.TotalBytes += int(p.Bytes)
	}
	if v.TotalBytes == 0 {
		return nil
	}
	for _, cat := range contextCategories {
		r := byCat[cat]
		if r == nil {
			continue
		}
		r.Share = float64(r.Bytes) / float64(v.TotalBytes)
		r.Tokens = int64(float64(total)*r.Share + 0.5)
		v.Rows = append(v.Rows, *r)
	}
	return v
}
