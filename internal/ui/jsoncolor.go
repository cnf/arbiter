package ui

import (
	"strings"

	"github.com/cnf/arbiter/internal/store"
)

// jsonTok is one run of an indented JSON document, classed for syntax
// colouring (#119). Text is raw; the template escapes it.
type jsonTok struct {
	Class string // "k" key, "s" string, "n" number, "b" true/false/null, "gap" a not-stored placeholder, "" punctuation and whitespace
	Text  string
}

// jsonTokens splits well-formed JSON (as indentJSON writes it) into classed
// runs. It is a scanner, not a parser: the input came out of encoding/json, so
// it only has to tell strings, keys, numbers and literals apart.
func jsonTokens(src string) []jsonTok {
	var out []jsonTok
	plain := func(s string) {
		if n := len(out); n > 0 && out[n-1].Class == "" {
			out[n-1].Text += s
			return
		}
		out = append(out, jsonTok{Text: s})
	}
	for i := 0; i < len(src); {
		c := src[i]
		switch {
		case c == '"':
			j := i + 1
			for j < len(src) && src[j] != '"' {
				if src[j] == '\\' {
					j++
				}
				j++
			}
			j++ // closing quote
			if j > len(src) {
				j = len(src)
			}
			s := src[i:j]
			class := "s"
			if k := strings.TrimLeft(src[j:], " \t\n"); strings.HasPrefix(k, ":") {
				class = "k"
			} else if strings.HasPrefix(s, `"`+store.NotStored) {
				class = "gap"
			}
			out = append(out, jsonTok{Class: class, Text: s})
			i = j
		case c == '-' || (c >= '0' && c <= '9'):
			j := i + 1
			for j < len(src) && strings.IndexByte("0123456789.eE+-", src[j]) >= 0 {
				j++
			}
			out = append(out, jsonTok{Class: "n", Text: src[i:j]})
			i = j
		case strings.HasPrefix(src[i:], "true"), strings.HasPrefix(src[i:], "null"):
			out = append(out, jsonTok{Class: "b", Text: src[i : i+4]})
			i += 4
		case strings.HasPrefix(src[i:], "false"):
			out = append(out, jsonTok{Class: "b", Text: "false"})
			i += 5
		default:
			plain(src[i : i+1])
			i++
		}
	}
	return out
}
