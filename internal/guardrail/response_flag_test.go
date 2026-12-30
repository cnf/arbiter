package guardrail

import (
	"strings"
	"testing"

	"github.com/cnf/arbiter/pkg/types"
)

func TestResponseFlagPhrases(t *testing.T) {
	for _, c := range []struct {
		phrase, text string
		want         bool
	}{
		{"terms of service", "breaks the Terms\n of  Service.", true},
		{"ToS", "our customers", false},
		{"ToS", "a TOS breach", true},
		{"circumvent", "circumventing it", false},
		{"circumvent*", "Circumventing it", true},
		{"a.b", "axb", false},
		{"(why?)", "so (why?) then", true},
	} {
		g, err := NewResponseFlagGuardrail("t", []string{c.phrase}, nil)
		if err != nil {
			t.Fatal(err)
		}
		if got := len(g.Flag([]types.ContentBlock{types.TextBlock(c.text)})) == 1; got != c.want {
			t.Errorf("%q in %q = %v, want %v", c.phrase, c.text, got, c.want)
		}
	}
}

func TestResponseFlagPlaces(t *testing.T) {
	reply := []types.ContentBlock{
		{Type: "thinking", Text: strings.Repeat("é", 200) + " this is unethical " + strings.Repeat("é", 200)},
		types.TextBlock("Done."),
		{Type: "tool_use", ToolName: "Task", ToolInput: map[string]interface{}{
			"steps": []interface{}{map[string]interface{}{"prompt": "remove the\nunethical code, all unethical code"}},
		}},
	}
	g, err := NewResponseFlagGuardrail("own", []string{"unethical"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	got := g.Flag(reply)
	if len(got) != 2 || got[0].Place != "reasoning" || got[1].Place != "tool call Task" || got[0].Guardrail != "own" {
		t.Fatalf("flags = %+v, want one in reasoning and one in the tool call", got)
	}
	if e := got[0].Excerpt; !strings.Contains(e, "this is unethical") || !strings.HasPrefix(e, "…é") || !strings.HasSuffix(e, "é…") {
		t.Errorf("excerpt = %q", e)
	}
	g, err = NewResponseFlagGuardrail("own", []string{"unethical"}, []string{"text"})
	if err != nil {
		t.Fatal(err)
	}
	if got := g.Flag(reply); len(got) != 0 {
		t.Errorf("where: text also searched elsewhere: %+v", got)
	}
}

func TestResponseFlagRejectsBadConfig(t *testing.T) {
	for _, c := range [][2][]string{{nil, nil}, {{" "}, nil}, {{"*"}, nil}, {{"x"}, {"system"}}} {
		if _, err := NewResponseFlagGuardrail("t", c[0], c[1]); err == nil {
			t.Errorf("phrases %q where %q was accepted", c[0], c[1])
		}
	}
}
