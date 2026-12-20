package ui

import "testing"

// A title reply in a shape JSON rejects (a fenced, unquoted-key object) must
// still yield the bare title, not "```json { title: ..." in the lane header.
func TestTitleFromReplyAcceptsLooseShapes(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{`{"title": "Fix the router"}`, "Fix the router"},
		{"```json\n{ title: \"some title\"}\n```", "some title"},
		{"```\n{\"title\": \"fenced strict\"}\n```", "fenced strict"},
		{`{ title: "some title"}`, "some title"},
		{`{'title': 'single quoted'}`, "single quoted"},
		{`{title: bare words here}`, "bare words here"},
		{`{"Title": "Capital key"}`, "Capital key"},
		{`{"title": "has \"quotes\" inside"}`, `has "quotes" inside`},
		{"Title: plain line", "plain line"},
		{`"Quoted plain title"`, "Quoted plain title"},
		{"Just a   title\n", "Just a title"},
		{`{"summary": "no title key"}`, `{"summary": "no title key"}`},
	} {
		if got := titleFromReply(tc.in); got != tc.want {
			t.Errorf("titleFromReply(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}
