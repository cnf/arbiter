package upstream

import (
	"encoding/json"
	"fmt"
	"sort"

	"github.com/cnf/arbiter/pkg/types"
)

// OpenAI's Decisions API (POST /v1/decisions, #127) asks the same three kinds
// of question as System One, in a different shape:
//
//	System One                          OpenAI
//	state                               input
//	questions: {name: {...}}            questions: [{name, ...}]
//	noul -> answer.noul                 predicate -> answer.probability
//	choice criteria: {value: desc}      choices: [{value, description}]
//	score criteria: [desc, ...]         levels: [{label, description}]
//	answers: {name: {...}}              answers: [{name, ...}]
//	probabilities: {value: p}           probabilities: [{value, probability}]
//
// The classifier keeps building and reading the System One form; these two
// functions translate it at the wire, so nothing above the HTTP call knows
// which vendor answered.

type openAIDecisionRequest struct {
	Model     string                   `json:"model"`
	Input     interface{}              `json:"input"`
	Questions []openAIDecisionQuestion `json:"questions"`
}

type openAIDecisionQuestion struct {
	Type         string               `json:"type"`
	Name         string               `json:"name"`
	Instructions string               `json:"instructions,omitempty"`
	Choices      []openAIDecisionPick `json:"choices,omitempty"`
	Levels       []openAIDecisionPick `json:"levels,omitempty"`
}

// openAIDecisionPick is a choice ({value, description}) or a score level
// ({label, description}).
type openAIDecisionPick struct {
	Value       string `json:"value,omitempty"`
	Label       string `json:"label,omitempty"`
	Description string `json:"description,omitempty"`
}

type openAIDecisionResponse struct {
	Model   string `json:"model"`
	Answers []struct {
		Type          string          `json:"type"`
		Name          string          `json:"name"`
		Probability   float64         `json:"probability"`
		Choice        string          `json:"choice"`
		Score         float64         `json:"score"`
		Confidence    float64         `json:"confidence"`
		Probabilities json.RawMessage `json:"probabilities"`
	} `json:"answers"`
	Usage struct {
		InputTokens  int `json:"input_tokens"`
		OutputTokens int `json:"output_tokens"`
	} `json:"usage"`
}

// openAIDecisionPredicate is OpenAI's name for a yes/no question.
const openAIDecisionPredicate = "predicate"

// toOpenAIDecisionRequest re-shapes a System One request. Questions are
// sorted by name so the body is stable across calls.
func toOpenAIDecisionRequest(req *types.DecisionRequest) (*openAIDecisionRequest, error) {
	out := &openAIDecisionRequest{Model: req.Model, Input: req.State}
	names := make([]string, 0, len(req.Questions))
	for n := range req.Questions {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		q := req.Questions[n]
		oq := openAIDecisionQuestion{Name: n, Instructions: q.Instructions}
		switch q.Type {
		case types.DecisionNoul:
			oq.Type = openAIDecisionPredicate
		case types.DecisionChoice:
			oq.Type = types.DecisionChoice
			criteria, ok := q.Criteria.(map[string]string)
			if !ok {
				return nil, fmt.Errorf("decisions: question %q: choice criteria must be a value->description map", n)
			}
			values := make([]string, 0, len(criteria))
			for v := range criteria {
				values = append(values, v)
			}
			sort.Strings(values)
			for _, v := range values {
				oq.Choices = append(oq.Choices, openAIDecisionPick{Value: v, Description: criteria[v]})
			}
		case types.DecisionScore:
			oq.Type = types.DecisionScore
			levels, ok := q.Criteria.([]string)
			if !ok {
				return nil, fmt.Errorf("decisions: question %q: score criteria must be an ordered list", n)
			}
			// Order is the data: level i stays index i, so OpenAI's score
			// (a weighted index) means what System One's does.
			for _, l := range levels {
				oq.Levels = append(oq.Levels, openAIDecisionPick{Label: l})
			}
		default:
			return nil, fmt.Errorf("decisions: question %q: unknown type %q", n, q.Type)
		}
		out.Questions = append(out.Questions, oq)
	}
	return out, nil
}

// fromOpenAIDecisionResponse reads an OpenAI reply into the System One
// shape the classifier resolves.
func fromOpenAIDecisionResponse(body []byte) (*types.DecisionResponse, error) {
	var r openAIDecisionResponse
	if err := json.Unmarshal(body, &r); err != nil {
		return nil, err
	}
	out := &types.DecisionResponse{
		Model:   r.Model,
		Answers: make(map[string]types.DecisionAnswer, len(r.Answers)),
		Usage:   types.DecisionUsage{InputTokens: r.Usage.InputTokens, OutputTokens: r.Usage.OutputTokens},
	}
	for _, a := range r.Answers {
		ans := types.DecisionAnswer{Choice: a.Choice, Score: a.Score, Confidence: a.Confidence}
		switch a.Type {
		case openAIDecisionPredicate:
			ans.Type = types.DecisionNoul
			ans.Noul = a.Probability
		default:
			ans.Type = a.Type
		}
		// [{value, probability}] (choice: value is the option; score: value is
		// the level index) -> {value: probability}. Kept for the record; the
		// classifier resolves from choice/score/confidence.
		var probs []struct {
			Value       interface{} `json:"value"`
			Probability float64     `json:"probability"`
		}
		if len(a.Probabilities) > 0 && json.Unmarshal(a.Probabilities, &probs) == nil {
			ans.Probabilities = make(map[string]float64, len(probs))
			for _, p := range probs {
				ans.Probabilities[fmt.Sprint(p.Value)] = p.Probability
			}
		}
		out.Answers[a.Name] = ans
	}
	return out, nil
}
