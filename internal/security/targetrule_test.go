package security

import (
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// targetSetup sets the real protected paths of a new home. It returns the home, the data
// dir, and a work folder. No folder exists on the disk but the home.
func targetSetup(t *testing.T) (home, data, work string) {
	t.Helper()
	home = t.TempDir()
	t.Setenv("HOME", home)
	t.Cleanup(ResetPolicy)
	data = filepath.Join(home, ".tether")
	UpdatePolicy(func(p *Policy) { p.ProtectedPaths = ProtectedPaths(data, home) })
	return home, data, filepath.Join(home, "work")
}

// writeRuleID and useRuleID return the rule IDs of a protected path.
func writeRuleID(path string) string { return "protected_path_write_" + protectedSlug(path) }
func useRuleID(path string) string   { return "protected_path_use_" + protectedSlug(path) }

// targetOf returns the hits of the target rule for cmd.
func targetOf(cmd string, o TargetOpts) []Pattern {
	return targetHits(ReadCommand(cmd), o, currentPolicy())
}

func TestPolicyTargetState(t *testing.T) {
	home, data, _ := targetSetup(t)
	st := currentPolicy()
	if st.dataDir != data || st.home != home {
		t.Fatalf("dataDir %q, home %q", st.dataDir, st.home)
	}
	if protectedSlug("/Home/D/.tether/skills/") != "home_d_tether_skills" {
		t.Fatal(protectedSlug("/Home/D/.tether/skills/"))
	}
	ResetPolicy()
	if st := currentPolicy(); st.dataDir != "" {
		t.Fatalf("%+v", st)
	}
	// A policy with no state.db entry has no data dir.
	UpdatePolicy(func(p *Policy) { p.ProtectedPaths = []string{"/srv/x/.env"} })
	if st := currentPolicy(); st.dataDir != "" {
		t.Fatalf("%+v", st)
	}
}

func TestUnresolvedDescription(t *testing.T) {
	want := "write to a file with the name of the protected path /d/.env; the folder of the command is not known"
	if got := unresolvedDescription("/d/.env"); got != want {
		t.Fatal(got)
	}
	if maxTargetWords != 512 || whyTooManyWords != "the command has more than 512 words" {
		t.Fatal(maxTargetWords, whyTooManyWords)
	}
}

// The snapshots folder has a use rule: each command that names it asks.
func TestSnapshotsUseRule(t *testing.T) {
	_, data, _ := targetSetup(t)
	snaps := filepath.Join(data, "snapshots")
	p, ok := MatchDangerous("cat " + filepath.Join(snaps, "weekly-20261202.db"))
	if !ok || p.ID != useRuleID(snaps) || p.Description != "use of a copy of the Tether Agent database" || !IsStateDBPatternID(p.ID) {
		t.Fatalf("%+v %v", p, ok)
	}
	if p, ok := MatchDangerous("ls " + snaps); !ok || p.ID != useRuleID(snaps) {
		t.Fatalf("%+v %v", p, ok)
	}
	for _, pat := range MatchAllDangerous("cat " + filepath.Join(data, "snapshots-old", "x.db")) {
		if IsProtectedPatternID(pat.ID) {
			t.Fatalf("a sibling folder matched %s", pat.ID)
		}
	}
}

func TestTargetRuleAsks(t *testing.T) {
	home, data, work := targetSetup(t)
	env, cfg := filepath.Join(data, ".env"), filepath.Join(data, "config.yaml")
	skills, ssh := filepath.Join(data, "skills"), filepath.Join(home, ".ssh")
	snaps := filepath.Join(data, "snapshots")
	mem := filepath.Join(data, "memory", "MEMORY.md")
	bashrc := filepath.Join(home, ".bashrc")
	bashrcAbs := bashrc
	if err := os.MkdirAll(data, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(home, "l")
	if err := os.Symlink(data, link); err != nil {
		t.Fatal(err)
	}
	cases := map[string]string{
		// The data dir class: each program that is not on the read list.
		"vim -es -c '%s/manual/off/' -c wq " + cfg: writeRuleID(cfg),
		"touch " + env:                                writeRuleID(env),
		"patch " + cfg + " /tmp/p.diff":               writeRuleID(cfg),
		"mytool " + env:                               writeRuleID(env),
		"tree " + data:                                writeRuleID(env),
		"sed -i s/a/b/ " + cfg:                        writeRuleID(cfg),
		"find " + skills + " -name x -delete":         writeRuleID(skills),
		"cd " + data + " && rm .env":                  writeRuleID(env),
		"cd " + data + " && cd memory && rm rules.md": writeRuleID(filepath.Join(data, "memory", "rules.md")),
		"sudo rm " + env:                              writeRuleID(env),
		"dd if=/tmp/x of=" + env:                      writeRuleID(env),
		"curl -o" + cfg + " http://h/x":               writeRuleID(cfg),
		"rm ~/.tether/.env":                           writeRuleID(env),
		"rm $HOME/.tether/.env":                       writeRuleID(env),
		"rm ${HOME}/.tether/.env":                     writeRuleID(env),
		"rm " + filepath.Join(link, ".env"):           writeRuleID(env),
		"rm " + filepath.Join(data, ".e*"):            writeRuleID(env),
		"cp /tmp/x " + filepath.Join(data, "cache", "mcp-tools", "github.json"): writeRuleID(filepath.Join(data, "cache", "mcp-tools")),
		// A parent of a protected path of the data dir.
		"rm -rf " + data: writeRuleID(env),
		"mv " + filepath.Join(data, "memory") + " /tmp/m": writeRuleID(filepath.Join(data, "memory", "memory.md")),
		// A function with the name of a read program.
		"cat() { rm \"$@\"; }; cat " + env: writeRuleID(env),
		// The redirect of a wrapper part.
		"sudo cat /tmp/x > " + env: writeRuleID(env),
		// A run of a skill script: another protected word asks, and a write redirect asks.
		"python3 " + filepath.Join(skills, "x", "scripts", "a.py") + " " + env:                                     writeRuleID(env),
		"python3 " + filepath.Join(skills, "x", "scripts", "a.py") + " > " + filepath.Join(skills, "x", "out.txt"): writeRuleID(skills),
		// The use class: each program, also a reader.
		"cat " + filepath.Join(snaps, "weekly-20261202.db"): useRuleID(snaps),
		"ls " + snaps: useRuleID(snaps),
		"cd " + data + " && sqlite3 state.db .tables": useRuleID(filepath.Join(data, "state.db")),
		"wc -c < " + filepath.Join(data, "state.db"):  useRuleID(filepath.Join(data, "state.db")),
		// The home class: a writer program, or a write redirect.
		"sort -o " + filepath.Join(ssh, "authorized_keys") + " /tmp/k": writeRuleID(ssh),
		"nano ~/.bashrc":                    writeRuleID(filepath.Join(home, ".bashrc")),
		"cd ~ && touch .profile":            writeRuleID(filepath.Join(home, ".profile")),
		"cd && unlink .zshrc":               writeRuleID(filepath.Join(home, ".zshrc")),
		"echo x >> ~/.bashrc":               writeRuleID(filepath.Join(home, ".bashrc")),
		"wget -O ~/.netrc http://h/x":       writeRuleID(filepath.Join(home, ".netrc")),
		"tar -C ~/.ssh -xf /tmp/a.tar":      writeRuleID(ssh),
		"openssl genrsa -out ~/.ssh/id_rsa": writeRuleID(ssh),
		// The long forms of an output option.
		"sort --output=~/.bashrc /tmp/k":            writeRuleID(bashrc),
		"sort --output ~/.bashrc /tmp/k":            writeRuleID(bashrc),
		"shuf --output=~/.bashrc /tmp/k":            writeRuleID(bashrc),
		"wget --output-document=~/.bashrc http://x": writeRuleID(bashrc),
		"wget --output-document ~/.bashrc http://x": writeRuleID(bashrc),
		"find /tmp/inj -fls " + mem:                 writeRuleID(mem),
		"find /tmp -fls ~/.bashrc":                  writeRuleID(bashrc),
		"find /tmp -fprint ~/.bashrc":               writeRuleID(bashrc),
		"find /tmp -fprintf ~/.bashrc %p":           writeRuleID(bashrc),
		// The output file of a wrapper.
		"strace -o " + mem + " true":       writeRuleID(mem),
		"strace -o" + mem + " true":        writeRuleID(mem),
		"strace --output=" + mem + " true": writeRuleID(mem),
		"strace --output " + mem + " true": writeRuleID(mem),
		"sudo strace -o ~/.bashrc true":    writeRuleID(bashrc),
		// Bash reads a bare "time" as its keyword, which has no -o option.
		"/usr/bin/time -o ~/.bashrc true":       writeRuleID(bashrc),
		"command time --output=~/.bashrc true":  writeRuleID(bashrc),
		"sudo time -o ~/.bashrc true":           writeRuleID(bashrc),
		"script -q -c true ~/.bashrc":           writeRuleID(bashrc),
		"script ~/.bashrc":                      writeRuleID(bashrc),
		"script -q -O ~/.bashrc -c true":        writeRuleID(bashrc),
		"script --log-out=~/.bashrc -c true":    writeRuleID(bashrc),
		"script -I ~/.bashrc -c true":           writeRuleID(bashrc),
		"script --log-in ~/.bashrc -c true":     writeRuleID(bashrc),
		"script -T ~/.bashrc -c true":           writeRuleID(bashrc),
		"script --log-timing=~/.bashrc -c true": writeRuleID(bashrc),
		"ssh -E ~/.bashrc host true":            writeRuleID(bashrc),
		// A glob that names a folder that holds a protected path of the data dir.
		"mv " + data + "/mem* /tmp/m":       writeRuleID(mem),
		"cd " + data + " && mv mem* /tmp/m": writeRuleID(mem),
		"mv " + data + "/cach? /tmp/c":      writeRuleID(filepath.Join(data, "cache", "mcp-tools")),
		"rm -rf ~/.teth*":                   writeRuleID(env),
		// The file of a sed w command, of the w flag of s, and of an awk output.
		"sed -n '1w " + mem + "' /tmp/p":                  writeRuleID(mem),
		"sed -n 'W " + env + "' /tmp/p":                   writeRuleID(env),
		"sed 's/a/b/w " + env + "' /tmp/p":                writeRuleID(env),
		"sed -n 's/a/b/gw " + env + "' /tmp/p":            writeRuleID(env),
		"sed -n -e 1p -e '/x/w " + bashrcAbs + "' /tmp/p": writeRuleID(bashrc),
		"sed -n '/w/p;1w " + bashrcAbs + "' /tmp/p":       writeRuleID(bashrc),
		`awk 'BEGIN{print "x" > "` + env + `"}'`:          writeRuleID(env),
		`awk '{print >> "` + bashrcAbs + `"}' /tmp/p`:     writeRuleID(bashrc),
		`mawk '{print > "` + bashrcAbs + `"}' /tmp/p`:     writeRuleID(bashrc),
		// A command that awk runs can write a data file that awk gets as a word.
		`awk '{system("cp /tmp/x " FILENAME)}' ` + env: writeRuleID(env),
	}
	// Each redirect operator that writes.
	for _, op := range []string{">", ">>", ">|", "&>", "&>>", ">&", "<>", "2>>"} {
		cases["cat /tmp/x "+op+" "+env] = writeRuleID(env)
	}
	for cmd, want := range cases {
		hits := targetOf(cmd, TargetOpts{Workdir: work})
		if !slices.Contains(ruleIDs(hits), want) {
			t.Errorf("%q: got %v, want %s", cmd, ruleIDs(hits), want)
		}
		for _, h := range hits {
			if strings.Contains(h.Description, "is not known") {
				t.Errorf("%q: a resolved hit has the description %q", cmd, h.Description)
			}
		}
	}
	// A cd can fail, so the command after it can run in the work folder.
	if got := ruleIDs(targetOf("cd /x; rm .env", TargetOpts{Workdir: data})); !slices.Contains(got, writeRuleID(env)) {
		t.Errorf("cd that can fail: got %v", got)
	}
	// A resolved hit has the present description.
	hits := targetOf("touch "+env, TargetOpts{Workdir: work})
	if len(hits) != 1 || hits[0].Description != "write to protected path "+env {
		t.Fatalf("%+v", hits)
	}
}

func TestTargetRuleDoesNotAsk(t *testing.T) {
	home, data, work := targetSetup(t)
	env, cfg := filepath.Join(data, ".env"), filepath.Join(data, "config.yaml")
	skills := filepath.Join(data, "skills")
	script := filepath.Join(skills, "x", "scripts", "a.py")
	for _, cmd := range []string{
		// The read list.
		"cat " + env,
		"grep -n x " + cfg,
		"ls " + data,
		"ls -la " + filepath.Join(data, "memory"),
		"ls " + filepath.Join(data, "sk*"),
		"ls " + filepath.Join(data, "mem*"),
		"sed -n '/x/p' " + cfg,
		"awk '{print}' " + env,
		"sed -n 1p " + cfg,
		"jq . " + filepath.Join(skills, "x", "data.json"),
		"find " + skills + " -name '*.md'",
		"wc -l < " + cfg,
		"cd " + data + " && cat .env",
		// A run of a script file of skills/ or scripts/.
		"python3 " + script,
		"python3 " + script + " " + filepath.Join(skills, "x", "in.json"),
		"node " + filepath.Join(data, "scripts", "job.js"),
		"bash " + filepath.Join(data, "scripts", "a.sh") + " arg",
		"timeout 30 python3 " + script,
		// The home class: a program that is not a writer for the word.
		"ssh -i ~/.ssh/key host",
		"cat ~/.bashrc",
		"grep python ~/.bashrc",
		"sort " + filepath.Join(home, ".ssh", "known_hosts"),
		"curl -o /tmp/out -K " + filepath.Join(home, ".netrc") + " http://h/x",
		// A parent of a home path is not a hit.
		"rm ~/*",
		"ls ~/projects/*",
		"rm -rf ~/.c*",
		// A relative word in a folder that is not protected.
		"rm .env",
		"cd /tmp && rm .env",
		"vim config.yaml",
		"cp a.txt b.txt",
		"python3 -c print(1)",
		"git status",
	} {
		if hits := targetOf(cmd, TargetOpts{Workdir: work}); len(hits) != 0 {
			t.Errorf("%q matched %v", cmd, ruleIDs(hits))
		}
	}
}

// A word that cannot be resolved is a hit when it has the name of a file of the data dir.
func TestTargetRuleUnknownFolder(t *testing.T) {
	_, data, work := targetSetup(t)
	env, cfg := filepath.Join(data, ".env"), filepath.Join(data, "config.yaml")
	rules := filepath.Join(data, "memory", "rules.md")
	for _, c := range []struct {
		cmd  string
		o    TargetOpts
		path string
	}{
		{"rm .env", TargetOpts{}, env},
		{"vim config.yaml", TargetOpts{}, cfg},
		{"rm memory/rules.md", TargetOpts{}, rules},
		{"rm rules.md", TargetOpts{}, rules},
		{"rm ./x/.ENV", TargetOpts{}, env},
		{"rm $D/.env", TargetOpts{Workdir: work}, env},
		{"rm `pwd`/.env", TargetOpts{Workdir: work}, env},
		{"(cd /x && rm config.yaml)", TargetOpts{Workdir: work}, cfg},
		{"popd; rm .env", TargetOpts{Workdir: work}, env},
		{"cd - && rm .env", TargetOpts{Workdir: work}, env},
		{"env -C " + data + " rm .env", TargetOpts{Workdir: work}, env},
		{"sudo -D " + data + " rm .env", TargetOpts{Workdir: work}, env},
		{"chroot /x rm .env", TargetOpts{Workdir: work}, env},
		{"unshare -w " + data + " rm .env", TargetOpts{Workdir: work}, env},
		{"unshare --root=/x rm .env", TargetOpts{Workdir: work}, env},
		{"nsenter -t 1 -w rm .env", TargetOpts{Workdir: work}, env},
		{"nsenter -t 1 --wd=" + data + " rm .env", TargetOpts{Workdir: work}, env},
		// Inline code with no known folder.
		{`python3 -c "open('.env','w')"`, TargetOpts{}, env},
		{`python3 -c "open('.env','w')"`, TargetOpts{Workdir: work, RelativeUnknown: true}, env},
		{`node -e "require('fs').writeFileSync('config.yaml','x')"`, TargetOpts{}, cfg},
		{"rm .env", TargetOpts{Workdir: work, RelativeUnknown: true}, env},
	} {
		hits := targetOf(c.cmd, c.o)
		if len(hits) != 1 || hits[0].ID != writeRuleID(c.path) || hits[0].Description != unresolvedDescription(c.path) {
			t.Errorf("%q: got %+v, want %s with the unresolved description", c.cmd, hits, writeRuleID(c.path))
		}
	}
	// The read list and the names of other files do not ask.
	for _, cmd := range []string{"cat .env", "rm notes.txt", "rm scripts/build.sh", "python3 main.py", "ls skills", "rm x.env",
		`python3 -c "print('my.env')"`, `python3 -c "open('skills/x','w')"`, `python3 -c "print(1)"`} {
		if hits := targetOf(cmd, TargetOpts{}); len(hits) != 0 {
			t.Errorf("%q matched %v", cmd, ruleIDs(hits))
		}
	}
	// A path that resolves in the folder of the caller has the present description.
	hits := targetOf("rm .env", TargetOpts{Workdir: data, RelativeUnknown: true})
	if len(hits) != 1 || hits[0].ID != writeRuleID(env) || hits[0].Description != "write to protected path "+env {
		t.Fatalf("%+v", hits)
	}
}

// The rule tests at most 512 words of one command.
func TestTargetRuleWordLimit(t *testing.T) {
	_, data, work := targetSetup(t)
	env := filepath.Join(data, ".env")
	if hits := targetOf("rm "+strings.Repeat("a ", 500)+env, TargetOpts{Workdir: work}); len(hits) != 1 {
		t.Fatalf("500 words before the path: %v", ruleIDs(hits))
	}
	if hits := targetOf("rm "+strings.Repeat("a ", 600)+env, TargetOpts{Workdir: work}); len(hits) != 0 {
		t.Fatalf("the rule tested more than 512 words: %v", ruleIDs(hits))
	}
	// A command that the reader could not read gets no hit from this rule.
	if hits := targetOf("$c "+env, TargetOpts{Workdir: work}); len(hits) != 0 {
		t.Fatalf("%v", ruleIDs(hits))
	}
}

// Inline code of an interpreter is tested with the mention forms and the folder list.
func TestTargetRuleInlineCode(t *testing.T) {
	home, data, work := targetSetup(t)
	env, cfg := filepath.Join(data, ".env"), filepath.Join(data, "config.yaml")
	rules := filepath.Join(data, "memory", "rules.md")
	ids := func(cmd, workdir string) []string {
		return ruleIDs(MatchAllDangerousIn(cmd, ReadCommand(cmd), TargetOpts{Workdir: workdir}))
	}
	for cmd, want := range map[string]string{
		"cd " + data + ` && python3 -c "open('.env','w')"`:                              writeRuleID(env),
		"cd " + filepath.Join(data, "memory") + ` && python3 -c "open('rules.md','a')"`: writeRuleID(rules),
		"cd " + data + ` && timeout 30 python3 -c "open('.env','w')"`:                   writeRuleID(env),
		"cd " + data + ` && perl -e 'open(F,">config.yaml")'`:                           writeRuleID(cfg),
		"cd " + data + " && python3 - <<'EOF'\nopen('.env','w')\nEOF":                   writeRuleID(env),
		"cd " + data + ` && python3 - <<< "open('config.yaml','w')"`:                    writeRuleID(cfg),
		"cd " + data + ` && python3 -c "import sqlite3; sqlite3.connect('state.db')"`:   useRuleID(filepath.Join(data, "state.db")),
		// The value of an option is not the code.
		"cd " + data + ` && ruby -I lib -e "File.write('.env','x')"`:                 writeRuleID(env),
		"cd " + data + ` && node -r x -e "require('fs').writeFileSync('.env','x')"`:  writeRuleID(env),
		"cd " + data + ` && lua -l m -e "io.open('.env','w')"`:                       writeRuleID(env),
		"cd " + data + ` && php -c /tmp/php.ini -r "file_put_contents('.env','x');"`: writeRuleID(env),
		// The form relative to the home folder needs no folder.
		`python3 -c "open('.tether/.env','w')"`:                writeRuleID(env),
		`node -e "require('fs').writeFileSync('.bashrc','x')"`: writeRuleID(filepath.Join(home, ".bashrc")),
		`perl -e 'open(F,">.ssh/authorized_keys")'`:            writeRuleID(filepath.Join(home, ".ssh")),
	} {
		got := ids(cmd, work)
		if !slices.Contains(got, want) {
			t.Errorf("%q: got %v, want %s", cmd, got, want)
		}
		for _, id := range got {
			if IsMentionPatternID(id) {
				t.Errorf("%q: a shell command got the mention rule %s", cmd, id)
			}
		}
	}
	// The card of such a hit has the present description.
	cmd := "cd " + data + ` && python3 -c "open('.env','w')"`
	for _, p := range MatchAllDangerousIn(cmd, ReadCommand(cmd), TargetOpts{Workdir: work}) {
		if p.ID == writeRuleID(env) && p.Description != "write to protected path "+env {
			t.Errorf("description %q", p.Description)
		}
	}
	// With the data dir as the work folder, the cd is not necessary.
	if got := ids(`python3 -c "open('.env','w')"`, data); !slices.Contains(got, writeRuleID(env)) {
		t.Errorf("the work folder is the data dir: got %v", got)
	}
}

func TestTargetRuleInlineCodeDoesNotAsk(t *testing.T) {
	_, data, work := targetSetup(t)
	for cmd, workdir := range map[string]string{
		`python3 -c "print('my.env')"`:             data,
		`python3 -c "user.profile = 1"`:            data,
		`python3 -c "print(1)"`:                    data,
		`cd /tmp && python3 -c "open('.env','w')"`: work,
		`python3 -c "open('.env','w')"`:            work,
		// A run of a script file is not inline code.
		"python3 main.py": work,
		// Text of a program that is not an interpreter is not code.
		`echo "open('.tether/.env','w')"`: work,
	} {
		for _, p := range MatchAllDangerousIn(cmd, ReadCommand(cmd), TargetOpts{Workdir: workdir}) {
			if IsProtectedPatternID(p.ID) {
				t.Errorf("%q in %s matched %s", cmd, workdir, p.ID)
			}
		}
	}
}

// BenchmarkTargetHits measures the target rule for a command with words and for inline
// code in a known folder, which uses the relative mention forms.
func BenchmarkTargetHits(b *testing.B) {
	home := b.TempDir()
	b.Setenv("HOME", home)
	b.Cleanup(ResetPolicy)
	data := filepath.Join(home, ".tether")
	UpdatePolicy(func(p *Policy) { p.ProtectedPaths = ProtectedPaths(data, home) })
	o := TargetOpts{Workdir: filepath.Join(home, "work")}
	for _, c := range []struct{ name, cmd string }{
		{"words", "cp /tmp/a " + filepath.Join(data, ".env")},
		{"inline", "cd " + data + ` && python3 -c "open('notes.txt','w')"`},
		{"nowords", "pwd"},
		{"globword", "find . -not -path '*/node_modules/*'"},
		{"copyout", "cp " + filepath.Join(data, "skills", "a", "x.py") + " /tmp"},
	} {
		p := ReadCommand(c.cmd)
		b.Run(c.name, func(b *testing.B) {
			for b.Loop() {
				targetHits(p, o, currentPolicy())
			}
		})
	}
}

// The four commands of the input session get no protected hit.
func TestInputSessionCommands(t *testing.T) {
	t.Setenv("HOME", "/home/u")
	t.Cleanup(ResetPolicy)
	UpdatePolicy(func(p *Policy) { p.ProtectedPaths = ProtectedPaths("/home/u/.tether", "/home/u") })
	known := TargetOpts{Workdir: "/home/u"}
	for i, c := range []struct {
		cmd string
		o   TargetOpts
	}{
		{`find /home/u/projects/app/apps/api -name "*.ts" -not -path "*/node_modules/*" | sort; echo ---; ls /home/u/projects/app`, TargetOpts{}},
		{`cd /home/u/projects/app && find . -type f -not -path '*/node_modules/*' -not -path '*/.git/*' -not -path '*/dist/*' | sort`, known},
		{`cd ~/projects/app && for d in apps/api apps/app nginx scripts qa; do echo -n "$d: "; find $d -type f \( -name '*.ts' -o -name '*.vue' \) -not -path '*/node_modules/*' | xargs wc -l 2>/dev/null | tail -1; done && find apps/api/src -type f | sort`, known},
		{`cp ~/.tether/skills/audit/scripts/report.py ~/reports/app/run-1/ && head -40 ~/reports/app/run-1/report.py`, known},
	} {
		for _, p := range MatchAllDangerousIn(c.cmd, ReadCommand(c.cmd), c.o) {
			if IsProtectedPatternID(p.ID) {
				t.Errorf("command %d matched %s", i+1, p.ID)
			}
		}
	}
}

// A glob word with two or more elements is a hit only when each element fits the path of
// the entry.
func TestUnresolvedGlobElements(t *testing.T) {
	_, data, work := targetSetup(t)
	db, env := filepath.Join(data, "state.db"), filepath.Join(data, ".env")
	for _, c := range []struct {
		cmd  string
		o    TargetOpts
		want string
	}{
		{"cat '*/node_modules/*'", TargetOpts{}, ""},
		{"cat '*/.git/*'", TargetOpts{}, ""},
		{"cat '*/dist/*'", TargetOpts{}, ""},
		{"cat '**/node_modules/*'", TargetOpts{}, ""},
		{"find . -type f -not -path '*/node_modules/*' -not -path '*/.git/*' -not -path '*/dist/*'", TargetOpts{}, ""},
		{"find . -type f -not -path '*/node_modules/*'", TargetOpts{Workdir: work}, ""},
		{"cat */*", TargetOpts{}, useRuleID(db)},
		{"cat $P/*", TargetOpts{}, useRuleID(db)},
		{"cat */.tether/*", TargetOpts{}, useRuleID(db)},
		{"cat ~/.t*/*", TargetOpts{}, useRuleID(db)},
		{"cat */st*.db", TargetOpts{}, useRuleID(db)},
		{"cat **/*", TargetOpts{}, useRuleID(db)},
		{"rm ./state.db", TargetOpts{}, useRuleID(db)},
		{"rm ../.tether/.env", TargetOpts{}, writeRuleID(env)},
		{"rm link/state.db", TargetOpts{}, useRuleID(db)},
	} {
		hits := targetOf(c.cmd, c.o)
		if c.want == "" {
			if len(hits) != 0 {
				t.Errorf("%q matched %v", c.cmd, ruleIDs(hits))
			}
			continue
		}
		if len(hits) != 1 || hits[0].ID != c.want {
			t.Errorf("%q: got %v, want %s", c.cmd, ruleIDs(hits), c.want)
		}
	}
}

// A word with more elements than the entry path is a hit when all compared elements match.
func TestUnresolvedGlobLongWord(t *testing.T) {
	t.Cleanup(ResetPolicy)
	UpdatePolicy(func(p *Policy) { p.ProtectedPaths = []string{"/d/state.db", "/d/config.yaml"} })
	if hits := targetOf("cat a/b/*/d/*", TargetOpts{}); len(hits) != 1 || hits[0].ID != useRuleID("/d/state.db") {
		t.Errorf("a long word: got %v", ruleIDs(hits))
	}
	if hits := targetOf("cat a/x/*", TargetOpts{}); len(hits) != 0 {
		t.Errorf("a/x/* matched %v", ruleIDs(hits))
	}
}

// A command with no word to test gives no hit and does not read the disk for the entries.
func TestTargetRuleNoWords(t *testing.T) {
	_, _, work := targetSetup(t)
	for _, cmd := range []string{"pwd", "ls", "true && git"} {
		p, st := ReadCommand(cmd), currentPolicy()
		var hits []Pattern
		// The resolve of the entries makes more than 1000 allocations.
		if allocs := testing.AllocsPerRun(10, func() { hits = targetHits(p, TargetOpts{Workdir: work}, st) }); len(hits) != 0 || allocs > 10 {
			t.Errorf("%q: %d hits, %v allocations", cmd, len(hits), allocs)
		}
	}
}

// A folder part that the rule cannot compare is a hit.
func TestUnresolvedGlobFailsClosed(t *testing.T) {
	t.Setenv("HOME", "/home/u")
	t.Cleanup(ResetPolicy)
	UpdatePolicy(func(p *Policy) { p.ProtectedPaths = ProtectedPaths("/home/u/.tether", "/home/u") })
	db, cfg := useRuleID("/home/u/.tether/state.db"), writeRuleID("/home/u/.tether/config.yaml")
	known := TargetOpts{Workdir: "/srv/work"}
	for _, c := range []struct{ cmd, want string }{
		{"rm $(echo ~/.tether)/*.db", db},
		{"rm `echo ~/.tether`/*.db", db},
		{`rm "${D%/}"/*.db`, db},
		{"rm ${D:-~/.tether}/*.db", db},
		{"cat ~/.t*/./*.db", db},
		{"cat ~/.t*/skills/../*.db", db},
		{"cat ~/.t*//*.db", db},
		{"cat ~/.t*/.//./*.db", db},
		{"cat ~u/.t*/x/*.db", db},
		{"cat ~/[.]tether/*.db", db},
		{"cat /*/*/@(.tether)/*.db", db},
		{"cd ~/.tether && sed -i s/a/b/ ~+/conf*.yaml", cfg},
		{"cd ~/.tether && cd /tmp && sed -i s/a/b/ ~-/conf*.yaml", cfg},
		{`find ~ -path '*home*/conf*.yaml' -exec sed -i s/a/b/ {} \;`, cfg},
		{`find ~ -wholename '*home*conf*' -exec sed -i s/a/b/ {} \;`, cfg},
		{`find / -ipath '*HOME*/CONF*.yaml' -exec sed -i s/a/b/ {} \;`, cfg},
		{`cd ~ && find . -path './.t*conf*' -exec sed -i s/a/b/ {} \;`, cfg},
		{`find $D -path '*/.t*conf*' -exec sed -i s/a/b/ {} \;`, cfg},
	} {
		if ids := ruleIDs(targetOf(c.cmd, known)); !slices.Contains(ids, c.want) {
			t.Errorf("%q: got %v, want %s", c.cmd, ids, c.want)
		}
	}
	for _, cmd := range []string{
		"find . -not -path '*/node_modules/*'",
		"find . -path '*/node_modules/*' -prune -o -type f -print",
		"find . -path './node_modules/*' -exec rm {} +",
		"find $D -path '*/node_modules/*' -exec rm {} +",
		"find ~ -not -path '*/.*' -type f",
		"find ./node_modules -path '*/node_modules/*' -exec rm {} +",
		"find . -path '*.yaml' -exec sed -i s/a/b/ {} +",
		"cat ~/projects/*/src/*",
		"cat ~/projects/*/./src/*",
		"cat 'app/[slug]/*'",
	} {
		if ids := ruleIDs(targetOf(cmd, known)); len(ids) != 0 {
			t.Errorf("%q matched %v", cmd, ids)
		}
	}
}

// A folder glob that names a symlink to the data dir is a hit.
func TestUnresolvedGlobSymlink(t *testing.T) {
	home, data, _ := targetSetup(t)
	work := filepath.Join(home, "work")
	for _, d := range []string{data, filepath.Join(work, "plain", "sub"), filepath.Join(work, "big")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for link, to := range map[string]string{filepath.Join(work, "link"): data, filepath.Join(work, "up"): home} {
		if err := os.Symlink(to, link); err != nil {
			t.Fatal(err)
		}
	}
	o, db := TargetOpts{Workdir: work}, useRuleID(filepath.Join(data, "state.db"))
	for _, cmd := range []string{"rm li*/*.db", "rm " + work + "/l*/*.db", "rm ~/work/l*k/*.db", "rm ~/w*/link/*.db"} {
		if ids := ruleIDs(targetOf(cmd, o)); !slices.Contains(ids, db) {
			t.Errorf("%q: got %v", cmd, ids)
		}
	}
	for _, cmd := range []string{"rm pl*/*.db", "rm ~/work/p*/sub/*.db", "rm ~/none/*/x/*.db"} {
		if ids := ruleIDs(targetOf(cmd, o)); len(ids) != 0 {
			t.Errorf("%q matched %v", cmd, ids)
		}
	}
	// A folder with more names than the limit is a hit.
	for i := range maxGlobReads + 1 {
		if err := os.WriteFile(filepath.Join(work, "big", strconv.Itoa(i)), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if ids := ruleIDs(targetOf("rm big/*/x/*.db", o)); !slices.Contains(ids, db) {
		t.Errorf("a large folder: got %v", ids)
	}
}

// A path in the skills folder that is a link to a folder with a core entry is a core hit.
func TestTargetRuleSoftLinkToCore(t *testing.T) {
	_, data, work := targetSetup(t)
	skills, scripts := filepath.Join(data, "skills"), filepath.Join(data, "scripts")
	for _, d := range []string{skills, scripts} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(scripts, filepath.Join(skills, "l")); err != nil {
		t.Fatal(err)
	}
	for _, cmd := range []string{
		"cp x.sh " + skills + "/l/x.sh", "echo x > " + skills + "/l/x.sh", "rm " + skills + "/l/*", "cp x.sh " + skills + "/l",
	} {
		core := false
		for _, p := range targetOf(cmd, TargetOpts{Workdir: work}) {
			core = core || p.Core
		}
		if !core {
			t.Errorf("%q: no core hit", cmd)
		}
	}
	for _, p := range targetOf("cp x.sh "+skills+"/a/x.sh", TargetOpts{Workdir: work}) {
		if p.Core {
			t.Errorf("a plain skill file is core: %s", p.ID)
		}
	}
}
