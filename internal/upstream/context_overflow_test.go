package upstream

import (
	"net/http"
	"testing"
)

// Real refusal bodies (#98). The OpenRouter one is from the live store.
func TestContextOverflowIsRecognised(t *testing.T) {
	for name, tc := range map[string]struct {
		status int
		body   string
		want   bool
	}{
		"openrouter": {400, `{"error":{"message":"This endpoint's maximum context length is 1050000 tokens. However, you requested about 2001512 tokens (67 of text input, 1445 of image input, 2000000 in the output).","code":400}}`, true},
		"openai":     {400, `{"error":{"message":"This model's maximum context length is 128000 tokens. However, your messages resulted in 130000 tokens.","type":"invalid_request_error","code":"context_length_exceeded"}}`, true},
		"anthropic":  {400, `{"type":"error","error":{"type":"invalid_request_error","message":"prompt is too long: 250000 tokens > 200000 maximum"}}`, true},
		"gemini":     {400, `{"error":{"code":400,"message":"The input token count (1200000) exceeds the maximum number of tokens allowed (1048576).","status":"INVALID_ARGUMENT"}}`, true},
		"vllm 413":   {413, `{"message":"context length exceeded"}`, true},
		"output cap": {400, `{"error":{"message":"max_tokens is too large: 300000. This model supports at most 128000 completion tokens"}}`, false},
		"bad tool":   {400, `{"error":{"message":"tools[0].name: string does not match pattern"}}`, false},
		"500":        {500, `{"error":{"message":"maximum context length is 1000 tokens"}}`, false},
	} {
		if got := contextOverflow(tc.status, []byte(tc.body)); got != tc.want {
			t.Errorf("%s: contextOverflow = %v, want %v", name, got, tc.want)
		}
	}
}

func TestOverflowRefusalIsMarked(t *testing.T) {
	body := []byte(`{"error":{"message":"This model's maximum context length is 128000 tokens.","code":"context_length_exceeded"}}`)
	e := upstreamErrorFrom("p", &http.Response{StatusCode: 400, Header: http.Header{}}, body)
	if !e.ContextOverflow || e.StatusCode != 400 {
		t.Errorf("ContextOverflow = %v status = %d, want true 400", e.ContextOverflow, e.StatusCode)
	}
}
