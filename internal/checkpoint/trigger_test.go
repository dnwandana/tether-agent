package checkpoint

import (
	"encoding/json"
	"reflect"
	"testing"
)

// TestDestructivePatterns checks the Hermes command patterns and the overwrite rule. The
// overwrite rule does not match N>&M or >/dev/null.
func TestDestructivePatterns(t *testing.T) {
	for cmd, want := range map[string]bool{
		"rm -f a.txt":                       true,
		"rmdir old":                         true,
		"cp a b":                            true,
		"install -m 644 a /usr/x":           true,
		"mv a b":                            true,
		"sed -i 's/a/b/' main.go":           true,
		"truncate -s 0 app.log":             true,
		"dd if=/dev/zero of=x bs=1 count=1": true,
		"shred -u key.txt":                  true,
		"git reset --hard HEAD":             true,
		"git clean -fd":                     true,
		"git checkout -- main.go":           true,
		"make && rm -rf dist":               true,
		"x=1; mv a b":                       true,
		"false || cp a b":                   true,
		"echo hi > out.txt":                 true,
		"echo hi >out.txt":                  true,
		"cat a >| b":                        true,
		"ls -la":                            false,
		"sed 's/a/b/' main.go":              false,
		"git status":                        false,
		"git checkoutx":                     false,
		"grep -rn form .":                   false,
		"echo hi >> out.txt":                false,
		"go test ./... 2>&1":                false,
		"make >/dev/null 2>&1":              false,
		"make > /dev/null":                  false,
		"make &>/dev/null":                  false,
		"echo hi >&2":                       false,
		"cat a | tee b":                     false,
	} {
		if got := destructive(cmd); got != want {
			t.Errorf("destructive(%q) = %v, want %v", cmd, got, want)
		}
	}
}

func TestTargetsFileTools(t *testing.T) {
	t.Setenv("HOME", "/h")
	for _, c := range []struct {
		tool, args, workDir string
		want                []string
	}{
		{"write_file", `{"path":"/p/src/a.go","content":"x"}`, "/w", []string{"/p/src"}},
		{"write_file", `{"path":"src/a.go","content":"x"}`, "/w", []string{"/w/src"}},
		{"patch", `{"path":"~/proj/x.go","old_string":"a","new_string":"b"}`, "/w", []string{"/h/proj"}},
		{"patch", `{"path":"/p/../q/x.go"}`, "/w", []string{"/q"}},
		{"write_file", `{"path":""}`, "/w", nil},
		{"write_file", `{"path":"a.go"}`, "", nil},
		{"write_file", `{bad`, "/w", nil},
		{"read_file", `{"path":"/p/a.go"}`, "/w", nil},
		{"acp_delegate", `{"task":"x"}`, "/w", nil},
	} {
		got := Targets(c.tool, json.RawMessage(c.args), c.workDir)
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("Targets(%s, %s, %q) = %v, want %v", c.tool, c.args, c.workDir, got, c.want)
		}
	}
}

func TestTargetsTerminal(t *testing.T) {
	t.Setenv("HOME", "/h")
	for _, c := range []struct {
		args, workDir string
		want          []string
	}{
		{`{"command":"ls -la"}`, "/h", nil},
		{`{"command":"rm a.txt","background":true}`, "/h", nil},
		{`{"command":"rm a.txt"}`, "/h", []string{"/h"}},
		{`{"command":"rm a.txt"}`, "", nil},
		{`{"command":"rm a.txt","workdir":"/p/app"}`, "/h", []string{"/p/app"}},
		{`{"command":"rm a.txt","workdir":"sub"}`, "/h", []string{"/h/sub"}},
		{`{"command":"cd /p/app && rm -rf dist"}`, "/h", []string{"/p/app"}},
		{`{"command":"cd ~/app; sed -i s/a/b/ main.go"}`, "/w", []string{"/h/app"}},
		{`{"command":"cd \"/p/my app\" && rm x"}`, "/h", []string{"/p/my app"}},
		{`{"command":"cd src && rm x","workdir":"/p/app"}`, "/h", []string{"/p/app/src"}},
		{`{"command":"sed -i s/a/b/ /p/app/main.go"}`, "/h", []string{"/h", "/p/app"}},
		{`{"command":"cd /p/app && cp /q/x.txt /r/out/"}`, "/h", []string{"/p/app", "/q", "/r/out"}},
		{`{"command":"cd /p/app && rm a.txt > /dev/null 2>&1"}`, "/h", []string{"/p/app"}},
		{`{"command":"cd /p/app && echo x > /p/app/b/c.txt"}`, "/h", []string{"/p/app", "/p/app/b"}},
		{`{"command":"cd $PROJ && rm x"}`, "/h", nil},
		{`{"command":"cd /p || exit; rm x"}`, "/h", nil},
		{`{"command":"cd /p && make && cd /q && rm x"}`, "/h", nil},
		{`{"command":"cd && rm x"}`, "/h", nil},
		{`{"command":"echo hi 2>&1 >/dev/null"}`, "/h", nil},
		{`{bad`, "/h", nil},
	} {
		got := Targets("terminal", json.RawMessage(c.args), c.workDir)
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("Targets(terminal, %s, %q) = %v, want %v", c.args, c.workDir, got, c.want)
		}
	}
}
