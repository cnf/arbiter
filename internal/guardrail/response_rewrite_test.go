package guardrail

import (
	"context"
	"testing"

	arbitererrors "github.com/cnf/arbiter/pkg/errors"
	"github.com/cnf/arbiter/pkg/types"
)

func TestResponseRewriteActsOnEveryMatch(t *testing.T) {
	cases := []struct {
		name, match, mode, action, replacement, in, want string
	}{
		{"strip", "x+", "regex", "strip", "", "axbxxc", "abc"},
		{"replace", "secret", "regex", "replace", "[gone]", "secret and secret", "[gone] and [gone]"},
		{"replacement containing the match", "a", "regex", "replace", "aa", "a-a", "aa-aa"},
		{"line prefix", "note:", "line_prefix", "strip", "", "Note: a\nb\nnote: c", " a\nb\n c"},
		{"paragraphs", "bad", "regex", "strip_paragraph", "", "one\nbad bad\ntwo\nbad\nthree", "one\n\ntwo\n\nthree"},
		{"adjacent paragraphs", "bad", "regex", "strip_paragraph", "", "bad\nbad\nend", "end"},
		{"only the match", "bad", "exact", "strip", "", " BAD ", ""},
		{"empty regex matches", "z*", "regex", "replace", "-", "abc", "abc"},
		{"no match", "nope", "regex", "strip", "", "text", "text"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			g, err := NewResponseRewriteGuardrail("t", c.match, c.mode, c.action, c.replacement, "", 0)
			if err != nil {
				t.Fatal(err)
			}
			resp := &types.NormalizedResponse{Content: []types.ContentBlock{
				{Type: "thinking", Text: c.in},
				types.TextBlock(c.in),
			}}
			got, err := g.ApplyPost(context.Background(), resp, types.Route{})
			if err != nil {
				t.Fatal(err)
			}
			if got.Content[1].Text != c.want {
				t.Errorf("text = %q, want %q", got.Content[1].Text, c.want)
			}
			if got.Content[0].Text != c.in {
				t.Errorf("reasoning was changed to %q", got.Content[0].Text)
			}
		})
	}
}

func TestResponseRewriteBlocks(t *testing.T) {
	g, err := NewResponseRewriteGuardrail("t", "bad", "regex", "block", "", "", 451)
	if err != nil {
		t.Fatal(err)
	}
	_, err = g.ApplyPost(context.Background(), &types.NormalizedResponse{Content: []types.ContentBlock{types.TextBlock("a bad reply")}}, types.Route{})
	if err == nil || arbitererrors.StatusFor(err) != 451 {
		t.Fatalf("err = %v, want a refusal with status 451", err)
	}
}
