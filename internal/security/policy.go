package security

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
)

// Policy holds the settings that the gate reads on each decision. A caller sets the whole
// policy with SetPolicy, or one field with UpdatePolicy.
type Policy struct {
	// HumanOnly is the raise list: the entries of approvals.human_only.
	HumanOnly []string
	// ProtectedPaths are the paths that a shell write must not change. See compileProtected.
	ProtectedPaths []string
	// BoundSecrets are the names of exec_secrets.
	BoundSecrets []string
}

// policyState is the compiled form of a Policy. It never changes after SetPolicy stores it,
// so a reader sees one whole state.
type policyState struct {
	raw            Policy
	humanOnly      map[string]bool
	protected      []Pattern
	protectedLower []string
	bound          map[string]string // the upper-case name to its original form
}

var (
	policyPtr   atomic.Pointer[policyState]
	policyMu    sync.Mutex // serializes UpdatePolicy
	emptyPolicy = &policyState{}
)

// currentPolicy returns the stored state. A nil pointer reads as the empty policy.
func currentPolicy() *policyState {
	if st := policyPtr.Load(); st != nil {
		return st
	}
	return emptyPolicy
}

// SetPolicy compiles the three fields of p one time and stores the result. It replaces the
// whole policy: a field that p does not name becomes empty.
func SetPolicy(p Policy) {
	policyMu.Lock()
	defer policyMu.Unlock()
	setPolicyLocked(p)
}

func setPolicyLocked(p Policy) {
	st := &policyState{
		raw: Policy{
			HumanOnly:      append([]string(nil), p.HumanOnly...),
			ProtectedPaths: append([]string(nil), p.ProtectedPaths...),
			BoundSecrets:   append([]string(nil), p.BoundSecrets...),
		},
		humanOnly: make(map[string]bool, len(p.HumanOnly)),
		bound:     make(map[string]string, len(p.BoundSecrets)),
	}
	for _, e := range p.HumanOnly {
		st.humanOnly[e] = true
	}
	for _, n := range p.BoundSecrets {
		st.bound[strings.ToUpper(n)] = n
	}
	st.protected, st.protectedLower = compileProtected(p.ProtectedPaths)
	policyPtr.Store(st)
}

// UpdatePolicy calls fn on a copy of the current policy and stores the result. A field that
// fn does not change stays as it was.
func UpdatePolicy(fn func(*Policy)) {
	policyMu.Lock()
	defer policyMu.Unlock()
	p := currentPolicy().raw
	fn(&p)
	setPolicyLocked(p)
}

// ResetPolicy sets the empty policy. Tests call it to clear the global state.
func ResetPolicy() { SetPolicy(Policy{}) }

// compileProtected builds the dangerous rules for shell writes to the protected paths, and the
// lower-case paths for the second form of a command. A path that ends in "/" is a folder and
// covers all files in it. A file path also covers the names that start with it, for example
// state.db-wal. A path in the home folder also matches the "~", "$HOME", and "${HOME}" forms.
// A state.db path also gets a use rule that matches each command that names it.
func compileProtected(paths []string) ([]Pattern, []string) {
	home, _ := os.UserHomeDir()
	out := make([]Pattern, 0, len(paths))
	var lower []string
	for _, p := range paths {
		if p == "" {
			continue
		}
		dir := strings.HasSuffix(p, "/")
		base := strings.TrimSuffix(p, "/")
		forms := []string{base}
		if home != "" && home != "/" && strings.HasPrefix(base, home+"/") {
			rest := strings.TrimPrefix(base, home)
			forms = append(forms, "~"+rest, "$home"+rest, "${home}"+rest)
		}
		alts := make([]string, len(forms))
		for i, f := range forms {
			alts[i] = regexp.QuoteMeta(strings.ToLower(f))
			if dir {
				lower = append(lower, strings.ToLower(f)+"/")
			} else {
				lower = append(lower, strings.ToLower(f))
			}
		}
		src := protectedOps + `(?:` + strings.Join(alts, "|") + `)`
		if dir {
			src += "(?:/|[\\s\"'`;&|)]|$)"
		}
		slug := strings.Trim(nonSlug.ReplaceAllString(strings.ToLower(base), "_"), "_")
		if filepath.Base(base) == "state.db" {
			out = append(out, newPattern("protected_path_use_"+slug, "use of the Tether Agent database", "(?:"+strings.Join(alts, "|")+")"))
		}
		out = append(out, newPattern("protected_path_write_"+slug, "write to protected path "+p, src))
	}
	return out, lower
}
