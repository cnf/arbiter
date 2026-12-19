package upstream

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cnf/arbiter/pkg/types"
)

// decisionServer stands in for the decisions endpoint. It records the request
// it received so a test can assert the wire shape, and replies with whatever
// body/status the case set.
type decisionServer struct {
	*httptest.Server
	lastBody   []byte
	lastHeader http.Header
	lastPath   string
}

func newDecisionServer(t *testing.T, status int, body string) *decisionServer {
	t.Helper()
	ds := &decisionServer{}
	ds.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ds.lastBody, _ = io.ReadAll(r.Body)
		ds.lastHeader = r.Header.Clone()
		ds.lastPath = r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(ds.Close)
	return ds
}

func decisionRoute(url string) types.Route {
	return types.Route{
		Provider: "or-decisions",
		Model:    "~typesafe/jev-latest",
		Config: types.ProviderConfig{
			Name: "or-decisions", Type: "openai",
			Endpoint: "http://api-root.invalid", DecisionsURL: url, APIKey: "test-key",
			Decisions: []string{"~typesafe/jev-latest"},
			Headers:   map[string]string{"X-Custom": "yes"},
		},
	}
}

func sampleDecisionRequest() *types.DecisionRequest {
	return &types.DecisionRequest{
		State: "please refactor this",
		Questions: map[string]types.DecisionQuestion{
			"domain": {
				Type:         types.DecisionChoice,
				Instructions: "Pick the category.",
				Criteria: map[string]string{
					"code_generation": "wants code written",
					"other":           "none of the above apply",
				},
			},
		},
	}
}

// decisions_url is called verbatim, with no path appended: it is the COMPLETE
// URL. This is what lets a vendor path change (OpenRouter's alpha path) be a
// config edit rather than a code change.
func TestDecideCallsDecisionsURLVerbatim(t *testing.T) {
	const body = `{"model":"jev-1.13.0","answers":{"domain":{"type":"choice","choice":"code_generation","confidence":0.92,"probabilities":{"code_generation":0.92,"other":0.08}}},"usage":{"input_tokens":190,"output_tokens":0}}`
	srv := newDecisionServer(t, 200, body)
	// A path with no /chat/completions in it, so an appended suffix would show.
	url := srv.URL + "/api/alpha/decisions"
	client := NewHTTPClient(nil)

	resp, err := client.Decide(context.Background(), decisionRoute(url), sampleDecisionRequest())
	if err != nil {
		t.Fatalf("Decide: %v", err)
	}
	if srv.lastPath != "/api/alpha/decisions" {
		t.Fatalf("path = %q, want /api/alpha/decisions with nothing appended", srv.lastPath)
	}
	if resp.Model != "jev-1.13.0" {
		t.Fatalf("Model = %q, want the concrete version the endpoint resolved to", resp.Model)
	}
	if got := resp.Answers["domain"].Choice; got != "code_generation" {
		t.Fatalf("choice = %q, want code_generation", got)
	}
	if got := resp.Answers["domain"].Confidence; got != 0.92 {
		t.Fatalf("confidence = %v, want 0.92", got)
	}
	if got := resp.Answers["domain"].Probabilities["other"]; got != 0.08 {
		t.Fatalf("distribution lost: other = %v, want 0.08", got)
	}
	if resp.Usage.InputTokens != 190 {
		t.Fatalf("usage lost: input_tokens = %d, want 190", resp.Usage.InputTokens)
	}
	// Raw must carry the body: it is what a stored call record keeps, and the
	// only thing that debugs a wrong verdict when the typed fields disagree.
	if !strings.Contains(resp.Raw, "jev-1.13.0") {
		t.Fatalf("Raw did not carry the response body: %q", resp.Raw)
	}
}

// The wire shape is state + questions, not messages, and auth is the bearer
// convention with the provider's own headers applied last.
func TestDecideSendsStateAndQuestions(t *testing.T) {
	srv := newDecisionServer(t, 200, `{"model":"m","answers":{"domain":{"type":"choice","choice":"other"}}}`)
	client := NewHTTPClient(nil)

	if _, err := client.Decide(context.Background(), decisionRoute(srv.URL+"/d"), sampleDecisionRequest()); err != nil {
		t.Fatalf("Decide: %v", err)
	}

	var sent map[string]interface{}
	if err := json.Unmarshal(srv.lastBody, &sent); err != nil {
		t.Fatalf("request body is not JSON: %v", err)
	}
	if _, ok := sent["messages"]; ok {
		t.Fatal("body carries `messages` — this must not masquerade as a chat completion")
	}
	if sent["state"] != "please refactor this" {
		t.Fatalf("state = %v, want the classified text", sent["state"])
	}
	if sent["model"] != "~typesafe/jev-latest" {
		t.Fatalf("model = %v, want the route's model", sent["model"])
	}
	questions, ok := sent["questions"].(map[string]interface{})
	if !ok || len(questions) != 1 {
		t.Fatalf("questions = %v, want one entry", sent["questions"])
	}
	if srv.lastHeader.Get("Authorization") != "Bearer test-key" {
		t.Fatalf("Authorization = %q, want Bearer test-key", srv.lastHeader.Get("Authorization"))
	}
	if srv.lastHeader.Get("X-Custom") != "yes" {
		t.Fatalf("provider headers were not applied: %v", srv.lastHeader)
	}
}

// A 429 must carry its Retry-After the same way a chat call's does, so the
// fallback/cooldown path is identical — a decision call must not be the one
// upstream call that ignores a cooldown.
func TestDecidePropagatesRetryAfterOn429(t *testing.T) {
	srv := newDecisionServer(t, 200, `{}`)
	srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "7")
		w.WriteHeader(429)
		_, _ = w.Write([]byte(`{"error":"rate limited"}`))
	})
	client := NewHTTPClient(nil)

	_, err := client.Decide(context.Background(), decisionRoute(srv.URL+"/d"), sampleDecisionRequest())
	if err == nil {
		t.Fatal("want an error on 429")
	}
	ue, ok := err.(interface{ Error() string })
	if !ok {
		t.Fatalf("unexpected error type %T", err)
	}
	if !strings.Contains(ue.Error(), "rate limited") {
		t.Fatalf("error lost the upstream body: %v", err)
	}
}

// A 200 with no answers is not a usable verdict, and an absent answer is
// indistinguishable from an answered zero downstream — so it must fail here,
// where the body is still in hand, rather than be acted on as "nothing matched".
func TestDecideRejects200WithNoAnswers(t *testing.T) {
	srv := newDecisionServer(t, 200, `{"model":"m","usage":{"input_tokens":10}}`)
	client := NewHTTPClient(nil)

	_, err := client.Decide(context.Background(), decisionRoute(srv.URL+"/d"), sampleDecisionRequest())
	if err == nil || !strings.Contains(err.Error(), "carried no answers") {
		t.Fatalf("want a no-answers error, got %v", err)
	}
}

// A transport failure is a 502 rather than a zero, matching the rule the
// pipeline applies to real client traffic.
func TestDecideTransportFailure(t *testing.T) {
	srv := newDecisionServer(t, 200, `{}`)
	url := srv.URL + "/d"
	srv.Close() // nothing listening

	client := NewHTTPClient(nil)
	_, err := client.Decide(context.Background(), decisionRoute(url), sampleDecisionRequest())
	if err == nil {
		t.Fatal("want an error when the endpoint is unreachable")
	}
}

// The provider's own timeout bounds the call, like every other provider type.
func TestDecideHonoursProviderTimeout(t *testing.T) {
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(200 * time.Millisecond)
		w.WriteHeader(200)
	}))
	defer slow.Close()

	route := decisionRoute(slow.URL + "/d")
	route.Config.Timeout = 20 * time.Millisecond

	client := NewHTTPClient(nil)
	if _, err := client.Decide(context.Background(), route, sampleDecisionRequest()); err == nil {
		t.Fatal("want a timeout error")
	}
}

// Without decisions_url the call goes to endpoint + /systemone, TypeSafe's
// own path.
func TestDecideDefaultsToSystemOnePath(t *testing.T) {
	const body = `{"model":"jev-1","answers":{"x":{"type":"noul","noul":0.9}},"usage":{"input_tokens":3,"output_tokens":0}}`
	srv := newDecisionServer(t, 200, body)
	route := decisionRoute("")
	route.Config.Endpoint = srv.URL + "/v1"
	if _, err := NewHTTPClient(nil).Decide(context.Background(), route, sampleDecisionRequest()); err != nil {
		t.Fatalf("Decide: %v", err)
	}
	if srv.lastPath != "/v1/systemone" {
		t.Fatalf("path = %q, want /v1/systemone", srv.lastPath)
	}
}

// decisions_type openai: the System One request is re-shaped for OpenAI's
// /v1/decisions (input, a questions array, predicate, choices, levels) and
// the array-shaped reply is read back into the map form the classifier uses.
func TestDecideOpenAIWire(t *testing.T) {
	const reply = `{"model":"gpt-6-luna-2026","answers":[
		{"type":"choice","name":"domain","choice":"code_generation","confidence":0.9,
		 "probabilities":[{"value":"code_generation","probability":0.93},{"value":"other","probability":0.07}]},
		{"type":"predicate","name":"agentic","probability":0.81},
		{"type":"score","name":"difficulty","score":1.6,"confidence":0.5,
		 "probabilities":[{"value":0,"label":"easy","probability":0.1},{"value":1,"label":"medium","probability":0.2},{"value":2,"label":"hard","probability":0.7}]}
	],"usage":{"input_tokens":300,"output_tokens":0}}`
	srv := newDecisionServer(t, 200, reply)
	route := decisionRoute("")
	route.Model = "gpt-6-luna"
	route.Config.Endpoint = srv.URL + "/v1"
	route.Config.DecisionsType = types.DecisionsOpenAI

	req := &types.DecisionRequest{
		State: "write me a parser",
		Questions: map[string]types.DecisionQuestion{
			"domain":     {Type: types.DecisionChoice, Instructions: "what kind of task", Criteria: map[string]string{"code_generation": "writes code", "other": "none of the above apply"}},
			"agentic":    {Type: types.DecisionNoul, Instructions: "is this an agent loop"},
			"difficulty": {Type: types.DecisionScore, Criteria: []string{"easy", "medium", "hard"}},
		},
	}
	resp, err := NewHTTPClient(nil).Decide(context.Background(), route, req)
	if err != nil {
		t.Fatalf("Decide: %v", err)
	}
	if srv.lastPath != "/v1/decisions" {
		t.Errorf("path = %q, want /v1/decisions", srv.lastPath)
	}

	var sent struct {
		Model     string `json:"model"`
		Input     string `json:"input"`
		State     string `json:"state"`
		Questions []struct {
			Type    string `json:"type"`
			Name    string `json:"name"`
			Choices []struct{ Value, Description string }
			Levels  []struct{ Label string }
		} `json:"questions"`
	}
	if err := json.Unmarshal(srv.lastBody, &sent); err != nil {
		t.Fatalf("sent body: %v\n%s", err, srv.lastBody)
	}
	if sent.Model != "gpt-6-luna" || sent.Input != "write me a parser" || sent.State != "" {
		t.Errorf("header = %+v", sent)
	}
	var shape []string
	for _, q := range sent.Questions {
		shape = append(shape, q.Name+":"+q.Type)
	}
	if strings.Join(shape, " ") != "agentic:predicate difficulty:score domain:choice" {
		t.Errorf("questions = %v", shape)
	}
	if lv := sent.Questions[1].Levels; len(lv) != 3 || lv[0].Label != "easy" || lv[2].Label != "hard" {
		t.Errorf("levels lost their order: %+v", lv)
	}
	if ch := sent.Questions[2].Choices; len(ch) != 2 || ch[0].Value != "code_generation" || ch[0].Description != "writes code" {
		t.Errorf("choices = %+v", ch)
	}

	if a := resp.Answers["agentic"]; a.Type != types.DecisionNoul || a.Noul != 0.81 {
		t.Errorf("predicate answer = %+v", a)
	}
	if a := resp.Answers["domain"]; a.Choice != "code_generation" || a.Confidence != 0.9 || a.Probabilities["other"] != 0.07 {
		t.Errorf("choice answer = %+v", a)
	}
	if a := resp.Answers["difficulty"]; a.Score != 1.6 || a.Probabilities["2"] != 0.7 {
		t.Errorf("score answer = %+v", a)
	}
	if resp.Model != "gpt-6-luna-2026" || resp.Usage.InputTokens != 300 {
		t.Errorf("model/usage = %q %+v", resp.Model, resp.Usage)
	}
}
