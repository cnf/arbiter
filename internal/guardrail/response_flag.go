package guardrail

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/cnf/arbiter/pkg/types"
)

// ReplyFlagger looks at a model's complete reply and reports what the operator
// should see. It cannot change or refuse the reply, so a streamed reply does
// not have to be held back for it, unlike for a PostGuardrail.
type ReplyFlagger interface {
	Name() string
	Flag(reply []types.ContentBlock) []types.ReplyFlag
}

// Where a response_flag guardrail can look.
const (
	flagReasoning = "reasoning"
	flagText      = "text"
	flagToolCalls = "tool_calls"
)

var flagPlaces = []string{flagReasoning, flagText, flagToolCalls}

// ResponseFlagGuardrail marks a request whose reply contains one of its
// phrases (#165).
type ResponseFlagGuardrail struct {
	name    string
	phrases []flagPhrase
	where   []string
}

type flagPhrase struct {
	text string
	re   *regexp.Regexp
}

// NewResponseFlagGuardrail builds the guardrail. An empty where means
// everywhere.
func NewResponseFlagGuardrail(name string, phrases, where []string) (*ResponseFlagGuardrail, error) {
	if len(phrases) == 0 {
		return nil, fmt.Errorf("response_flag guardrail %q: phrases is required", name)
	}
	g := &ResponseFlagGuardrail{name: name, where: where}
	for _, p := range phrases {
		re, err := compilePhrase(p)
		if err != nil {
			return nil, fmt.Errorf("response_flag guardrail %q: %w", name, err)
		}
		g.phrases = append(g.phrases, flagPhrase{text: p, re: re})
	}
	for _, w := range where {
		if !slices.Contains(flagPlaces, w) {
			return nil, fmt.Errorf("response_flag guardrail %q: unknown where %q (want one of %s)", name, w, strings.Join(flagPlaces, ", "))
		}
	}
	if len(where) == 0 {
		g.where = flagPlaces
	}
	return g, nil
}

// compilePhrase matches the phrase anywhere, ignoring case, as whole words, and
// with any whitespace between them. A trailing * accepts any word ending.
func compilePhrase(phrase string) (*regexp.Regexp, error) {
	stem, open := strings.CutSuffix(strings.TrimSpace(phrase), "*")
	words := strings.Fields(stem)
	if len(words) == 0 {
		return nil, fmt.Errorf("empty phrase %q (it would match every reply)", phrase)
	}
	first, last := words[0][0], words[len(words)-1]
	for i, w := range words {
		words[i] = regexp.QuoteMeta(w)
	}
	expr := strings.Join(words, `\s+`)
	// \b only means something next to an ASCII word character.
	if isWordByte(first) {
		expr = `\b` + expr
	}
	if !open && isWordByte(last[len(last)-1]) {
		expr += `\b`
	}
	return regexp.Compile(`(?i)` + expr)
}

func isWordByte(b byte) bool {
	return b == '_' || b >= '0' && b <= '9' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z'
}

func (g *ResponseFlagGuardrail) Name() string { return g.name }

// Flag reports each phrase at most once per place, with its first hit.
func (g *ResponseFlagGuardrail) Flag(reply []types.ContentBlock) []types.ReplyFlag {
	var out []types.ReplyFlag
	seen := map[[2]string]bool{}
	search := func(place, text string) {
		for _, p := range g.phrases {
			key := [2]string{p.text, place}
			if seen[key] {
				continue
			}
			if loc := p.re.FindStringIndex(text); loc != nil {
				seen[key] = true
				out = append(out, types.ReplyFlag{Guardrail: g.name, Phrase: p.text, Place: place, Excerpt: excerpt(text, loc)})
			}
		}
	}
	for _, b := range reply {
		switch {
		case b.Type == "thinking" && slices.Contains(g.where, flagReasoning):
			search("reasoning", b.Text)
		case b.Type == "text" && slices.Contains(g.where, flagText):
			search("text", b.Text)
		case b.Type == "tool_use" && slices.Contains(g.where, flagToolCalls):
			eachString(b.ToolInput, func(s string) { search("tool call "+b.ToolName, s) })
		}
	}
	return out
}

// eachString calls f for every string value in decoded JSON, keys in order.
// The values are searched rather than the JSON text, where a line break is an
// escape and would split a phrase.
func eachString(v interface{}, f func(string)) {
	switch x := v.(type) {
	case string:
		f(x)
	case []interface{}:
		for _, e := range x {
			eachString(e, f)
		}
	case map[string]interface{}:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		for _, k := range keys {
			eachString(x[k], f)
		}
	}
}

// excerptBytes is how much text an excerpt keeps on each side of the hit.
const excerptBytes = 160

// excerpt is the text around loc on one line.
func excerpt(text string, loc []int) string {
	start, end := max(0, loc[0]-excerptBytes), min(len(text), loc[1]+excerptBytes)
	for start > 0 && !utf8.RuneStart(text[start]) {
		start--
	}
	for end < len(text) && !utf8.RuneStart(text[end]) {
		end++
	}
	out := strings.Join(strings.Fields(text[start:end]), " ")
	if start > 0 {
		out = "…" + out
	}
	if end < len(text) {
		out += "…"
	}
	return out
}
