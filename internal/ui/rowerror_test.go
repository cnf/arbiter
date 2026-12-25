package ui

import (
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/cnf/arbiter/internal/store"
)

// The shapes are the ones real upstreams and Arbiter itself have recorded.
func TestErrorMessage(t *testing.T) {
	for name, tc := range map[string]struct{ raw, want string }{
		"openai object":  {"UPSTREAM_ERROR: {\n  \"error\": {\n \"message\": \"Unsupported parameter\", \"code\": \"unsupported_parameter\"}}", "Unsupported parameter"},
		"anthropic":      {`UPSTREAM_ERROR: {"type":"error","error":{"type":"rate_limit_error","message":"slow down"}}`, "slow down"},
		"gemini array":   {`UPSTREAM_ERROR: [{"error":{"code":503,"message":"high demand"}}]`, "high demand"},
		"error string":   {`UPSTREAM_ERROR: {"error":"invalid_token","success":false}`, "invalid_token"},
		"no message":     {`UPSTREAM_ERROR: {"detail":"x"}`, `{"detail":"x"}`},
		"plain upstream": {"UPSTREAM_ERROR: request failed (timeout)", "request failed (timeout)"},
		"arbiter's own":  {"STOP: No route found...", "STOP: No route found..."},
		"empty upstream": {"UPSTREAM_ERROR: ", ""},
		"nothing":        {"", ""},
	} {
		if got := errorMessage(tc.raw); got != tc.want {
			t.Errorf("%s: errorMessage = %q, want %q", name, got, tc.want)
		}
	}
}

// #140: a failed request says so on its list row, without selecting it. The
// user's own text stays, a success and a client hang-up carry no error line,
// and a failed classifier call shows its own.
func TestTranscriptRowShowsError(t *testing.T) {
	now := time.Now().UTC()
	key := "sess-row-error"
	ev := func(trace, kind string, status int, errText string, at int) store.Event {
		return store.Event{TraceID: trace, SessionKey: key, Kind: kind, Provider: "p", Model: "m",
			StatusCode: status, Error: errText, Ts: now.Add(time.Duration(at) * time.Second), LatencyMs: 1,
			Content: &store.CapturedContent{Request: []store.Block{
				{Role: "user", Kind: "text", Body: []byte("question " + trace)}}}}
	}
	h, _ := newSeededHandler(t,
		ev("bad", "client", 400, `UPSTREAM_ERROR: {"error":{"message":"no <b>max_tokens</b> here"}}`, 0),
		ev("down", "client", 502, "UPSTREAM_ERROR: ", 1),
		ev("gone", "client", 499, "context canceled", 2),
		ev("fine", "classifier", 405, "UPSTREAM_ERROR: ", 3),
		ev("fine", "client", 200, "", 4),
	)
	body := serve(t, h, "GET", "/admin/ui/session?key="+key, false).Body.String()

	var got []string
	for _, m := range regexp.MustCompile(`<span class="(row-err[^"]*)">([^<]*)</span>`).FindAllStringSubmatch(body, -1) {
		got = append(got, m[1]+"|"+m[2])
	}
	want := []string{
		"row-err|HTTP 400 · no &lt;b&gt;max_tokens&lt;/b&gt; here",
		"row-err s5|HTTP 502",
		"row-err|HTTP 405",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("row errors =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if !regexp.MustCompile(`class="u-preview">.*question bad`).MatchString(body) {
		t.Error("the failed row lost the user's own text")
	}
}
