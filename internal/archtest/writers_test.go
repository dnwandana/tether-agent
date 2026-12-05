package archtest

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"testing"
)

var messageWriteRe = regexp.MustCompile(`(?i)\b(UPDATE|DELETE\s+FROM)\s+messages\b`)

// messageWrites returns the line of each string literal that changes or deletes stored messages.
func messageWrites(filename string, src []byte) ([]int, error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, filename, src, 0)
	if err != nil {
		return nil, err
	}
	var lines []int
	ast.Inspect(f, func(n ast.Node) bool {
		lit, ok := n.(*ast.BasicLit)
		if !ok || lit.Kind != token.STRING {
			return true
		}
		val, err := strconv.Unquote(lit.Value)
		if err == nil && messageWriteRe.MatchString(val) {
			lines = append(lines, fset.Position(lit.Pos()).Line)
		}
		return true
	})
	return lines, nil
}

func TestMessageWriters(t *testing.T) {
	root := moduleRoot(t)
	allowed := map[string]bool{
		"internal/agent/loop.go":         true,
		"internal/sessions/retention.go": true,
	}
	for _, file := range goFiles(t, root) {
		if allowed[file] {
			continue
		}
		src, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(file)))
		if err != nil {
			t.Fatal(err)
		}
		lines, err := messageWrites(file, src)
		if err != nil {
			t.Fatalf("%s: %v", file, err)
		}
		for _, line := range lines {
			t.Errorf("%s:%d changes or deletes stored messages. No code may change or delete a stored row of a running session, because turnHistory reads only the new rows. AGENTS.md, \"Rules that span files\".", file, line)
		}
	}
}

func TestMessageWritesFindsLiterals(t *testing.T) {
	src := "package x\n" +
		"const a = `UPDATE messages SET content = ? WHERE id = ?`\n" +
		"const b = \"DELETE FROM  messages WHERE id = ?\"\n" +
		"const c = `UPDATE messages_fts SET x = 1`\n" +
		"const d = `SELECT content FROM messages`\n"
	got, err := messageWrites("x.go", []byte(src))
	if err != nil || !reflect.DeepEqual(got, []int{2, 3}) {
		t.Fatal(got, err)
	}
}
