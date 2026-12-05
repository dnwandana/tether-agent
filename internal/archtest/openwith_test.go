package archtest

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// openWithCalls returns the line of each call of db.OpenWith in one Go file.
func openWithCalls(filename string, src []byte) ([]int, error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, filename, src, 0)
	if err != nil {
		return nil, err
	}
	name := ""
	for _, imp := range f.Imports {
		path, err := strconv.Unquote(imp.Path.Value)
		if err != nil || path != modulePath+"/internal/db" {
			continue
		}
		name = "db"
		if imp.Name != nil {
			name = imp.Name.Name
		}
	}
	if name == "" || name == "_" || name == "." {
		return nil, nil
	}
	var lines []int
	ast.Inspect(f, func(n ast.Node) bool {
		sel, ok := n.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != "OpenWith" {
			return true
		}
		if id, ok := sel.X.(*ast.Ident); ok && id.Name == name {
			lines = append(lines, fset.Position(sel.Pos()).Line)
		}
		return true
	})
	return lines, nil
}

func TestOpenWithCallers(t *testing.T) {
	root := moduleRoot(t)
	for _, file := range goFiles(t, root) {
		if strings.HasPrefix(file, "internal/db/") || strings.HasPrefix(file, "internal/dbtest/") {
			continue
		}
		src, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(file)))
		if err != nil {
			t.Fatal(err)
		}
		lines, err := openWithCalls(file, src)
		if err != nil {
			t.Fatalf("%s: %v", file, err)
		}
		for _, line := range lines {
			t.Errorf("%s:%d calls db.OpenWith. Only internal/db and internal/dbtest may call it, because it can turn off fsync. AGENTS.md, \"Architecture\".", file, line)
		}
	}
}

func TestOpenWithCallsFindsACall(t *testing.T) {
	src := `package x
import store "github.com/dnwandana/tether-agent/internal/db"
func f() { _, _ = store.OpenWith("p", store.Options{}) }
func g() { _, _ = store.Open("p") }`
	got, err := openWithCalls("x.go", []byte(src))
	if err != nil || len(got) != 1 || got[0] != 3 {
		t.Fatal(got, err)
	}
}
