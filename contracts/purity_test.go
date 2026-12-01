package contracts

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"strconv"
	"strings"
	"testing"
)

// TestContractsPackageRemainsPureDeclarations ensures the contracts package
// stays limited to interface/value declarations and does not accumulate
// runtime or I/O helpers (which belong in providerkit).
func TestContractsPackageRemainsPureDeclarations(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("read contracts directory: %v", err)
	}

	forbiddenImports := map[string]bool{
		"fmt":      true,
		"io":       true,
		"net/http": true,
		"os":       true,
		"reflect":  true,
		"sync":     true,
	}

	fset := token.NewFileSet()
	for _, entry := range entries {
		fname := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(fname, ".go") || strings.HasSuffix(fname, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, fname, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", fname, err)
		}
		for _, imp := range file.Imports {
			importPath, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				t.Fatalf("unquote import in %s: %v", fname, err)
			}
			if forbiddenImports[importPath] {
				t.Errorf("%s imports forbidden runtime package %q; move helpers to providerkit", fname, importPath)
			}
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Recv == nil {
				continue
			}
			t.Errorf("%s defines method %s; contracts must stay free of helper implementations (move to providerkit)", fname, fn.Name.Name)
		}
	}
}
