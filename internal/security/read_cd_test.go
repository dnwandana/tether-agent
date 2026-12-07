package security

import "testing"

func TestCdOutsideMain(t *testing.T) {
	for _, c := range []struct {
		cmd  string
		want bool
	}{
		{"cd x && ls", false},
		{"cd x; rm a", false},
		{"ls | grep a", false},
		{"(cd x; ls)", true},
		{"echo $(cd x)", true},
		{"cat <(cd x; ls)", true},
		{"cd x | true", true},
		{"cd x &", true},
		{"f() { cd x; }", true},
		{"coproc cd x", true},
		{`$'c\x64' x | true`, true},
		{"$c x", true}, // Read is false
	} {
		if got := ReadCommand(c.cmd).CdOutsideMain; got != c.want {
			t.Errorf("ReadCommand(%q).CdOutsideMain = %v, want %v", c.cmd, got, c.want)
		}
	}
}
