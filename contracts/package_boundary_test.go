package contracts

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"strconv"
	"strings"
	"testing"
)

// Describe is the only helper in this package: its signature is part of the
// provider registration API. Keep runtime and I/O helpers in providers/support.
var _ func(Provider) ProviderInfo = Describe

func forbiddenFunction(decl ast.Decl) *ast.FuncDecl {
	fn, ok := decl.(*ast.FuncDecl)
	if !ok || (fn.Recv == nil && fn.Name.Name == "Describe") {
		return nil
	}
	return fn
}

func TestContracts_AllowedImportsAndFunctions(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("read contracts directory: %v", err)
	}

	allowedImports := map[string]bool{
		"context": true,
		"time":    true,
		"github.com/fastabc/fastconf/internal/fcerr": true,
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
			if !allowedImports[importPath] {
				t.Errorf("%s imports outside the declarations allowlist: %q; move helpers to providers/support", fname, importPath)
			}
		}
		for _, decl := range file.Decls {
			if fn := forbiddenFunction(decl); fn != nil {
				t.Errorf("%s: unexpected function or method %s", fset.Position(fn.Pos()), fn.Name.Name)
			}
		}
	}
}

func TestContracts_FunctionBoundary(t *testing.T) {
	for _, tc := range []struct {
		decl      string
		forbidden bool
	}{
		{"type Describer interface { Describe() ProviderInfo }", false},
		{"func Describe(p Provider) ProviderInfo { return ProviderInfo{} }", false},
		{"func duplicatePriority(info ProviderInfo) int { return info.Priority }", true},
		{"func init() {}", true},
		{"func (info ProviderInfo) duplicatePriority() int { return info.Priority }", true},
		{"func (p *provider) Describe() ProviderInfo { return ProviderInfo{} }", true},
	} {
		file, err := parser.ParseFile(token.NewFileSet(), "fixture.go", "package contracts\n"+tc.decl, 0)
		if err != nil {
			t.Fatal(err)
		}
		if got := forbiddenFunction(file.Decls[0]) != nil; got != tc.forbidden {
			t.Errorf("%s: forbidden=%t; want %t", tc.decl, got, tc.forbidden)
		}
	}
}

type plainProvider struct{}

func (plainProvider) Name() string                           { return "plain" }
func (plainProvider) Load(context.Context) (Snapshot, error) { return Snapshot{}, nil }

type describedProvider struct{ plainProvider }

func (describedProvider) Describe() ProviderInfo {
	return ProviderInfo{Priority: 37, WatchPaths: []string{"config.toml"}}
}

func TestDescribe_OptionalMetadata(t *testing.T) {
	if info := Describe(plainProvider{}); info.Priority != 0 || info.WatchPaths != nil {
		t.Fatalf("without Describer: got %+v; want zero metadata", info)
	}
	info := Describe(describedProvider{})
	if info.Priority != 37 || len(info.WatchPaths) != 1 || info.WatchPaths[0] != "config.toml" {
		t.Fatalf("with Describer: got %+v", info)
	}
}
