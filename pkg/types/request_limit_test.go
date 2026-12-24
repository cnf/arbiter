package types

import "testing"

func TestRequestLimitMatches(t *testing.T) {
	for _, tt := range []struct {
		pattern, model string
		want           bool
	}{
		{"*:free", "vendor/model:free", true},
		{"*:free", "vendor/model", false},
		{"*:free", "vendor/model:free:extra", false},
		{"vendor/*", "vendor/a/b", true},
		{"vendor/*", "other/a", false},
		{"a*b*c", "a1b2c", true},
		{"a*b*c", "a1c2b", false},
		{"ab*ba", "aba", false}, // the two ends must not overlap
		{"*", "anything", true},
		{"exact", "exact", true},
		{"exact", "exact:free", false},
	} {
		if got := (RequestLimit{Models: []string{tt.pattern}}).Matches(tt.model); got != tt.want {
			t.Errorf("%q matches %q = %v, want %v", tt.pattern, tt.model, got, tt.want)
		}
	}
	if !(RequestLimit{}).Matches("any") {
		t.Error("a limit naming no models must cover all of them")
	}
}
