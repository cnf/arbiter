package classifier

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/cnf/arbiter/internal/router"
	arbitererrors "github.com/cnf/arbiter/pkg/errors"
	"github.com/cnf/arbiter/pkg/types"
)

// fakeDecisionClient is a scriptable upstream.DecisionClient. A route present
// in errs fails; otherwise responses supplies the body. calls records every
// attempted provider, in order, so a test can assert the group-fallback walk.
type fakeDecisionClient struct {
	responses map[string]*types.DecisionResponse
	errs      map[string]error
	calls     []string
	requests  []*types.DecisionRequest
}

func (f *fakeDecisionClient) Decide(ctx context.Context, route types.Route, req *types.DecisionRequest) (*types.DecisionResponse, error) {
	f.calls = append(f.calls, route.Provider)
	f.requests = append(f.requests, req)
	if err, ok := f.errs[route.Provider]; ok {
		return nil, err
	}
	if resp, ok := f.responses[route.Provider]; ok {
		return resp, nil
	}
	return &types.DecisionResponse{}, nil
}

// decisionReply builds an answers body for the named questions.
func decisionReply(answers map[string]types.DecisionAnswer) *types.DecisionResponse {
	return &types.DecisionResponse{
		Model:   "jev-1.13.0",
		Answers: answers,
		Raw:     `{"model":"jev-1.13.0"}`,
	}
}

func choice(name string, confidence float64, probs map[string]float64) types.DecisionAnswer {
	return types.DecisionAnswer{Type: types.DecisionChoice, Choice: name, Confidence: confidence, Probabilities: probs}
}

// noulAnswer builds a "noul" answer with the given yes-probability. Unlike
// choice, a noul answer carries no Confidence field at all — the classifier
// derives one as max(p, 1-p).
func noulAnswer(p float64) types.DecisionAnswer {
	return types.DecisionAnswer{Type: types.DecisionNoul, Noul: p}
}

// decisionsProvider is a provider listing a decision model, with OpenRouter's
// complete decisions URL.
func decisionsProvider(name string) types.ProviderConfig {
	return types.ProviderConfig{
		Name: name, Type: "openai",
		Endpoint: "https://openrouter.ai/api/v1", DecisionsURL: "https://openrouter.ai/api/alpha/decisions",
		APIKey: "test-key", Decisions: []string{"~typesafe/jev-latest"},
	}
}

func decisionsResolver(alias, provider string) *router.AliasResolver {
	providers := map[string]types.ProviderConfig{provider: decisionsProvider(provider)}
	aliases := map[string]router.Alias{
		alias: {Name: alias, Type: "pinned", Provider: provider, Model: "~typesafe/jev-latest"},
	}
	return router.NewAliasResolver(aliases, providers, nil, nil)
}

func domainLabels() []types.Label {
	return []types.Label{
		{Name: "code_generation", Description: "wants code written"},
		{Name: "chat", Description: "small talk"},
		{Name: "none", Description: "nothing fits"},
	}
}

const testProvider = "or-decisions"

// newTestDecisionsClassifier builds a one-question classifier, which is what
// most tests want.
func newTestDecisionsClassifier(t *testing.T, client *fakeDecisionClient) *DecisionsClassifier {
	t.Helper()
	return NewDecisionsClassifier(
		"domain-decisions", decisionsResolver("jev", testProvider), &Target{Alias: "jev"},
		client, map[string]types.ProviderConfig{testProvider: decisionsProvider(testProvider)},
		[]DecisionQuestionConfig{{
			Name: "domain", Axis: AxisDomain, Type: types.DecisionChoice,
			Labels: domainLabels(), Escape: "none", Instructions: "Pick the category.",
		}},
		NewHeuristicClassifier("fb", AxisDomain, nil), 5*time.Second,
	)
}

// twoQuestionClassifier is the multi-axis shape Phase B exists for.
func twoQuestionClassifier(client *fakeDecisionClient) *DecisionsClassifier {
	return NewDecisionsClassifier(
		"multi", decisionsResolver("jev", testProvider), &Target{Alias: "jev"},
		client, map[string]types.ProviderConfig{testProvider: decisionsProvider(testProvider)},
		[]DecisionQuestionConfig{
			{Name: "domain", Axis: AxisDomain, Type: types.DecisionChoice, Labels: domainLabels(), Escape: "none"},
			{Name: "workload", Axis: AxisWorkload, Type: types.DecisionChoice, Labels: []types.Label{{Name: "one-shot"}, {Name: "agentic"}}},
		},
		NewHeuristicClassifier("fb", AxisDomain, nil), 5*time.Second,
	)
}

// TestDecisionsClassifierModelTargetSendsToDeclaringProvider proves a
// decisions classifier can target a declared model directly (no alias), the
// #42 unblock that lets it sit in another classifier's fallback slot.
func TestDecisionsClassifierModelTargetSendsToDeclaringProvider(t *testing.T) {
	client := &fakeDecisionClient{responses: map[string]*types.DecisionResponse{
		testProvider: decisionReply(map[string]types.DecisionAnswer{"domain": choice("chat", 0.9, nil)}),
	}}
	c := NewDecisionsClassifier(
		"domain-decisions", nil, &Target{Model: "~typesafe/jev-latest", Decisions: true},
		client, map[string]types.ProviderConfig{testProvider: decisionsProvider(testProvider)},
		[]DecisionQuestionConfig{{
			Name: "domain", Axis: AxisDomain, Type: types.DecisionChoice,
			Labels: domainLabels(), Escape: "none",
		}},
		NewHeuristicClassifier("fb", AxisDomain, nil), 5*time.Second,
	)

	sig, err := c.Classify(context.Background(), testRequest())
	if err != nil {
		t.Fatalf("Classify returned an error: %v", err)
	}
	if sig.Domain != "chat" {
		t.Errorf("Domain = %q, want chat", sig.Domain)
	}
	if len(client.calls) != 1 || client.calls[0] != testProvider {
		t.Errorf("Decide called with %v, want one call to %s", client.calls, testProvider)
	}
}

func testRequest() *types.NormalizedRequest {
	return &types.NormalizedRequest{
		Messages: []types.Message{{Role: "user", Content: []types.ContentBlock{types.TextBlock("please refactor this")}}},
	}
}

// The choice is the whole point of the primitive: it is constrained to the
// options we sent, so the label fills the axis with a real confidence rather
// than the 1.0 an unparseable-reply parser has to assume.
func TestDecisionsClassifierFillsAxisWithModelConfidence(t *testing.T) {
	client := &fakeDecisionClient{responses: map[string]*types.DecisionResponse{
		testProvider: decisionReply(map[string]types.DecisionAnswer{
			"domain": choice("code_generation", 0.92, map[string]float64{"code_generation": 0.92, "chat": 0.08}),
		}),
	}}
	c := newTestDecisionsClassifier(t, client)

	sig, err := c.Classify(context.Background(), testRequest())
	if err != nil {
		t.Fatalf("Classify: %v", err)
	}
	if sig.Domain != "code_generation" {
		t.Fatalf("Domain = %q, want code_generation", sig.Domain)
	}
	if sig.Confidence != 0.92 {
		t.Fatalf("Confidence = %v, want the model's own 0.92", sig.Confidence)
	}
	if got := sig.AxisConfidence[AxisDomain]; got != 0.92 {
		t.Fatalf("AxisConfidence[domain] = %v, want 0.92", got)
	}
	if len(sig.ClassifierCalls) != 1 {
		t.Fatalf("ClassifierCalls = %d, want 1", len(sig.ClassifierCalls))
	}
}

// The escape label is sent under ITS OWN NAME and choosing it must fill the
// axis with the reserved sentinel types.UnmatchedValue — so a `when:
// {domain: unmatched}` policy rule can match it explicitly, and any real
// value from another classifier still beats it in a merge. This is the
// decisions equivalent of the LLM classifier's escape verdict, and it is the
// assertion most likely to regress silently.
func TestDecisionsClassifierEscapeFillsAxisWithUnmatched(t *testing.T) {
	client := &fakeDecisionClient{responses: map[string]*types.DecisionResponse{
		testProvider: decisionReply(map[string]types.DecisionAnswer{
			"domain": choice("none", 0.88, map[string]float64{"none": 0.88, "chat": 0.12}),
		}),
	}}
	c := newTestDecisionsClassifier(t, client)

	sig, err := c.Classify(context.Background(), testRequest())
	if err != nil {
		t.Fatalf("Classify: %v", err)
	}
	if sig.Domain != types.UnmatchedValue {
		t.Fatalf("Domain = %q, want %q (escape fills the axis with the sentinel)", sig.Domain, types.UnmatchedValue)
	}
	// Still a recorded, successful call: a confident "nothing fits" is a real
	// judgement, not a failure.
	if len(sig.ClassifierCalls) != 1 {
		t.Fatalf("ClassifierCalls = %d, want 1 (escape is a successful verdict)", len(sig.ClassifierCalls))
	}
	if sig.ClassifierCalls[0].Error != "" {
		t.Fatalf("escape call recorded an error: %q", sig.ClassifierCalls[0].Error)
	}
}

// The criteria sent must carry every configured label, and the escape label
// must appear under ITS OWN NAME — not duplicated as a second `other` option.
//
// An earlier version emitted both, so a config declaring `none` was sent `none`
// (the operator's rubric) AND `other` ("none of the above apply") — two options
// meaning the same thing with different wording, and a reply of one filled the
// axis while a reply of the other did not. That is the bug this pins.
func TestDecisionsClassifierSendsEscapeUnderItsOwnName(t *testing.T) {
	client := &fakeDecisionClient{responses: map[string]*types.DecisionResponse{
		testProvider: decisionReply(map[string]types.DecisionAnswer{"domain": choice("chat", 0.7, nil)}),
	}}
	c := newTestDecisionsClassifier(t, client)

	if _, err := c.Classify(context.Background(), testRequest()); err != nil {
		t.Fatalf("Classify: %v", err)
	}
	if len(client.requests) != 1 {
		t.Fatalf("requests = %d, want 1", len(client.requests))
	}
	q, ok := client.requests[0].Questions["domain"]
	if !ok {
		t.Fatal("no question named after the axis was sent")
	}
	if q.Type != types.DecisionChoice {
		t.Fatalf("question type = %q, want choice", q.Type)
	}
	criteria, ok := q.Criteria.(map[string]string)
	if !ok {
		t.Fatalf("criteria is %T, want map[string]string", q.Criteria)
	}
	if _, ok := criteria["other"]; ok {
		t.Fatal("criteria carries `other` alongside a configured escape label — the escape is duplicated")
	}
	if _, ok := criteria["none"]; !ok {
		t.Fatal("the configured escape label `none` is missing from the criteria")
	}
	if criteria["code_generation"] != "wants code written" {
		t.Fatalf("criteria lost the rubric description: %v", criteria["code_generation"])
	}
	// The state is the last user message, byte-identical to what the llm
	// classifier classifies, so the two types are comparable on real traffic.
	if state, _ := client.requests[0].State.(string); state != "please refactor this" {
		t.Fatalf("State = %q, want the last user message", state)
	}
}

// With NO escape configured, `other` is added: a config that names no escape
// still needs a way for the model to say "none of these fit", or it is forced
// into the closest listed option. And a literal "other" reply is then the
// escape verdict, since it is the option we sent for exactly that purpose.
func TestDecisionsClassifierAddsOtherWhenNoEscapeConfigured(t *testing.T) {
	client := &fakeDecisionClient{responses: map[string]*types.DecisionResponse{
		testProvider: decisionReply(map[string]types.DecisionAnswer{"domain": choice("other", 0.7, nil)}),
	}}
	c := NewDecisionsClassifier(
		"domain-decisions", decisionsResolver("jev", testProvider), &Target{Alias: "jev"},
		client, map[string]types.ProviderConfig{testProvider: decisionsProvider(testProvider)},
		[]DecisionQuestionConfig{{
			Name: "domain", Axis: AxisDomain, Type: types.DecisionChoice,
			Labels: domainLabels(), // Escape deliberately empty
		}},
		NewHeuristicClassifier("fb", AxisDomain, nil), 5*time.Second,
	)

	sig, err := c.Classify(context.Background(), testRequest())
	if err != nil {
		t.Fatalf("Classify: %v", err)
	}
	criteria, _ := client.requests[0].Questions["domain"].Criteria.(map[string]string)
	if _, ok := criteria["other"]; !ok {
		t.Fatal("no `other` option added for a config with no escape label")
	}
	if sig.Domain != types.UnmatchedValue {
		t.Fatalf("Domain = %q, want %q — `other` is the escape verdict when no escape label is configured", sig.Domain, types.UnmatchedValue)
	}
	if sig.ClassifierCalls[0].Error != "" {
		t.Fatalf("the `other` escape was recorded as a failure: %q", sig.ClassifierCalls[0].Error)
	}
}

// A literal "other" must NOT be treated as escape when an escape label is
// configured: the operator named their own option, and accepting a synonym
// would make the axis's emptiness depend on which word the model picked.
func TestDecisionsClassifierOtherIsNotEscapeWhenEscapeConfigured(t *testing.T) {
	client := &fakeDecisionClient{responses: map[string]*types.DecisionResponse{
		testProvider: decisionReply(map[string]types.DecisionAnswer{"domain": choice("other", 0.9, nil)}),
	}}
	c := newTestDecisionsClassifier(t, client) // escape = "none"
	c.fallback = NewHeuristicClassifier("fb", AxisDomain, map[string][]string{"chat": {"refactor"}})

	sig, err := c.Classify(context.Background(), testRequest())
	if err != nil {
		t.Fatalf("Classify: %v", err)
	}
	// `other` is not a configured option here, so the question is dropped and
	// the fallback supplies the axis — NOT silently read as the escape verdict.
	if sig.Domain != "chat" {
		t.Fatalf("Domain = %q, want the fallback's answer (a stray `other` is not the escape)", sig.Domain)
	}
	if sig.ClassifierCalls[0].Error == "" {
		t.Fatal("a stray `other` reply was not recorded as a dropped question")
	}
}

// Several axes, ONE upstream call. This is the whole reason a decision model
// maps onto Arbiter's multi-axis Signals, and the assertion that would catch a
// regression back to one call per axis.
func TestDecisionsClassifierAsksEveryQuestionInOneCall(t *testing.T) {
	client := &fakeDecisionClient{responses: map[string]*types.DecisionResponse{
		testProvider: decisionReply(map[string]types.DecisionAnswer{
			"domain":   choice("code_generation", 0.98, nil),
			"workload": choice("one-shot", 0.61, nil),
		}),
	}}
	c := twoQuestionClassifier(client)

	sig, err := c.Classify(context.Background(), testRequest())
	if err != nil {
		t.Fatalf("Classify: %v", err)
	}
	if len(client.calls) != 1 {
		t.Fatalf("upstream calls = %d, want 1 for two questions", len(client.calls))
	}
	if got := len(client.requests[0].Questions); got != 2 {
		t.Fatalf("questions sent = %d, want 2", got)
	}
	if sig.Domain != "code_generation" || sig.Workload != "one-shot" {
		t.Fatalf("axes = (%q, %q), want (code_generation, one-shot)", sig.Domain, sig.Workload)
	}
	// The whole point of AxisConfidence: one call, two different confidences.
	if sig.AxisConfidence[AxisDomain] != 0.98 || sig.AxisConfidence[AxisWorkload] != 0.61 {
		t.Fatalf("AxisConfidence = %v, want domain 0.98 and workload 0.61", sig.AxisConfidence)
	}
	// Overall Confidence is the most certain thing the call concluded — not the
	// workload verdict's 0.61, and not a fabricated 1.0.
	if sig.Confidence != 0.98 {
		t.Fatalf("Confidence = %v, want the highest per-axis value 0.98", sig.Confidence)
	}
}

// A question the model did not answer must not sink the axes it did answer:
// MergedClassifier resolves each axis independently, so a partially-answered
// call is strictly better than the heuristic for the axes it got.
func TestDecisionsClassifierPartialAnswerKeepsAnsweredAxes(t *testing.T) {
	client := &fakeDecisionClient{responses: map[string]*types.DecisionResponse{
		testProvider: decisionReply(map[string]types.DecisionAnswer{
			"domain": choice("code_generation", 0.9, nil),
		}),
	}}
	c := twoQuestionClassifier(client)

	sig, err := c.Classify(context.Background(), testRequest())
	if err != nil {
		t.Fatalf("Classify: %v", err)
	}
	if sig.Domain != "code_generation" {
		t.Fatalf("Domain = %q, want the answered axis kept", sig.Domain)
	}
	if sig.Workload != "" {
		t.Fatalf("Workload = %q, want empty (unanswered, not fabricated)", sig.Workload)
	}
	if sig.ClassifierCalls[0].Error == "" {
		t.Fatal("a dropped question was not recorded on the call")
	}
	if !strings.Contains(sig.ClassifierCalls[0].Error, "workload") {
		t.Fatalf("the dropped question is not named: %q", sig.ClassifierCalls[0].Error)
	}
}

// A choice outside the option set should be impossible (the primitive is
// constrained to the criteria we send). A breach drops that question rather
// than acting on an unknown label.
func TestDecisionsClassifierOffListChoiceDropsQuestion(t *testing.T) {
	client := &fakeDecisionClient{responses: map[string]*types.DecisionResponse{
		testProvider: decisionReply(map[string]types.DecisionAnswer{"domain": choice("banana", 0.9, nil)}),
	}}
	c := newTestDecisionsClassifier(t, client)
	// A fallback that fills the axis, so "fell back" is observable.
	c.fallback = NewHeuristicClassifier("fb", AxisDomain, map[string][]string{"chat": {"refactor"}})

	sig, err := c.Classify(context.Background(), testRequest())
	if err != nil {
		t.Fatalf("Classify: %v", err)
	}
	if sig.Domain != "chat" {
		t.Fatalf("Domain = %q, want the fallback's answer (chat)", sig.Domain)
	}
	if len(sig.ClassifierCalls) != 1 || sig.ClassifierCalls[0].Error == "" {
		t.Fatalf("off-list choice was not recorded as a failure: %+v", sig.ClassifierCalls)
	}
}

// A transport failure must fall back, and the attempt must still be recorded —
// MergedClassifier aborts the whole merge on a sub-classifier error, so a
// classification failure must never become a request failure.
func TestDecisionsClassifierUpstreamErrorFallsBack(t *testing.T) {
	client := &fakeDecisionClient{errs: map[string]error{
		testProvider: arbitererrors.NewUpstreamError(testProvider, 502, "boom", errors.New("dial")),
	}}
	c := newTestDecisionsClassifier(t, client)
	c.fallback = NewHeuristicClassifier("fb", AxisDomain, map[string][]string{"chat": {"refactor"}})

	sig, err := c.Classify(context.Background(), testRequest())
	if err != nil {
		t.Fatalf("Classify must not return an error, got %v", err)
	}
	if sig.Domain != "chat" {
		t.Fatalf("Domain = %q, want the fallback's answer", sig.Domain)
	}
	if len(sig.ClassifierCalls) != 1 {
		t.Fatalf("ClassifierCalls = %d, want the failed attempt recorded", len(sig.ClassifierCalls))
	}
	if got := sig.ClassifierCalls[0].StatusCode; got != 502 {
		t.Fatalf("StatusCode = %d, want the upstream's own 502", got)
	}
	// The prompt and input ride on a FAILED call too: without them, "the
	// endpoint was down" and "the rubric is ambiguous" are indistinguishable.
	if sig.ClassifierCalls[0].Input == "" || sig.ClassifierCalls[0].SystemPrompt == "" {
		t.Fatal("failed call lost its input or question record")
	}
}

// The rationale must name every axis with its probability, not just the winner:
// the probability is the entire reason for using a decision model, and it is
// what makes a low-confidence verdict readable as uncertain rather than wrong.
func TestDecisionsClassifierVerdictNamesEveryAxisAndProbability(t *testing.T) {
	client := &fakeDecisionClient{responses: map[string]*types.DecisionResponse{
		testProvider: decisionReply(map[string]types.DecisionAnswer{
			"domain":   choice("code_generation", 0.92, nil),
			"workload": choice("one-shot", 0.61, nil),
		}),
	}}
	c := twoQuestionClassifier(client)

	sig, err := c.Classify(context.Background(), testRequest())
	if err != nil {
		t.Fatalf("Classify: %v", err)
	}
	verdict := sig.ClassifierCalls[0].Verdict
	for _, want := range []string{"domain=", "code_generation", "0.92", "workload=", "one-shot", "0.61"} {
		if !strings.Contains(verdict, want) {
			t.Fatalf("Verdict %q does not mention %q", verdict, want)
		}
	}
}

// An escape verdict must read as a decision in the rationale, not as an empty
// string — otherwise "the model said nothing fits" and "we failed to fill the
// axis" look identical to whoever reads the request list.
func TestDecisionsClassifierEscapeIsNamedInTheRationale(t *testing.T) {
	client := &fakeDecisionClient{responses: map[string]*types.DecisionResponse{
		testProvider: decisionReply(map[string]types.DecisionAnswer{"domain": choice("none", 0.88, nil)}),
	}}
	c := newTestDecisionsClassifier(t, client)

	sig, err := c.Classify(context.Background(), testRequest())
	if err != nil {
		t.Fatalf("Classify: %v", err)
	}
	if !strings.Contains(sig.ClassifierCalls[0].Verdict, "none of the options fit") {
		t.Fatalf("escape verdict not named in the rationale: %q", sig.ClassifierCalls[0].Verdict)
	}
}

// The recorded prompt must be byte-stable across calls, or one call's evidence
// cannot be diffed against the next. Go map iteration is randomized, so both
// the question set and each question's criteria are real hazards here.
func TestDecisionsClassifierPromptIsStable(t *testing.T) {
	client := &fakeDecisionClient{responses: map[string]*types.DecisionResponse{
		testProvider: decisionReply(map[string]types.DecisionAnswer{
			"domain":   choice("chat", 0.6, nil),
			"workload": choice("one-shot", 0.6, nil),
		}),
	}}
	c := twoQuestionClassifier(client)

	var first string
	for i := 0; i < 8; i++ {
		sig, err := c.Classify(context.Background(), testRequest())
		if err != nil {
			t.Fatalf("Classify: %v", err)
		}
		got := sig.ClassifierCalls[0].SystemPrompt
		if i == 0 {
			first = got
			continue
		}
		if got != first {
			t.Fatalf("prompt differs between calls:\nfirst: %q\ngot:   %q", first, got)
		}
	}
}

// newTestNoulClassifier builds a one-question "noul" classifier targeting the
// workload axis with value "one-shot" — the shape a real config declares.
func newTestNoulClassifier(client *fakeDecisionClient) *DecisionsClassifier {
	return NewDecisionsClassifier(
		"one-shot-noul", decisionsResolver("jev", testProvider), &Target{Alias: "jev"},
		client, map[string]types.ProviderConfig{testProvider: decisionsProvider(testProvider)},
		[]DecisionQuestionConfig{{
			Name: "is_one_shot", Axis: AxisWorkload, Type: types.DecisionNoul,
			Value: "one-shot", Instructions: "Can this be answered in a single reply?",
		}},
		NewHeuristicClassifier("fb", AxisDomain, nil), 5*time.Second,
	)
}

// A "yes" verdict (p > 0.5) must fill the axis with the question's configured
// Value, and the derived confidence must be max(p, 1-p) — the one honest
// number true of both a confident yes and a confident no, since Noul carries
// no confidence field of its own.
func TestDecisionsClassifierNoulYesFillsAxisWithConfiguredValue(t *testing.T) {
	client := &fakeDecisionClient{responses: map[string]*types.DecisionResponse{
		testProvider: decisionReply(map[string]types.DecisionAnswer{"is_one_shot": noulAnswer(0.83)}),
	}}
	c := newTestNoulClassifier(client)

	sig, err := c.Classify(context.Background(), testRequest())
	if err != nil {
		t.Fatalf("Classify: %v", err)
	}
	if sig.Workload != "one-shot" {
		t.Fatalf("Workload = %q, want one-shot (the question's configured value)", sig.Workload)
	}
	if got := sig.AxisConfidence[AxisWorkload]; got != 0.83 {
		t.Fatalf("AxisConfidence[workload] = %v, want 0.83 (max(p, 1-p) with p=0.83)", got)
	}
}

// A "no" verdict (p <= 0.5) must leave the axis exactly as it was — NOT fill
// it with the sentinel the way a choice's escape does. "No" means "this
// question's condition did not hold", not "nothing fits"; a later classifier
// (or the fallback) must still get to fill the axis.
func TestDecisionsClassifierNoulNoLeavesAxisUnset(t *testing.T) {
	client := &fakeDecisionClient{responses: map[string]*types.DecisionResponse{
		testProvider: decisionReply(map[string]types.DecisionAnswer{"is_one_shot": noulAnswer(0.2)}),
	}}
	c := newTestNoulClassifier(client)

	sig, err := c.Classify(context.Background(), testRequest())
	if err != nil {
		t.Fatalf("Classify: %v", err)
	}
	if sig.Workload != "" {
		t.Fatalf("Workload = %q, want empty (a noul \"no\" must not fill the axis, unlike a choice escape)", sig.Workload)
	}
	// Still a recorded, successful call with a derived confidence: a
	// confident "no" is a real judgement, and max(p, 1-p) = max(0.2, 0.8).
	if got := sig.AxisConfidence[AxisWorkload]; got != 0.8 {
		t.Fatalf("AxisConfidence[workload] = %v, want 0.8 (max(p, 1-p) with p=0.2)", got)
	}
	if len(sig.ClassifierCalls) != 1 || sig.ClassifierCalls[0].Error != "" {
		t.Fatalf("a noul \"no\" was recorded as a failure: %+v", sig.ClassifierCalls)
	}
}

// A "no" verdict must not block a later classifier in the merge from filling
// the same axis — this is the entire point of leaving it unset rather than
// sentinel-filled.
func TestDecisionsClassifierNoulNoLetsLaterClassifierFillAxis(t *testing.T) {
	client := &fakeDecisionClient{responses: map[string]*types.DecisionResponse{
		testProvider: decisionReply(map[string]types.DecisionAnswer{"is_one_shot": noulAnswer(0.1)}),
	}}
	noul := newTestNoulClassifier(client)
	heuristic := NewHeuristicClassifier("cc-heuristic", AxisWorkload, map[string][]string{"agentic": {"refactor"}})
	merged := NewMergedClassifier("merged", []Classifier{noul, heuristic})

	sig, err := merged.Classify(context.Background(), testRequest())
	if err != nil {
		t.Fatalf("Classify: %v", err)
	}
	if sig.Workload != "agentic" {
		t.Fatalf("Workload = %q, want agentic (the heuristic's answer, not blocked by the noul's \"no\")", sig.Workload)
	}
}

// The rationale must render a "no" verdict distinctly from a choice's escape
// ("none of the options fit" reads as a false claim for a question that was
// never offered options at all).
func TestDecisionsClassifierNoulNoIsNamedDistinctlyInTheRationale(t *testing.T) {
	client := &fakeDecisionClient{responses: map[string]*types.DecisionResponse{
		testProvider: decisionReply(map[string]types.DecisionAnswer{"is_one_shot": noulAnswer(0.3)}),
	}}
	c := newTestNoulClassifier(client)

	sig, err := c.Classify(context.Background(), testRequest())
	if err != nil {
		t.Fatalf("Classify: %v", err)
	}
	verdict := sig.ClassifierCalls[0].Verdict
	if !strings.Contains(verdict, "workload=no") {
		t.Fatalf("verdict %q does not render the noul no-answer distinctly", verdict)
	}
	if strings.Contains(verdict, "none of the options fit") {
		t.Fatalf("verdict %q wrongly borrowed the choice escape's wording", verdict)
	}
}

// The wire request for a "noul" question must carry no criteria — it is a
// bare yes/no question answered from Instructions alone.
func TestDecisionsClassifierNoulSendsNoCriteria(t *testing.T) {
	client := &fakeDecisionClient{responses: map[string]*types.DecisionResponse{
		testProvider: decisionReply(map[string]types.DecisionAnswer{"is_one_shot": noulAnswer(0.9)}),
	}}
	c := newTestNoulClassifier(client)

	if _, err := c.Classify(context.Background(), testRequest()); err != nil {
		t.Fatalf("Classify: %v", err)
	}
	q, ok := client.requests[0].Questions["is_one_shot"]
	if !ok {
		t.Fatal("no question named is_one_shot was sent")
	}
	if q.Type != types.DecisionNoul {
		t.Fatalf("question type = %q, want noul", q.Type)
	}
	if q.Criteria != nil {
		t.Fatalf("Criteria = %v, want nil (noul is unused by criteria)", q.Criteria)
	}
	if q.Instructions != "Can this be answered in a single reply?" {
		t.Fatalf("Instructions = %q, lost in the wire request", q.Instructions)
	}
}

// scoreAnswer builds a "score" answer at the given fractional position.
// Unlike noul, a score answer DOES carry its own Confidence.
func scoreAnswer(score, confidence float64) types.DecisionAnswer {
	return types.DecisionAnswer{Type: types.DecisionScore, Score: score, Confidence: confidence}
}

func effortLevels() []types.ScoreLevel {
	return []types.ScoreLevel{
		{Name: "easy", Description: "a one-liner or a lookup"},
		{Name: "medium", Description: "a few files, no design needed"},
		{Name: "hard", Description: "multi-file, needs design"},
	}
}

// newTestScoreClassifier builds a one-question "score" classifier targeting
// the difficulty axis with three ordered levels.
func newTestScoreClassifier(client *fakeDecisionClient) *DecisionsClassifier {
	return NewDecisionsClassifier(
		"effort-score", decisionsResolver("jev", testProvider), &Target{Alias: "jev"},
		client, map[string]types.ProviderConfig{testProvider: decisionsProvider(testProvider)},
		[]DecisionQuestionConfig{{
			Name: "effort", Axis: AxisDifficulty, Type: types.DecisionScore,
			Levels: effortLevels(), Instructions: "How much effort does this take?",
		}},
		NewHeuristicClassifier("fb", AxisDomain, nil), 5*time.Second,
	)
}

// An answer that lands exactly on a level (0, 1 or 2) must fill the axis with
// that level's Name, and the confidence must be read directly from the
// answer — unlike "noul", "score" carries its own Confidence.
func TestDecisionsClassifierScoreFillsAxisWithExactLevel(t *testing.T) {
	client := &fakeDecisionClient{responses: map[string]*types.DecisionResponse{
		testProvider: decisionReply(map[string]types.DecisionAnswer{"effort": scoreAnswer(1, 0.91)}),
	}}
	c := newTestScoreClassifier(client)

	sig, err := c.Classify(context.Background(), testRequest())
	if err != nil {
		t.Fatalf("Classify: %v", err)
	}
	if sig.Difficulty != "medium" {
		t.Fatalf("Difficulty = %q, want medium (level index 1)", sig.Difficulty)
	}
	if got := sig.AxisConfidence[AxisDifficulty]; got != 0.91 {
		t.Fatalf("AxisConfidence[difficulty] = %v, want 0.91 (read directly from the answer)", got)
	}
}

// A fractional answer must snap to the NEAREST level, rounding 0.5 up.
func TestDecisionsClassifierScoreSnapsFractionalPositionToNearestLevel(t *testing.T) {
	cases := []struct {
		score float64
		want  string
	}{
		{0.0, "easy"},
		{0.4, "easy"},
		{0.6, "medium"},
		{1.5, "hard"}, // rounds up at the boundary
		{1.49, "medium"},
		{2.0, "hard"},
	}
	for _, tc := range cases {
		client := &fakeDecisionClient{responses: map[string]*types.DecisionResponse{
			testProvider: decisionReply(map[string]types.DecisionAnswer{"effort": scoreAnswer(tc.score, 0.7)}),
		}}
		c := newTestScoreClassifier(client)
		sig, err := c.Classify(context.Background(), testRequest())
		if err != nil {
			t.Fatalf("score=%v: Classify: %v", tc.score, err)
		}
		if sig.Difficulty != tc.want {
			t.Fatalf("score=%v: Difficulty = %q, want %q", tc.score, sig.Difficulty, tc.want)
		}
	}
}

// An out-of-range answer (outside [0, len(levels)-1], which should never
// happen but is not this classifier's contract to enforce upstream) must
// clamp to the nearest valid level rather than index out of bounds.
func TestDecisionsClassifierScoreClampsOutOfRangeAnswer(t *testing.T) {
	cases := []struct {
		score float64
		want  string
	}{
		{-1.0, "easy"},
		{99.0, "hard"},
	}
	for _, tc := range cases {
		client := &fakeDecisionClient{responses: map[string]*types.DecisionResponse{
			testProvider: decisionReply(map[string]types.DecisionAnswer{"effort": scoreAnswer(tc.score, 0.5)}),
		}}
		c := newTestScoreClassifier(client)
		sig, err := c.Classify(context.Background(), testRequest())
		if err != nil {
			t.Fatalf("score=%v: Classify: %v", tc.score, err)
		}
		if sig.Difficulty != tc.want {
			t.Fatalf("score=%v: Difficulty = %q, want %q (clamped)", tc.score, sig.Difficulty, tc.want)
		}
	}
}

// The wire request for a "score" question must carry its levels as an
// ORDERED list (low -> high), not choiceCriteria()'s alphabetically-sorted
// map — order is the data a score's whole meaning depends on.
func TestDecisionsClassifierScoreSendsOrderedCriteria(t *testing.T) {
	client := &fakeDecisionClient{responses: map[string]*types.DecisionResponse{
		testProvider: decisionReply(map[string]types.DecisionAnswer{"effort": scoreAnswer(0, 0.5)}),
	}}
	c := newTestScoreClassifier(client)

	if _, err := c.Classify(context.Background(), testRequest()); err != nil {
		t.Fatalf("Classify: %v", err)
	}
	q, ok := client.requests[0].Questions["effort"]
	if !ok {
		t.Fatal("no question named effort was sent")
	}
	if q.Type != types.DecisionScore {
		t.Fatalf("question type = %q, want score", q.Type)
	}
	criteria, ok := q.Criteria.([]string)
	if !ok {
		t.Fatalf("Criteria = %#v (%T), want []string", q.Criteria, q.Criteria)
	}
	want := []string{"a one-liner or a lookup", "a few files, no design needed", "multi-file, needs design"}
	if len(criteria) != len(want) {
		t.Fatalf("Criteria = %v, want %v", criteria, want)
	}
	for i := range want {
		if criteria[i] != want[i] {
			t.Fatalf("Criteria[%d] = %q, want %q (order must be low -> high)", i, criteria[i], want[i])
		}
	}
}

// Tags are additive: several questions in one decisions call each contribute
// their own value, and the set ends up a UNION, not a last-write-wins
// scalar — this is the whole reason tags are exempt from the duplicate-axis
// config guard (see config.axesSeen / types.IsAdditiveAxis).
func TestDecisionsClassifierUnionsMultipleTagQuestions(t *testing.T) {
	client := &fakeDecisionClient{responses: map[string]*types.DecisionResponse{
		testProvider: decisionReply(map[string]types.DecisionAnswer{
			"language":  choice("python", 0.9, nil),
			"is_french": noulAnswer(0.9),
		}),
	}}
	c := NewDecisionsClassifier(
		"multi-tag", decisionsResolver("jev", testProvider), &Target{Alias: "jev"},
		client, map[string]types.ProviderConfig{testProvider: decisionsProvider(testProvider)},
		[]DecisionQuestionConfig{
			{Name: "language", Axis: AxisTags, Type: types.DecisionChoice,
				Labels: []types.Label{{Name: "python"}, {Name: "cpp"}, {Name: "rust"}}, Escape: "none"},
			{Name: "is_french", Axis: AxisTags, Type: types.DecisionNoul, Value: "french"},
		},
		NewHeuristicClassifier("fb", AxisDomain, nil), 5*time.Second,
	)

	sig, err := c.Classify(context.Background(), testRequest())
	if err != nil {
		t.Fatalf("Classify: %v", err)
	}
	want := []string{"python", "french"}
	if len(sig.Tags) != len(want) {
		t.Fatalf("Tags = %v, want %v", sig.Tags, want)
	}
	for i := range want {
		if sig.Tags[i] != want[i] {
			t.Fatalf("Tags = %v, want %v", sig.Tags, want)
		}
	}
}

// A choice's escape verdict on an additive axis must add NOTHING — not the
// types.UnmatchedValue sentinel a contested axis gets. "none of the options
// matched" means an absent set member, never a member literally named
// "unmatched" (see fillAxis's doc).
func TestDecisionsClassifierTagEscapeAddsNothing(t *testing.T) {
	client := &fakeDecisionClient{responses: map[string]*types.DecisionResponse{
		testProvider: decisionReply(map[string]types.DecisionAnswer{
			"language": choice("none", 0.8, nil),
		}),
	}}
	c := NewDecisionsClassifier(
		"tag-escape", decisionsResolver("jev", testProvider), &Target{Alias: "jev"},
		client, map[string]types.ProviderConfig{testProvider: decisionsProvider(testProvider)},
		[]DecisionQuestionConfig{
			{Name: "language", Axis: AxisTags, Type: types.DecisionChoice,
				Labels: []types.Label{{Name: "python"}, {Name: "cpp"}}, Escape: "none"},
		},
		NewHeuristicClassifier("fb", AxisDomain, nil), 5*time.Second,
	)

	sig, err := c.Classify(context.Background(), testRequest())
	if err != nil {
		t.Fatalf("Classify: %v", err)
	}
	if len(sig.Tags) != 0 {
		t.Fatalf("Tags = %v, want empty (escape adds nothing, not %q)", sig.Tags, types.UnmatchedValue)
	}
}

// Every decisions attempt is recorded (#138), as in the llm classifier: a
// group whose first member fails yields that failure and then the answer.
func TestDecisionsClassifierRecordsEveryAttempt(t *testing.T) {
	providers := map[string]types.ProviderConfig{"a": decisionsProvider("a"), "b": decisionsProvider("b")}
	aliases := map[string]router.Alias{"jev": {Name: "jev", Type: "group", Select: "ordered", Members: []router.AliasMember{
		{Provider: "a", Model: "jev-1.16"}, {Provider: "b", Model: "~typesafe/jev-latest"},
	}}}
	client := &fakeDecisionClient{
		errs:      map[string]error{"a": errors.New("404 not found")},
		responses: map[string]*types.DecisionResponse{"b": decisionReply(map[string]types.DecisionAnswer{"domain": choice("chat", 0.9, nil)})},
	}
	c := NewDecisionsClassifier("d", router.NewAliasResolver(aliases, providers, nil, nil), &Target{Alias: "jev"}, client, providers,
		[]DecisionQuestionConfig{{Name: "domain", Axis: AxisDomain, Type: types.DecisionChoice, Labels: domainLabels(), Escape: "none"}},
		NewHeuristicClassifier("fb", AxisDomain, nil), 5*time.Second)

	sig, _ := c.Classify(context.Background(), testRequest())
	if sig.Domain != "chat" {
		t.Fatalf("Domain = %q, want chat from the second member", sig.Domain)
	}
	calls := sig.ClassifierCalls
	if len(calls) != 2 || calls[0].Provider != "a" || calls[0].Error == "" || calls[1].Provider != "b" || calls[1].Error != "" {
		t.Fatalf("calls = %+v, want a's failure then b's answer", calls)
	}
	if !strings.Contains(calls[0].Verdict, "tried the next candidate") {
		t.Errorf("failed attempt's verdict = %q", calls[0].Verdict)
	}
}

// When every member fails, each failure is recorded, in order.
func TestDecisionsClassifierRecordsEveryFailure(t *testing.T) {
	providers := map[string]types.ProviderConfig{"a": decisionsProvider("a"), "b": decisionsProvider("b")}
	aliases := map[string]router.Alias{"jev": {Name: "jev", Type: "group", Select: "ordered", Members: []router.AliasMember{
		{Provider: "a", Model: "x"}, {Provider: "b", Model: "y"},
	}}}
	client := &fakeDecisionClient{errs: map[string]error{"a": errors.New("down"), "b": errors.New("down too")}}
	c := NewDecisionsClassifier("d", router.NewAliasResolver(aliases, providers, nil, nil), &Target{Alias: "jev"}, client, providers,
		[]DecisionQuestionConfig{{Name: "domain", Axis: AxisDomain, Type: types.DecisionChoice, Labels: domainLabels(), Escape: "none"}},
		NewHeuristicClassifier("fb", AxisDomain, nil), 5*time.Second)

	sig, _ := c.Classify(context.Background(), testRequest())
	calls := sig.ClassifierCalls
	if len(calls) != 2 || calls[0].Provider != "a" || calls[1].Provider != "b" || calls[0].Error == "" || calls[1].Error == "" {
		t.Fatalf("calls = %+v, want both failures in order", calls)
	}
	if strings.Contains(calls[1].Verdict, "next candidate") {
		t.Error("the last failure is not followed by another candidate")
	}
}

// Only a decisions reply that answers nothing is unusable (#144). One that
// answers some questions has an error naming the rest, and its answers count.
func TestDecisionsClassifierMarksUnusableReply(t *testing.T) {
	for name, tc := range map[string]struct {
		answers  map[string]types.DecisionAnswer
		unusable bool
	}{
		"nothing usable": {map[string]types.DecisionAnswer{"domain": choice("no-such-label", 0.9, nil)}, true},
		"partly":         {map[string]types.DecisionAnswer{"domain": choice("chat", 0.9, nil)}, false},
	} {
		c := twoQuestionClassifier(&fakeDecisionClient{responses: map[string]*types.DecisionResponse{testProvider: decisionReply(tc.answers)}})
		sig, _ := c.Classify(context.Background(), testRequest())
		if len(sig.ClassifierCalls) != 1 {
			t.Fatalf("%s: %d calls, want 1", name, len(sig.ClassifierCalls))
		}
		if call := sig.ClassifierCalls[0]; call.Error == "" || call.Unusable != tc.unusable {
			t.Errorf("%s: error %q, unusable %v; want an error and unusable %v", name, call.Error, call.Unusable, tc.unusable)
		}
	}
}
