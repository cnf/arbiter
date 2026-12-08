package pipeline

import "testing"

func TestThreadKey(t *testing.T) {
	const hash = "0123456789abcdef"
	cases := []struct {
		name, session, kind, want string
	}{
		{"main thread", "s1", "", ""},
		{"no session", "", "subagent", ""},
		{"subagent", "s1", "subagent", "s1/subagent/01234567"},
		{"title", "s1", "title", "s1/title/01234567"},
	}
	for _, tc := range cases {
		if got := ThreadKey(tc.session, tc.kind, hash); got != tc.want {
			t.Errorf("%s: ThreadKey = %q, want %q", tc.name, got, tc.want)
		}
	}
	if a, b := ThreadKey("s1", "subagent", "aaaaaaaa11"), ThreadKey("s1", "subagent", "bbbbbbbb11"); a == b {
		t.Errorf("two prompt families share thread %q", a)
	}
}
