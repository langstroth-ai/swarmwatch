package redact_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/langstroth-ai/swarmwatch/internal/redact"
	"github.com/langstroth-ai/swarmwatch/internal/testfixtures"
)

// attrConst matches the names of attribute-key constants (AttrTurnID,
// attrPromptID).
var attrConst = regexp.MustCompile(`^[Aa]ttr[A-Z0-9]`)

// notStored are attribute-key constants whose attribute is read before
// redaction only (normalisers, input formats) and is not kept.
var notStored = map[string]bool{}

// Every attribute key the code names as a constant must be on the
// allowlist: a key the run graph, colony views or API read but the store
// drops would silently break that feature. Add new vocabulary to
// allowlist.go (or, if it is read before redaction only, to notStored).
func TestCodeVocabularyAllowed(t *testing.T) {
	root := filepath.Join(testfixtures.Root(), "..")
	fset := token.NewFileSet()
	n := 0
	for _, dir := range []string{"internal", "cmd"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			if strings.Contains(path, string(filepath.Separator)+"normalize"+string(filepath.Separator)) {
				return nil // normalisers read raw input before redaction
			}
			f, err := parser.ParseFile(fset, path, nil, 0)
			if err != nil {
				return err
			}
			ast.Inspect(f, func(x ast.Node) bool {
				vs, ok := x.(*ast.ValueSpec)
				if !ok {
					return true
				}
				for i, name := range vs.Names {
					if !attrConst.MatchString(name.Name) || i >= len(vs.Values) {
						continue
					}
					lit, ok := vs.Values[i].(*ast.BasicLit)
					if !ok || lit.Kind != token.STRING {
						continue
					}
					key, _ := strconv.Unquote(lit.Value)
					n++
					if !redact.AllowedAttrKey(key) && !notStored[key] {
						rel, _ := filepath.Rel(root, path)
						t.Errorf("%s: %s = %q is not on the redact allowlist", rel, name.Name, key)
					}
				}
				return true
			})
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if n < 100 {
		t.Fatalf("found only %d attribute constants; did the layout change?", n)
	}
}
