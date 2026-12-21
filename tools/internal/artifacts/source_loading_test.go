// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package artifacts

import (
	"go/ast"
	"go/token"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/tools/go/packages"
)

func TestStandardLibraryTrimmingKeepsDeclarationsAndOnlyNeededImports(t *testing.T) {
	goroot := t.TempDir()
	filename := filepath.Join(goroot, "src", "example", "example.go")
	source := `package example

import (
	"bytes"
	_ "embed"
	"fmt"
	"io"
	"math/rand/v2"
	renamed "strings"
)

// Reader keeps its documented signature.
func Reader(b []byte) io.Reader { return bytes.NewReader(b) }

func Format() string { return fmt.Sprint(rand.Int()) }

func Upper(s string) string { return renamed.ToUpper(s) }

func init() { _ = fmt.Sprint() }

func Identity[T any](value T) T { return value }

type Box[T any] struct{ value T }

func (b *Box[T]) Value() T { return b.value }
`
	parse := standardLibrarySourceParser(goroot)
	file, err := parse(token.NewFileSet(), filename, []byte(source))
	if err != nil {
		t.Fatal(err)
	}
	assertSourceLoadingBodies(t, file)
	assertSourceLoadingImports(t, file)

	outside, err := standardLibrarySourceParser(goroot)(token.NewFileSet(), filepath.Join(t.TempDir(), "example.go"), []byte(source))
	if err != nil {
		t.Fatal(err)
	}
	if len(outside.Imports) != 6 || outside.Decls[1].(*ast.FuncDecl).Body == nil {
		t.Fatal("a file outside GOROOT was trimmed")
	}
}

func assertSourceLoadingBodies(t *testing.T, file *ast.File) {
	t.Helper()
	bodies := map[string]bool{}
	for _, declaration := range file.Decls {
		if function, ok := declaration.(*ast.FuncDecl); ok {
			bodies[function.Name.Name] = function.Body != nil
		}
	}
	want := map[string]bool{"Reader": false, "Format": false, "Upper": false, "init": true, "Identity": true, "Value": true}
	for name, kept := range want {
		if bodies[name] != kept {
			t.Errorf("%s body kept = %v, want %v", name, bodies[name], kept)
		}
	}
}

func assertSourceLoadingImports(t *testing.T, file *ast.File) {
	t.Helper()
	var imports []string
	for _, spec := range file.Imports {
		imports = append(imports, spec.Path.Value)
	}
	if got := strings.Join(imports, " "); got != `"embed" "fmt" "io"` {
		t.Fatalf("imports = %s, want the blank import, fmt for init and io for a signature", got)
	}
}

func TestStandardLibraryTrimmingLeavesTheLoadedGraphWellTyped(t *testing.T) {
	dir := consumer(t)
	put(t, filepath.Join(dir, "model.go"), `package consumer
import (
 "net/http"
 "github.com/cratis/arc.go/commands"
 "github.com/cratis/arc.go/queries"
)
type Rename struct{ Name string }
func (Rename) Handle(*http.Request) error { return nil }
var _ commands.Outcome[Rename]
var _ queries.Page[Rename]
`)
	loaded, err := packages.Load(&packages.Config{Context: t.Context(), Dir: dir, Mode: packages.NeedName | packages.NeedFiles | packages.NeedModule | packages.NeedTypes | packages.NeedSyntax | packages.NeedTypesInfo | packages.NeedImports | packages.NeedDeps | packages.NeedTypesSizes, ParseFile: standardLibrarySourceParser(standardLibraryRoot(t.Context(), dir))}, ".")
	if err != nil {
		t.Fatal(err)
	}
	trimmed, kept := map[string]int{}, map[string]int{}
	packages.Visit(loaded, nil, func(pkg *packages.Package) {
		trimmedCount, keptCount := countSourceLoadingPackageBodies(t, pkg)
		trimmed[pkg.PkgPath] += trimmedCount
		kept[pkg.PkgPath] += keptCount
	})
	if trimmed["net/http"] == 0 || kept["net/http"] != 0 {
		t.Errorf("net/http bodies trimmed %d, kept %d", trimmed["net/http"], kept["net/http"])
	}
	for _, path := range []string{"example.test/consumer", "github.com/cratis/arc.go/commands"} {
		if kept[path] == 0 || trimmed[path] != 0 {
			t.Errorf("%s bodies trimmed %d, kept %d", path, trimmed[path], kept[path])
		}
	}
	if !slices.ContainsFunc(loaded, func(pkg *packages.Package) bool { return pkg.PkgPath == "example.test/consumer" }) {
		t.Fatal("consumer package missing")
	}
}

func countSourceLoadingPackageBodies(t *testing.T, pkg *packages.Package) (trimmed, kept int) {
	t.Helper()
	if len(pkg.Errors) != 0 {
		t.Errorf("%s: %v", pkg.PkgPath, pkg.Errors)
	}
	for _, file := range pkg.Syntax {
		for _, declaration := range file.Decls {
			function, ok := declaration.(*ast.FuncDecl)
			if !ok || requiresBody(function) {
				continue
			}
			if function.Body == nil {
				trimmed++
			} else {
				kept++
			}
		}
	}
	return trimmed, kept
}
