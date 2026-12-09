package fastconf

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPackageDocOnlyInDocFile(t *testing.T) {
	for _, pkg := range []struct{ dir, doc string }{
		{".", "doc.go"},
		{"codec", "decoder.go"},
		{"confmap", "deep.go"},
		{"contracts", "doc.go"},
		{"contracts/providertest", "providertest.go"},
		{"providerkit", "providerkit.go"},
		{"internal/scan", "scan.go"},
		{"internal/secret", "secret.go"},
		{"internal/typeinfo", "doc.go"},
		{"schema", "schema.go"},
		{"transform", "transform.go"},
	} {
		t.Run(pkg.dir, func(t *testing.T) {
			entries, err := os.ReadDir(pkg.dir)
			if err != nil {
				t.Fatal(err)
			}
			fset := token.NewFileSet()
			var documented bool
			for _, e := range entries {
				name := e.Name()
				if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
					continue
				}
				path := filepath.Join(pkg.dir, name)
				f, err := parser.ParseFile(fset, path, nil, parser.ParseComments|parser.PackageClauseOnly)
				if err != nil {
					t.Fatal(err)
				}
				if f.Doc == nil {
					continue
				}
				if name != pkg.doc {
					t.Errorf("%s: package comment must be in %s", path, pkg.doc)
				} else {
					documented = true
				}
			}
			if !documented {
				t.Errorf("%s has no package comment", filepath.Join(pkg.dir, pkg.doc))
			}
		})
	}
}

func TestExportedRootSymbolsDocumented(t *testing.T) {
	fset := token.NewFileSet()
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		name := e.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, parser.ParseComments)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range f.Decls {
			switch d := d.(type) {
			case *ast.FuncDecl:
				if d.Recv != nil && !exportedReceiver(d.Recv) {
					continue // e.g. tomlNumber.MarshalTOML, policyAdapter.Name: not in go doc
				}
				if d.Name.IsExported() && d.Doc == nil {
					t.Errorf("%s: func %s has no doc comment", fset.Position(d.Pos()), d.Name)
				}
			case *ast.GenDecl:
				if d.Tok == token.IMPORT || d.Doc != nil {
					continue
				}
				for _, s := range d.Specs {
					switch s := s.(type) {
					case *ast.TypeSpec:
						if s.Name.IsExported() && s.Doc == nil {
							t.Errorf("%s: type %s has no doc comment", fset.Position(s.Pos()), s.Name)
						}
					case *ast.ValueSpec:
						for _, n := range s.Names {
							if n.IsExported() && s.Doc == nil && s.Comment == nil {
								t.Errorf("%s: %s has no doc comment", fset.Position(n.Pos()), n)
							}
						}
					}
				}
			}
		}
	}
}
func exportedReceiver(recv *ast.FieldList) bool {
	e := recv.List[0].Type
	for {
		switch x := e.(type) {
		case *ast.StarExpr:
			e = x.X
		case *ast.IndexExpr:
			e = x.X
		case *ast.IndexListExpr:
			e = x.X
		case *ast.Ident:
			return x.IsExported()
		default:
			return false
		}
	}
}
