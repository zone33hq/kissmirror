// Package repo holds tests about the repository itself rather than about a
// package: what CI relies on being true of the tree.
package repo

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// root is the repository root, from this package's directory.
const root = "../.."

// TestFuzzTargetsAllRun checks the Makefile's derived FUZZ_TARGETS against
// what go/parser finds: every fuzz function under cmd/ and internal/, and
// nothing else, so `make fuzz` and CI's shards run them all (CI spec §3.1).
func TestFuzzTargetsAllRun(t *testing.T) {
	want := fuzzFunctions(t)
	if len(want) == 0 {
		t.Fatal("found no fuzz function under cmd/ or internal/")
	}
	cmd := exec.Command("make", "-s", "fuzz-list")
	cmd.Dir = root
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("make -s fuzz-list: %v", err)
	}
	got := strings.Fields(string(out))
	slices.Sort(got)
	for _, w := range want {
		if !slices.Contains(got, w) {
			t.Errorf("%s is a fuzz function that make fuzz does not run", w)
		}
	}
	for _, g := range got {
		if !slices.Contains(want, g) {
			t.Errorf("make fuzz runs %s, which is not a fuzz function", g)
		}
	}
}

// fuzzFunctions lists ./<package dir>:<name> for every top-level function of
// a _test.go file under cmd/ and internal/ named Fuzz… whose only parameter is
// a *testing.F, sorted.
func fuzzFunctions(t *testing.T) []string {
	t.Helper()
	var found []string
	fset := token.NewFileSet()
	for _, top := range []string{"cmd", "internal"} {
		err := filepath.WalkDir(filepath.Join(root, top), func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() && d.Name() == "testdata" {
				return filepath.SkipDir
			}
			if d.IsDir() || !strings.HasSuffix(path, "_test.go") {
				return nil
			}
			f, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
			if err != nil {
				return err
			}
			rel, err := filepath.Rel(root, filepath.Dir(path))
			if err != nil {
				return err
			}
			for _, decl := range f.Decls {
				fn, ok := decl.(*ast.FuncDecl)
				if !ok || fn.Recv != nil || !strings.HasPrefix(fn.Name.Name, "Fuzz") || !takesF(fn) {
					continue
				}
				found = append(found, "./"+filepath.ToSlash(rel)+":"+fn.Name.Name)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	slices.Sort(found)
	return slices.Compact(found)
}

// takesF reports whether fn's only parameter is a *testing.F.
func takesF(fn *ast.FuncDecl) bool {
	params := fn.Type.Params.List
	if len(params) != 1 || len(params[0].Names) > 1 {
		return false
	}
	star, ok := params[0].Type.(*ast.StarExpr)
	if !ok {
		return false
	}
	sel, ok := star.X.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	pkg, ok := sel.X.(*ast.Ident)
	return ok && pkg.Name == "testing" && sel.Sel.Name == "F"
}
