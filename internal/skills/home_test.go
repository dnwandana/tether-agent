package skills

import "testing"

func TestExpandHomeParity(t *testing.T) {
	t.Setenv("HOME", "/h")
	for _, c := range []struct{ in, want string }{
		{"~", "/h"},
		{"~/x/y", "/h/x/y"},
		{"~x", "~x"},
		{"/abs/~/x", "/abs/~/x"},
		{"rel/x", "rel/x"},
		{"", ""},
	} {
		if got := expandHome(c.in); got != c.want {
			t.Errorf("expandHome(%q) = %q, want %q", c.in, got, c.want)
		}
	}
	t.Setenv("HOME", "")
	if got := expandHome("~/x"); got != "~/x" {
		t.Errorf("expandHome(%q) = %q, want %q", "~/x", got, "~/x")
	}
}
