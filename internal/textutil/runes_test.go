package textutil

import "testing"

type cutCase struct {
	in   string
	n    int
	want string
}

func checkCuts(t *testing.T, name string, f func(string, int) string, cases []cutCase) {
	t.Helper()
	for _, c := range cases {
		if got := f(c.in, c.n); got != c.want {
			t.Errorf("%s(%q, %d) = %q, want %q", name, c.in, c.n, got, c.want)
		}
	}
}

func TestCutRunes(t *testing.T) {
	checkCuts(t, "CutRunes", CutRunes, []cutCase{
		{"", 5, ""}, {"abc", 3, "abc"}, {"abcd", 3, "abc"}, {"ééé", 2, "éé"},
		{"abc", 0, ""}, {"abc", -1, ""},
	})
}

func TestEllipsizeRunes(t *testing.T) {
	checkCuts(t, "EllipsizeRunes", EllipsizeRunes, []cutCase{
		{"", 5, ""}, {"abc", 3, "abc"}, {"abcd", 3, "ab…"}, {"ééé", 2, "é…"},
		{"ab", 1, "…"}, {"abc", 0, ""},
	})
}

func TestTruncateMark(t *testing.T) {
	checkCuts(t, "TruncateMark", TruncateMark, []cutCase{
		{"", 5, ""}, {"abc", 3, "abc"}, {"abcd", 3, "abc…"}, {"ééé", 2, "éé…"},
		{"abc", 0, "…"},
	})
}
