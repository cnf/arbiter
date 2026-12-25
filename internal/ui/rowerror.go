package ui

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/cnf/arbiter/internal/store"
)

// rowErrorBytes caps the error text on a list row; the inspector has it all.
const rowErrorBytes = 160

// RowError is the transcript list's one-line account of a failed request
// (#140): "HTTP 400 · <message>", or just the status when no text was
// recorded. Empty for a success, and for a client hang-up, which is not a
// failure.
func (t transcriptTurnView) RowError() string {
	if t.StatusCode < 400 || t.StatusCode == store.StatusClientClosed {
		return ""
	}
	out := fmt.Sprintf("HTTP %d", t.StatusCode)
	if msg := errorMessage(t.Error); msg != "" {
		out += " · " + oneLine(msg, rowErrorBytes)
	}
	return out
}

// errorMessage pulls the human part out of a recorded error. An upstream's
// JSON body is reduced to its message; anything else is returned as recorded,
// without the UPSTREAM_ERROR prefix the status already implies.
func errorMessage(raw string) string {
	raw = strings.TrimSpace(strings.TrimPrefix(raw, "UPSTREAM_ERROR:"))
	var body interface{}
	if json.Unmarshal([]byte(raw), &body) != nil {
		return raw
	}
	// Gemini wraps the object in a one-element array.
	if list, ok := body.([]interface{}); ok && len(list) > 0 {
		body = list[0]
	}
	obj, _ := body.(map[string]interface{})
	if inner, ok := obj["error"].(map[string]interface{}); ok {
		obj = inner
	}
	for _, key := range []string{"message", "error"} {
		if s, ok := obj[key].(string); ok && s != "" {
			return s
		}
	}
	return raw
}
