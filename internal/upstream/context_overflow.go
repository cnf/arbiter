package upstream

import (
	"bytes"
	"net/http"
)

// overflowMarkers are the phrasings upstreams use to refuse a prompt longer
// than the model's context window (#98), lowercased:
//
//   - OpenAI and compatibles (OpenRouter, vLLM): code context_length_exceeded,
//     "This model's maximum context length is N tokens"
//   - Anthropic: "prompt is too long: N tokens > M maximum"
//   - Gemini: "The input token count (N) exceeds the maximum number of tokens
//     allowed (M)"
//
// Each names the context or the prompt, not the output, so an over-large
// max_tokens refusal ("max_tokens is too large") is not mistaken for one.
var overflowMarkers = [][]byte{
	[]byte("context_length_exceeded"),
	[]byte("context_window_exceeded"),
	[]byte("maximum context length"),
	[]byte("context length"),
	[]byte("context window"),
	[]byte("prompt is too long"),
	[]byte("input is too long"),
	[]byte("input token count"),
}

// contextOverflow reports whether an error response is the upstream refusing
// a prompt that does not fit its context window. These come back as a 400
// (413 or 422 on some servers), never as a 429 or a 5xx.
func contextOverflow(status int, body []byte) bool {
	switch status {
	case http.StatusBadRequest, http.StatusRequestEntityTooLarge, http.StatusUnprocessableEntity:
	default:
		return false
	}
	lower := bytes.ToLower(body)
	for _, m := range overflowMarkers {
		if bytes.Contains(lower, m) {
			return true
		}
	}
	return false
}
