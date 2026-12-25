package archtest

import (
	"fmt"
	"strings"
	"testing"
)

// importRule limits the direct imports of one package. An "only" rule lists the allowed
// imports outside the standard library. A "deny" rule lists the forbidden imports.
type importRule struct {
	pkg     string
	only    bool
	imports []string
}

var importRules = []importRule{
	{pkg: "internal/tools", imports: []string{"internal/agent", "internal/learn"}},
	{pkg: "internal/gateway", imports: []string{"internal/app", "internal/dashboard"}},
	{pkg: "internal/goals", imports: []string{"internal/gateway", "internal/agent", "internal/app"}},
	{pkg: "internal/acp", only: true, imports: []string{"internal/config", "internal/security", "internal/db", "internal/fsutil", "internal/hostos", "internal/textutil", "github.com/coder/acp-go-sdk"}},
	{pkg: "internal/brief", only: true, imports: []string{"internal/cron", "internal/goals", "internal/obs", "internal/db", "internal/sessions", "internal/textutil"}},
	{pkg: "internal/cron", imports: []string{"internal/brief", "internal/gateway", "internal/app"}},
	{pkg: "internal/dashboard", imports: []string{"internal/app", "internal/telegram", "internal/setup"}},
	{pkg: "internal/media", imports: []string{"internal/gateway"}},
	{pkg: "internal/memory", imports: []string{"internal/db", "internal/learn", "internal/tools", "internal/agent"}},
	{pkg: "internal/skills", imports: []string{"internal/db", "internal/learn", "internal/tools", "internal/agent"}},
	{pkg: "internal/learn", only: true, imports: []string{"internal/db", "internal/memory", "internal/skills", "internal/config", "internal/textmatch"}},
	{pkg: "internal/checkpoint", only: true, imports: []string{"internal/config", "internal/security", "internal/fsutil"}},
	{pkg: "internal/issues", only: true, imports: []string{"internal/db", "internal/sessions", "internal/textutil"}},
	{pkg: "internal/limitwait", only: true, imports: []string{"internal/textutil"}},
	{pkg: "internal/fsutil", only: true},
	{pkg: "internal/textutil", only: true},
	{pkg: "internal/dbtest", only: true, imports: []string{"internal/db", "modernc.org/sqlite"}},
}

const importHeading = `AGENTS.md, "Architecture", forbids this import.`

// isStdlib reports whether an import path is in the standard library.
func isStdlib(path string) bool {
	first, _, _ := strings.Cut(path, "/")
	return !strings.Contains(first, ".")
}

// matchesImport reports whether imp is the allowed path. A path outside the module also
// allows its subpackages.
func matchesImport(imp, allowed string) bool {
	if strings.Contains(strings.SplitN(allowed, "/", 2)[0], ".") {
		return imp == allowed || strings.HasPrefix(imp, allowed+"/")
	}
	return imp == modulePath+"/"+allowed
}

// checkImports returns one text for each import that a rule forbids.
func checkImports(pkgs []listPkg, rules []importRule) []string {
	var out []string
	for _, p := range pkgs {
		if p.ForTest != "" {
			continue
		}
		short := strings.TrimPrefix(p.ImportPath, modulePath+"/")
		for _, r := range rules {
			if r.pkg != short {
				continue
			}
			for _, imp := range p.Imports {
				bad := false
				if r.only {
					if !isStdlib(imp) {
						bad = true
						for _, a := range r.imports {
							if matchesImport(imp, a) {
								bad = false
								break
							}
						}
					}
				} else {
					for _, a := range r.imports {
						if matchesImport(imp, a) {
							bad = true
							break
						}
					}
				}
				if bad {
					out = append(out, fmt.Sprintf("%s imports %s. %s", short, strings.TrimPrefix(imp, modulePath+"/"), importHeading))
				}
			}
		}
		// No package other than dbtest may import dbtest in a non-test build.
		if short != "internal/dbtest" {
			for _, imp := range p.Imports {
				if imp == modulePath+"/internal/dbtest" {
					out = append(out, fmt.Sprintf("%s imports internal/dbtest. %s", short, importHeading))
				}
			}
		}
	}
	return out
}

func TestImportRules(t *testing.T) {
	root := moduleRoot(t)
	for _, v := range checkImports(listPackages(t, root), importRules) {
		t.Error(v)
	}
}

func TestCheckImportsReportsAViolation(t *testing.T) {
	pkgs := []listPkg{
		{ImportPath: modulePath + "/internal/tools", Imports: []string{"context", modulePath + "/internal/agent"}},
		{ImportPath: modulePath + "/internal/issues", Imports: []string{modulePath + "/internal/db"},
			TestImports: []string{modulePath + "/internal/security", modulePath + "/internal/dbtest"}},
		{ImportPath: modulePath + "/internal/obs", Imports: []string{modulePath + "/internal/dbtest"}},
	}
	got := checkImports(pkgs, importRules)
	if len(got) != 2 ||
		!strings.Contains(got[0], "internal/tools") || !strings.Contains(got[0], "internal/agent") ||
		!strings.Contains(got[1], "internal/obs") || !strings.Contains(got[1], "internal/dbtest") {
		t.Fatalf("%q", got)
	}
	for _, v := range got {
		if !strings.Contains(v, `AGENTS.md, "Architecture"`) {
			t.Fatalf("the failure must name the AGENTS.md heading: %q", v)
		}
	}
}

func TestLeafPackageRules(t *testing.T) {
	m := modulePath + "/internal/"
	pkgs := []listPkg{
		{ImportPath: m + "fsutil", Imports: []string{"os", m + "config"}},
		{ImportPath: m + "textutil", Imports: []string{"unicode/utf8", m + "db"}},
		{ImportPath: m + "acp", Imports: []string{m + "fsutil", m + "textutil"}},
		{ImportPath: m + "brief", Imports: []string{m + "textutil"}},
		{ImportPath: m + "issues", Imports: []string{m + "textutil"}},
		{ImportPath: m + "checkpoint", Imports: []string{m + "fsutil"}},
		{ImportPath: m + "limitwait", Imports: []string{"time", m + "textutil", m + "provider"}},
	}
	got := checkImports(pkgs, importRules)
	if len(got) != 3 ||
		!strings.Contains(got[2], "internal/limitwait") || !strings.Contains(got[2], "internal/provider") ||
		!strings.Contains(got[0], "internal/fsutil") || !strings.Contains(got[0], "internal/config") ||
		!strings.Contains(got[1], "internal/textutil") || !strings.Contains(got[1], "internal/db") {
		t.Fatalf("%q", got)
	}
}
