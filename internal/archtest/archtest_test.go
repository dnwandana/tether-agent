// Package archtest checks the rules of AGENTS.md that span packages. It holds only tests.
package archtest

import (
	"encoding/json"
	"io"
	"io/fs"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const modulePath = "github.com/dnwandana/tether-agent"

// listPkg is one entry of go list -json.
type listPkg struct {
	ImportPath, Dir, ForTest           string
	Imports, TestImports, XTestImports []string
}

// moduleRoot returns the folder of go.mod. It skips the test when the go command is missing.
func moduleRoot(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("the go command is missing")
	}
	out, err := exec.Command("go", "env", "GOMOD").Output()
	if err != nil {
		t.Fatalf("go env GOMOD failed: %v", err)
	}
	mod := strings.TrimSpace(string(out))
	if mod == "" || mod == "/dev/null" {
		t.Fatal("go env GOMOD gives no go.mod file")
	}
	return filepath.Dir(mod)
}

// listPackages runs go list -json on the module root, with no -deps flag.
func listPackages(t *testing.T, root string) []listPkg {
	t.Helper()
	cmd := exec.Command("go", "list", "-json", modulePath+"/...")
	cmd.Dir = root
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go list failed: %v", err)
	}
	var pkgs []listPkg
	dec := json.NewDecoder(strings.NewReader(string(out)))
	for {
		var p listPkg
		if err := dec.Decode(&p); err == io.EOF {
			break
		} else if err != nil {
			t.Fatalf("go list output is not valid JSON: %v", err)
		}
		pkgs = append(pkgs, p)
	}
	return pkgs
}

// goFiles returns the non-test .go files under root, relative to root with "/". It skips the
// folders .git, node_modules, web, testdata, and each folder whose name starts with ".".
func goFiles(t *testing.T, root string) []string {
	t.Helper()
	var files []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name := d.Name()
		if d.IsDir() {
			if path != root && (strings.HasPrefix(name, ".") || name == "node_modules" || name == "web" || name == "testdata") {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasSuffix(name, ".go") && !strings.HasSuffix(name, "_test.go") {
			rel, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			files = append(files, filepath.ToSlash(rel))
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk of %s failed: %v", root, err)
	}
	return files
}
