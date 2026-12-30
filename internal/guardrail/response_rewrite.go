package guardrail

import (
	"context"
	"fmt"

	arbitererrors "github.com/cnf/arbiter/pkg/errors"
	"github.com/cnf/arbiter/pkg/types"
)

// ResponseRewriteGuardrail matches text in the model's reply and strips,
// replaces or blocks it (#152). It takes prompt_rewrite's options, except
// where: a reply has only its text to search. Reasoning and tool calls are
// left alone.
//
// Unlike prompt_rewrite it acts on every match, not only the first: a client
// preamble occurs once, but a reply can repeat the text to be removed.
type ResponseRewriteGuardrail struct {
	rule *PromptRewriteGuardrail
}

// NewResponseRewriteGuardrail builds the guardrail from config values already
// extracted by the caller.
func NewResponseRewriteGuardrail(
	name, match, mode, action, replacement, paragraphBoundary string,
	blockStatus int,
) (*ResponseRewriteGuardrail, error) {
	rule, err := newRewrite("response_rewrite", name, match, mode, action, replacement, paragraphBoundary, blockStatus, nil)
	if err != nil {
		return nil, err
	}
	return &ResponseRewriteGuardrail{rule: rule}, nil
}

func (g *ResponseRewriteGuardrail) Name() string { return g.rule.name }

func (g *ResponseRewriteGuardrail) ApplyPost(_ context.Context, resp *types.NormalizedResponse, _ types.Route) (*types.NormalizedResponse, error) {
	for i := range resp.Content {
		b := &resp.Content[i]
		if b.Type != "text" {
			continue
		}
		if g.rule.action == actionBlock {
			if g.rule.find(b.Text) != nil {
				return nil, arbitererrors.NewGuardrailError(
					fmt.Sprintf("guardrail %q: reply blocked by text match", g.rule.name), g.rule.blockStatus, nil)
			}
			continue
		}
		b.Text = g.rule.rewriteAll(b.Text)
	}
	return resp, nil
}

// rewriteAll applies the action to every match in text.
func (g *PromptRewriteGuardrail) rewriteAll(text string) string {
	var spans [][2]int
	for _, loc := range g.matcher.FindAll(text) {
		start, end := loc[0], loc[1]
		if g.action == actionStripParagraph {
			start, end = g.enclosingParagraph(text, loc)
		}
		// Two matches in one paragraph widen to the same span.
		if n := len(spans); n > 0 && start < spans[n-1][1] {
			spans[n-1][1] = max(spans[n-1][1], end)
			continue
		}
		spans = append(spans, [2]int{start, end})
	}
	// Last to first, so the offsets of the earlier spans stay valid.
	for i := len(spans) - 1; i >= 0; i-- {
		// tidySeam may have trimmed newlines this span ended in.
		before, after := text[:spans[i][0]], text[min(spans[i][1], len(text)):]
		switch g.action {
		case actionStripParagraph:
			text = tidySeam(before, after)
		case actionReplace:
			text = before + g.replacement + after
		default:
			text = before + after
		}
	}
	return text
}
