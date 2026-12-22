package ui

import "testing"

// TestFmtBytes checks the SI-prefix boundaries (#63's tool-defs size
// display): decimal (1000-based) units, not binary (1024-based) ones, to
// match how fmtChars/fmtTokens already size things on this page.
func TestFmtBytes(t *testing.T) {
	cases := []struct {
		n    int
		want string
	}{
		{0, "0 B"},
		{999, "999 B"},
		{1000, "1.0 kB"},
		{1500, "1.5 kB"},
		{999_999, "1000.0 kB"},
		{1_000_000, "1.0 MB"},
		{2_500_000, "2.5 MB"},
		{1_000_000_000, "1.0 GB"},
	}
	for _, c := range cases {
		if got := fmtBytes(c.n); got != c.want {
			t.Errorf("fmtBytes(%d) = %q, want %q", c.n, got, c.want)
		}
	}
}

// Per-request costs keep full precision but write the virtual part in ¤
// (#94), the transcript row's and inspector's compact form.
func TestFmtCostMarkKeepsPrecision(t *testing.T) {
	for _, tc := range []struct {
		list, real float64
		want       string
	}{
		{0, 0, "$0"},
		{0.0185, 0.0185, "$0.0185"},
		{5.0952, 0, "\u00a45.0952"},
		{5.1137, 0.0185, "$0.0185 (+\u00a45.0952)"},
		{0.002, 0, "\u00a40.002000"},
	} {
		if got := fmtCostMark(tc.list, tc.real); got != tc.want {
			t.Errorf("fmtCostMark(%v, %v) = %q, want %q", tc.list, tc.real, got, tc.want)
		}
	}
}

// Transcript rows write a sub-cent cost in cents to three decimals instead of
// "$0.000767" (user request); a cent and up keeps the dollar form, a virtual
// amount keeps its ¤, and a nonzero amount never rounds to a free-looking 0.
func TestFmtCostCentsForSubCentRows(t *testing.T) {
	for _, tc := range []struct {
		list, real float64
		want       string
	}{
		{0, 0, "$0"},
		{0.000767, 0.000767, "¢0.077"},
		{0.0099, 0.0099, "¢0.990"},
		{0.0185, 0.0185, "$0.0185"},
		{0.000002, 0.000002, "<¢0.001"},
		{0.002, 0, "\u00a4¢0.200"},
		{5.1137, 0.0185, "$0.0185 (+\u00a45.0952)"},
		{0.0185 + 0.000767, 0.0185, "$0.0185 (+\u00a4¢0.077)"},
	} {
		if got := fmtCostCents(tc.list, tc.real); got != tc.want {
			t.Errorf("fmtCostCents(%v, %v) = %q, want %q", tc.list, tc.real, got, tc.want)
		}
	}
}

// Sessions-page summary costs round to cents (#114); a nonzero amount below
// half a cent must not read as free, and the real/virtual split survives with
// the virtual part written in ¤ rather than labelled "virtual".
func TestFmtCost2RoundsToCents(t *testing.T) {
	for _, tc := range []struct {
		list, real float64
		want       string
	}{
		{0, 0, "$0.00"},
		{0.004, 0.004, "<$0.01"},
		{0.005, 0.005, "$0.01"},
		{1.23456, 1.23456, "$1.23"},
		{2.1, 0, "\u00a42.10"},
		{2.5, 0.4, "$0.40 (+\u00a42.10)"},
		{0.003, 0, "<\u00a40.01"},
	} {
		if got := fmtCost2(tc.list, tc.real); got != tc.want {
			t.Errorf("fmtCost2(%v, %v) = %q, want %q", tc.list, tc.real, got, tc.want)
		}
	}
}
