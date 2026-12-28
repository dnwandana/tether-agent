package security

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestPolicyCompilesAllFields(t *testing.T) {
	t.Cleanup(ResetPolicy)
	home, _ := os.UserHomeDir()
	SetPolicy(Policy{
		HumanOnly:      []string{"recursive_delete", "mcp:files.write"},
		ProtectedPaths: []string{filepath.Join(home, ".tether") + "/"},
		BoundSecrets:   []string{"Deploy_Token"},
	})
	if !IsHumanOnlyRaised("recursive_delete") || !IsHumanOnlyMCP("files", "write") {
		t.Fatal("the raise list is not set")
	}
	cmd := "echo x > ~/.tether/config.yaml"
	if pats := MatchAllDangerousParsed(cmd, ReadCommand(cmd)); len(pats) == 0 {
		t.Fatal("the protected path rule does not match")
	}
}

func TestUpdatePolicyKeepsOtherFields(t *testing.T) {
	t.Cleanup(ResetPolicy)
	SetPolicy(Policy{HumanOnly: []string{"recursive_delete"}, ProtectedPaths: []string{"/srv/data/"}})
	UpdatePolicy(func(p *Policy) { p.BoundSecrets = []string{"X_KEY"} })
	if !IsHumanOnlyRaised("recursive_delete") {
		t.Fatal("UpdatePolicy cleared HumanOnly")
	}
	cmd := "rm /srv/data/a"
	if pats := MatchAllDangerousParsed(cmd, ReadCommand(cmd)); len(pats) == 0 {
		t.Fatal("UpdatePolicy cleared ProtectedPaths")
	}
	// The old setters change only their own field during the transition.
	ResetPolicy()
	if pats := MatchAllDangerousParsed(cmd, ReadCommand(cmd)); len(pats) == 0 {
		t.Fatal("UpdatePolicy of HumanOnly cleared ProtectedPaths")
	}
}

func TestResetPolicy(t *testing.T) {
	SetPolicy(Policy{HumanOnly: []string{"recursive_delete"}})
	ResetPolicy()
	if IsHumanOnlyRaised("recursive_delete") {
		t.Fatal("ResetPolicy kept HumanOnly")
	}
}

func TestPolicyBoundSecrets(t *testing.T) {
	t.Cleanup(ResetPolicy)
	SetPolicy(Policy{BoundSecrets: []string{"Deploy_Token"}})
	if !IsSecretName("DEPLOY_TOKEN", nil) {
		t.Fatal("a bound name is not a secret name")
	}
	if got := BoundSecretNames(); !slices.Equal(got, []string{"Deploy_Token"}) {
		t.Fatalf("BoundSecretNames() = %v", got)
	}
	ResetPolicy()
	if BoundSecretNames() != nil {
		t.Fatal("ResetPolicy kept the bound names")
	}
}

func TestMentionHits(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Cleanup(ResetPolicy)
	data := filepath.Join(home, ".tether")
	UpdatePolicy(func(p *Policy) { p.ProtectedPaths = ProtectedPaths(data, home) })
	st := currentPolicy()
	env := filepath.Join(data, ".env")
	for text, path := range map[string]string{
		"open('" + env + "','a')":                  env,
		"open('" + strings.ToUpper(env) + "')":     env,
		"p = '~/.tether/config.yaml'":              filepath.Join(data, "config.yaml"),
		"p = os.environ['HOME'] + '/.tether/.env'": env,
		"open('.tether/.env').read()":              env,
		"open('../../config.yaml','w')":            filepath.Join(data, "config.yaml"),
		"open('../../memory/rules.md','a')":        filepath.Join(data, "memory", "rules.md"),
		"os.listdir('../../skills')":               filepath.Join(data, "skills") + "/",
		"open('../../skills/x/SKILL.md','w')":      filepath.Join(data, "skills") + "/",
		"open('.profile')":                         filepath.Join(home, ".profile"),
		"key = '~/.ssh/id_ed25519'":                filepath.Join(home, ".ssh") + "/",
		"open('.ssh/authorized_keys','a')":         filepath.Join(home, ".ssh") + "/",
		"subprocess.run(['cat', '$HOME/.bashrc'])": filepath.Join(home, ".bashrc"),
	} {
		hits := mentionHits(text, nil, st)
		want := "protected_path_mention_" + protectedSlug(path)
		if len(hits) != 1 || hits[0].ID != want || hits[0].Description != "the script names the protected path "+path {
			t.Errorf("%q: got %+v, want %s", text, hits, want)
		}
	}
	for _, text := range []string{
		"user.profile = 1",
		"open('my.env')",
		"a.bashrc = 2",
		"x = 'state_db'",
		"import os\nprint(os.environ)",
		"open('config.yaml')",
		"open('.env','w')",
		"open('../../config.yaml.bak')",
		"open('../../skills-old/x')",
		"print(1)",
	} {
		if hits := mentionHits(text, nil, st); len(hits) != 0 {
			t.Errorf("%q matched %s", text, hits[0].ID)
		}
	}
	// state.db has a use rule, so it gets no second rule ID.
	hits := mentionHits("sqlite3.connect('../../state.db')", nil, st)
	if len(hits) != 1 || hits[0].ID != "protected_path_use_"+protectedSlug(filepath.Join(data, "state.db")) ||
		hits[0].Description != "use of the Tether Agent database" || IsMentionPatternID(hits[0].ID) {
		t.Fatalf("%+v", hits)
	}
	// The folders of a caller replace the script folder form.
	if hits := mentionHits("open('.env','w')", []string{data}, st); len(hits) != 1 || hits[0].ID != "protected_path_mention_"+protectedSlug(env) {
		t.Fatalf("%+v", hits)
	}
	if hits := mentionHits("open('rules.md','a')", []string{filepath.Join(data, "memory")}, st); len(hits) != 1 ||
		hits[0].ID != "protected_path_mention_"+protectedSlug(filepath.Join(data, "memory", "rules.md")) {
		t.Fatalf("%+v", hits)
	}
	if hits := mentionHits("open('../../.env')", []string{}, st); len(hits) != 0 {
		t.Fatalf("an empty folder list must give no relative form: %+v", hits)
	}
	if hits := mentionHits("open('.env','w')", []string{filepath.Join(home, "work")}, st); len(hits) != 0 {
		t.Fatalf("%+v", hits)
	}
}

// A protected path in a joined form is a mention.
func TestMentionJoinedPath(t *testing.T) {
	home, data, work := targetSetup(t)
	st := currentPolicy()
	env, db := filepath.Join(data, ".env"), filepath.Join(data, "state.db")
	mention := func(path string) string { return "protected_path_mention_" + protectedSlug(path) }
	for text, want := range map[string]string{
		"open(Path.home()/'.tether'/'.env')":                          mention(env),
		`open(Path.home() / ".tether" / ".env")`:                      mention(env),
		"open(os.path.join(home, '.tether', 'state.db'))":             useRuleID(db),
		"open(os.path.join(home, '.tether',\n    '.env'))":            mention(env),
		"open(os.path.join(os.path.expanduser('~/.tether'), '.env'))": mention(env),
		"open(Path('~/.tether').expanduser() / '.env')":               mention(env),
		"open(Path('~/.tether').expanduser().resolve() / '.env')":     mention(env),
		"open(Path.home()/'.ssh'/'id_ed25519')":                       mention(filepath.Join(home, ".ssh")),
		"open(Path.home()/'.tether'/'skills'/'a'/'SKILL.md', 'w')":    mention(filepath.Join(data, "skills")),
		"x = ['.tether', '.env']":                                     mention(env),
	} {
		hits := mentionHits(text, nil, st)
		if len(hits) != 1 || hits[0].ID != want {
			t.Errorf("%q: got %v, want %s", text, ruleIDs(hits), want)
		}
	}
	for _, text := range []string{
		"x = ['.tether','work','.env']",
		"x = ['app', '.env']",
		"open(Path('config') / 'config.yaml')",
		"d = Path.home()/'.tether'\nopen(d/'.env')",
	} {
		if hits := mentionHits(text, nil, st); len(hits) != 0 {
			t.Errorf("%q matched %v", text, ruleIDs(hits))
		}
	}
	// A path in the plain form and a path in the joined form are two hits, in policy order.
	text := "open('~/.tether/state.db'); open(Path.home()/'.tether'/'.env')"
	if got := ruleIDs(mentionHits(text, nil, st)); !slices.Equal(got, []string{mention(env), useRuleID(db)}) {
		t.Errorf("got %v", got)
	}
	// Inline code and a script file that the command writes and runs use the same test.
	for _, cmd := range []string{
		`python3 -c "open(Path.home()/'.tether'/'.env')"`,
		"cat > x.py <<'EOF'\nopen(Path.home()/'.tether'/'.env')\nEOF\npython3 x.py",
	} {
		hits := targetOf(cmd, TargetOpts{Workdir: work})
		if len(hits) != 1 || hits[0].ID != writeRuleID(env) || !hits[0].Core {
			t.Errorf("%q: got %+v", cmd, hits)
		}
	}
}

func TestMentionPatternIDs(t *testing.T) {
	for id, want := range map[string][3]bool{
		"protected_path_mention_home_d_tether_env":  {true, true, false},
		"protected_path_write_home_d_tether_env":    {false, true, false},
		"protected_path_use_home_d_tether_state_db": {false, true, true},
		"recursive_delete":                          {false, false, false},
		"":                                          {false, false, false},
	} {
		if got := [3]bool{IsMentionPatternID(id), IsProtectedPatternID(id), IsStateDBPatternID(id)}; got != want {
			t.Errorf("%q: got %v, want %v", id, got, want)
		}
	}
}

// hasForm matches as the regexp of the same forms does.
func TestHasFormMatchesRegexp(t *testing.T) {
	formSets := [][]string{
		{".env"},
		{"memory/rules.md", "../memory/rules.md"},
		{"skills"},
		{"a.b", "x-y_z"},
	}
	texts := []string{
		"", ".env", "open('.env','w')", "my.env", ".env.bak", ".env/x", ".env-x", "x/.env", "(.env)",
		"memory/rules.md", "../memory/rules.md;", "xmemory/rules.md", "memory/rules.mdx",
		"skills", "skills/", "skills/x", "skills-old", "a_skills", "ls skills\n", "skills.",
		"a.b a.bc", "x-y_z/", "Ä.env", ".envÄ", "é/skills/é", ".env.env .env",
	}
	for _, forms := range formSets {
		for _, dir := range []bool{false, true} {
			re := mentionRegexp(forms, dir)
			for _, s := range texts {
				if got, want := hasForm(s, forms, dir), re.MatchString(s); got != want {
					t.Errorf("hasForm(%q, %q, %v) = %v, the regexp gives %v", s, forms, dir, got, want)
				}
			}
		}
	}
}

// A script that names the skills folder or the memory folder and also a parent folder can
// reach another entry of the data dir, so the mention is core.
func TestMentionSoftNeedsNoParent(t *testing.T) {
	t.Setenv("HOME", "/home/u")
	t.Cleanup(ResetPolicy)
	UpdatePolicy(func(p *Policy) { p.ProtectedPaths = ProtectedPaths("/home/u/.tether", "/home/u") })
	for text, core := range map[string]bool{
		"open('/home/u/.tether/skills/a/x.py').read()":                            false,
		"open('/home/u/.tether/memory/memory.md').read()":                         false,
		"print('...'); open('/home/u/.tether/skills/a/x.py')":                     false,
		"open('/home/u/.tether/skills/../config.yaml', 'w')":                      true,
		"open('../../skills/a/x.py', 'w')":                                        true,
		"p = Path('/home/u/.tether/skills'); (p.parent / 'config.yaml')":          true,
		"p = Path('/home/u/.tether/memory/memory.md').parents[1] / 'config.yaml'": true,
		"os.path.join('/home/u/.tether/skills', os.pardir, 'config.yaml')":        true,
	} {
		hits := mentionHits(text, nil, currentPolicy())
		got := slices.ContainsFunc(hits, func(p Pattern) bool { return p.Core })
		if len(hits) == 0 || got != core {
			t.Errorf("%q: %d hits, core %v, want %v", text, len(hits), got, core)
		}
	}
}
