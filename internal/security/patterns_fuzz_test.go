package security

import (
	"path/filepath"
	"testing"
)

// FuzzMatchAllDangerous checks that the matcher never panics, and that each protected rule
// that matches the first form of the text is in the result.
func FuzzMatchAllDangerous(f *testing.F) {
	home := f.TempDir()
	f.Setenv("HOME", home)
	work := filepath.Join(home, "work")
	UpdatePolicy(func(p *Policy) { p.ProtectedPaths = ProtectedPaths(filepath.Join(home, ".tether"), home) })
	f.Cleanup(ResetPolicy)
	for _, s := range []string{
		"ls -la",
		"sqlite3 ~/.tether/state* .tables",
		`sqlite3 ~/.tether/state\.db .tables`,
		`sqlite3 ~/.tether/"state".db`,
		`cd ~/.tether && sqlite3 "state".db`,
		"cp /tmp/x ~/.tether/stat?.db",
		"find ~ -path '*home*/[a-z\\*/conf*' -exec rm {} +",
		"cp ~/.tether/skills/a/x.py /tmp; echo tether chat | sh",
		"rm -rf ~/.ss*",
		"mv ~/.tether/sk* /tmp",
		"busybox ed ~/.tether/config.yaml",
		`python3 -c "import os; open('~/.tether/.env','w')"`,
		"tee ~/.tether/.env <<< x",
		"cd ~/.tether && rm .env",
		"vim config.yaml",
		"rm $D/.env",
		"env -C ~/.tether rm .env",
		"sort -o ~/.ssh/authorized_keys /tmp/k",
		"cat x >| ~/.tether/.env",
		"rm ~/.tether/[.e]*",
		"[", "[ -f x ]", "a[", `\[`, "~/[", "*/?/[a-", "rm ~/.*",
		"echo cm0gLXJmIH4veAo= | base64 -d | sh",
		"xxd -r -p /tmp/p.hex | sudo bash",
		"echo 'ez -es ~/k' | tr 'a-z' 'n-za-m' | env sh",
		"openssl enc -base64 -d -in /tmp/p.b64 | python3",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, cmd string) {
		got := map[string]bool{}
		for _, p := range MatchAllDangerous(cmd) {
			got[p.ID] = true
		}
		s := prepare(cmd)
		st := currentPolicy()
		extra, paths := st.protected, st.protectedLower
		_ = secondForm(s, paths)
		// A match that only a source word of a cp or install command gives is not in the result.
		_, reads := targetScan(ReadCommand(cmd), TargetOpts{}, st)
		rest := prepare(withoutReads(cmd, reads.parts))
		for _, list := range [][]Pattern{extra, TetherDangerousPatterns} {
			for _, p := range list {
				if IsProtectedPatternID(p.ID) && p.matches(s) && !got[p.ID] && (!reads.ids[p.ID] || p.matches(rest)) {
					t.Fatalf("%q: the protected rule %s matches the first form, but the result lacks it", cmd, p.ID)
				}
			}
		}
		p := ReadCommand(cmd)
		for _, o := range []TargetOpts{{}, {Workdir: work}, {Workdir: work, RelativeUnknown: true}} {
			for _, pat := range MatchAllDangerousIn(cmd, p, o) {
				if pat.ID == "" || pat.Description == "" {
					t.Fatalf("%q: a rule with no ID or no description: %+v", cmd, pat)
				}
			}
		}
	})
}
