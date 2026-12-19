package ui

import (
	"bytes"
	"encoding/json"
	"sort"
	"strings"

	"github.com/cnf/arbiter/internal/store"
)

// jsonTok is one run of a rendered JSON document (#119): a classed token for
// syntax colouring, or the open/close of a linked node — a part of the JSON
// that is one stored block, which the page links to where that block shows in
// the transcript. Text is raw; the template escapes it.
type jsonTok struct {
	Class string // "k" key, "s" string, "n" number, "b" true/false/null, "gap" a not-stored placeholder, "" punctuation and whitespace
	Text  string

	Open  *jsonLink
	Close bool
}

// jsonLink is what one linked node points at: the stored block (by content
// hash, the key the inspector's elements carry too) and the turn it entered
// the conversation on.
type jsonLink struct {
	Hash string
	// Origin is the request id of the turn that first carried the block;
	// Here is true when that is the request being shown.
	Origin int64
	Here   bool
	// Seq is the origin turn's number, 0 when Here or unknown.
	Seq int
	// Alt is the hash of the same block in the other view (client original
	// vs after guardrails) when a guardrail rewrote it: the inspector shows
	// the after-guardrails form, so without it a rewritten block would link
	// nowhere from the client-original JSON.
	Alt string
}

// linker decides which parts of an encoded request are which stored block.
// The encoders reshape the conversation per wire (an OpenAI tool result is
// its own message, a Responses call its own item), so blocks are found by
// what identifies them in every format rather than by position: tool calls and
// results by their call id, tool definitions by name, text by its exact body.
type linker struct {
	byText map[string]*jsonLink
	byCall map[string]*jsonLink // tool_use id
	byRes  map[string]*jsonLink // tool_result for_id
	byTool map[string]*jsonLink // tool_def name
}

// textKeys are the keys whose string value is a block's text on some wire.
// Matching only under them keeps a short body ("ok") from claiming a role or
// type value that happens to read the same.
var textKeys = map[string]bool{"text": true, "thinking": true, "content": true, "instructions": true, "system": true, "output": true}

// link finds the block a JSON value is, if any. key is the value's own key,
// or for an array element the array's key. An object is linked as a whole
// when it is one block (a content part, a tool call or result), so hovering
// anywhere in it finds the block; a bare string only when nothing above it
// was.
func (l *linker) link(v interface{}, key string) *jsonLink {
	switch x := v.(type) {
	case string:
		if textKeys[key] {
			return l.byText[x]
		}
	case map[string]interface{}:
		if key == "tools" {
			name, _ := x["name"].(string)
			if fn, ok := x["function"].(map[string]interface{}); ok && name == "" {
				name, _ = fn["name"].(string)
			}
			return l.byTool[name]
		}
		str := func(k string) string { s, _ := x[k].(string); return s }
		typ := str("type")
		switch {
		case str("tool_use_id") != "":
			return l.byRes[str("tool_use_id")]
		case str("tool_call_id") != "":
			return l.byRes[str("tool_call_id")]
		case str("call_id") != "" && strings.HasSuffix(typ, "_output"):
			return l.byRes[str("call_id")]
		case str("call_id") != "":
			return l.byCall[str("call_id")]
		}
		if hit := l.byCall[str("id")]; hit != nil && str("id") != "" {
			return hit
		}
		for _, k := range []string{"text", "thinking"} {
			if s := str(k); s != "" {
				if hit := l.byText[s]; hit != nil {
					return hit
				}
			}
		}
	}
	return nil
}

// newLinker indexes a request's blocks by what identifies them on the wire.
// origin maps a block hash to the request that first carried it and seq maps
// that request to its turn number; a block with no known origin is still
// linked (to this request), since the inspector may show it.
func newLinker(blocks []store.ContentBlock, here int64, origin map[string]int64, seq map[int64]int, alt map[string]string) *linker {
	l := &linker{byText: map[string]*jsonLink{}, byCall: map[string]*jsonLink{}, byRes: map[string]*jsonLink{}, byTool: map[string]*jsonLink{}}
	for _, b := range blocks {
		if !b.Captured {
			continue
		}
		at, ok := origin[b.Hash]
		if !ok {
			at = here
		}
		link := &jsonLink{Hash: b.Hash, Origin: at, Here: at == here, Alt: alt[b.Hash]}
		if !link.Here {
			link.Seq = seq[at]
		}
		switch b.BlockType {
		case "text", "thinking":
			if b.Body != "" {
				l.byText[b.Body] = link
			}
		case "tool_use":
			if id := parseToolCall(b.Body).ID; id != "" {
				l.byCall[id] = link
			}
		case "tool_result":
			if id := parseToolResult(b.Body).ForID; id != "" {
				l.byRes[id] = link
			}
		case "tool_def":
			if name := parseToolDef(b.Body).Name; name != "" {
				l.byTool[name] = link
			}
		}
	}
	return l
}

// renderJSON writes v as two-space indented JSON with sorted keys (what
// json.MarshalIndent writes for a decoded value), as classed tokens with each
// linked part wrapped in an Open/Close pair. A linked node's descendants are
// not linked again: a tool call's arguments belong to the call.
func renderJSON(v interface{}, l *linker) []jsonTok {
	r := jsonRenderer{l: l}
	r.value(v, "", 0, false)
	return r.out
}

type jsonRenderer struct {
	l   *linker
	out []jsonTok
}

func (r *jsonRenderer) plain(s string) {
	if n := len(r.out); n > 0 && r.out[n-1].Class == "" && r.out[n-1].Open == nil && !r.out[n-1].Close {
		r.out[n-1].Text += s
		return
	}
	r.out = append(r.out, jsonTok{Text: s})
}

func (r *jsonRenderer) value(v interface{}, key string, depth int, linked bool) {
	var link *jsonLink
	if !linked && r.l != nil && depth > 0 {
		link = r.l.link(v, key)
	}
	if link != nil {
		r.out = append(r.out, jsonTok{Open: link})
		linked = true
	}
	indent := func(d int) string { return "\n" + strings.Repeat("  ", d) }
	switch x := v.(type) {
	case map[string]interface{}:
		if len(x) == 0 {
			r.plain("{}")
			break
		}
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		r.plain("{")
		for i, k := range keys {
			r.plain(indent(depth + 1))
			r.out = append(r.out, jsonTok{Class: "k", Text: quote(k)})
			r.plain(": ")
			r.value(x[k], k, depth+1, linked)
			if i < len(keys)-1 {
				r.plain(",")
			}
		}
		r.plain(indent(depth) + "}")
	case []interface{}:
		if len(x) == 0 {
			r.plain("[]")
			break
		}
		r.plain("[")
		for i, e := range x {
			r.plain(indent(depth + 1))
			r.value(e, key, depth+1, linked)
			if i < len(x)-1 {
				r.plain(",")
			}
		}
		r.plain(indent(depth) + "]")
	case string:
		class := "s"
		if strings.HasPrefix(x, store.NotStored) {
			class = "gap"
		}
		r.out = append(r.out, jsonTok{Class: class, Text: quote(x)})
	case nil:
		r.out = append(r.out, jsonTok{Class: "b", Text: "null"})
	case bool:
		t := "false"
		if x {
			t = "true"
		}
		r.out = append(r.out, jsonTok{Class: "b", Text: t})
	default: // float64 from a decode
		b, _ := json.Marshal(x)
		r.out = append(r.out, jsonTok{Class: "n", Text: string(b)})
	}
	if link != nil {
		r.out = append(r.out, jsonTok{Close: true})
	}
}

// quote is json.Marshal for a string without HTML escaping, so "<not
// stored…>" reads as written (the template escapes it for the page).
func quote(s string) string {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s)
	return strings.TrimSuffix(buf.String(), "\n")
}

// splitNewlineEscapes splits a JSON string token at its \n escapes, so the
// JSON view's wrap mode can break the line there. A \\ is an escaped
// backslash, so the n after it is a plain letter, not a newline. The pieces
// keep everything but the \n escapes themselves; the template escapes them.
func splitNewlineEscapes(tok string) []string {
	var out []string
	start := 0
	for i := 0; i < len(tok); i++ {
		if tok[i] != '\\' || i+1 >= len(tok) {
			continue
		}
		if tok[i+1] == 'n' {
			out = append(out, tok[start:i])
			start = i + 2
		}
		i++ // skip the escaped character, whatever it is
	}
	return append(out, tok[start:])
}
