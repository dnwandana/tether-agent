package media

import "testing"

func TestExpandHomeParity(t *testing.T) {
	t.Setenv("HOME", "/h")
	for _, c := range []struct{ in, want string }{
		{"~/m/a.png", "/h/m/a.png"},
		{"~", "~"},
		{"~x", "~x"},
		{"/abs", "/abs"},
	} {
		if got := expandHome(c.in); got != c.want {
			t.Errorf("expandHome(%q) = %q, want %q", c.in, got, c.want)
		}
	}
	t.Setenv("HOME", "")
	if got := expandHome("~/m"); got != "~/m" {
		t.Errorf("expandHome with no HOME = %q, want ~/m", got)
	}
}
