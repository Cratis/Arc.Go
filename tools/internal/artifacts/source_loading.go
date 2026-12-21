// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package artifacts

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"os/exec"
	"path"
	"path/filepath"
	"strconv"
	"strings"
)

// sourceParseMode matches the go/packages default, which promises ast.Object
// resolution to its callers.
const sourceParseMode = parser.AllErrors | parser.ParseComments

// parseFileFunc is the shape of packages.Config.ParseFile.
type parseFileFunc func(*token.FileSet, string, []byte) (*ast.File, error)

// standardLibraryRoot reports the GOROOT of the go command that go/packages
// runs in dir. An empty result disables standard-library trimming, which only
// costs load time.
func standardLibraryRoot(ctx context.Context, dir string) string {
	command := exec.CommandContext(ctx, "go", "env", "GOROOT")
	command.Dir = dir
	output, err := command.Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(output))
}

// standardLibrarySourceParser returns a packages.Config.ParseFile that parses
// every file in full and then removes function bodies from files under
// goroot/src. Loading with NeedDeps and NeedSyntax otherwise type-checks every
// standard-library function body from source on every load. The generator
// reads declarations, doc comments and directives from dependencies, and the
// standard library declares no Arc artifacts and no generated enum parsers, so
// its bodies are never read. Declarations, comments and types are unchanged.
// Bodies stay where go/types requires one, and imports used only by removed
// bodies are dropped so the trimmed package type-checks without errors.
func standardLibrarySourceParser(goroot string) parseFileFunc {
	prefix := ""
	if goroot != "" {
		prefix = filepath.Join(filepath.Clean(goroot), "src") + string(filepath.Separator)
	}
	return func(fset *token.FileSet, filename string, src []byte) (*ast.File, error) {
		file, err := parser.ParseFile(fset, filename, src, sourceParseMode)
		if err == nil && isStandardLibrarySource(filename, prefix) {
			trimFunctionBodies(file)
		}
		return file, err
	}
}

func isStandardLibrarySource(filename, prefix string) bool {
	return prefix != "" && strings.HasPrefix(filepath.Clean(filename), prefix)
}

// trimFunctionBodies removes ordinary function and method bodies and then the
// imports that only those bodies referenced. It keeps init bodies and generic
// bodies, which go/types rejects as missing.
func trimFunctionBodies(file *ast.File) {
	before := packageQualifiers(file)
	if !stripOrdinaryBodies(file) {
		return
	}
	removeBodyOnlyImports(file, before, packageQualifiers(file))
}

func stripOrdinaryBodies(file *ast.File) bool {
	trimmed := false
	for _, declaration := range file.Decls {
		if stripOrdinaryBody(declaration) {
			trimmed = true
		}
	}
	return trimmed
}

func stripOrdinaryBody(declaration ast.Decl) bool {
	function, ok := declaration.(*ast.FuncDecl)
	if !ok || !canStripBody(function) {
		return false
	}
	function.Body = nil
	return true
}

func canStripBody(function *ast.FuncDecl) bool {
	return function.Body != nil && !requiresBody(function)
}

func removeBodyOnlyImports(file *ast.File, before, after qualifiers) {
	kept := file.Imports[:0]
	for _, spec := range file.Imports {
		name, known := importName(spec)
		// An import whose qualifier is not recognised stays: a wrong guess
		// would otherwise leave an undefined reference behind.
		keep := !known || !before[name] || after[name]
		if keep {
			kept = append(kept, spec)
			continue
		}
		removeImportSpec(file, spec)
	}
	file.Imports = kept
}

func requiresBody(function *ast.FuncDecl) bool {
	if function.Recv == nil && function.Name.Name == "init" {
		return true
	}
	if hasTypeParameters(function) {
		return true
	}
	return hasGenericReceiver(function)
}

func hasTypeParameters(function *ast.FuncDecl) bool {
	return function.Type.TypeParams != nil && len(function.Type.TypeParams.List) > 0
}

func hasGenericReceiver(function *ast.FuncDecl) bool {
	if function.Recv == nil || len(function.Recv.List) == 0 {
		return false
	}
	receiver := function.Recv.List[0].Type
	if star, ok := receiver.(*ast.StarExpr); ok {
		receiver = star.X
	}
	switch receiver.(type) {
	case *ast.IndexExpr, *ast.IndexListExpr:
		return true
	}
	return false
}

type qualifiers map[string]bool

// packageQualifiers collects the unresolved identifiers used as selector
// qualifiers outside import declarations. Parser object resolution resolves
// local names, so an unresolved qualifier names an imported package.
func packageQualifiers(file *ast.File) qualifiers {
	names := qualifiers{}
	for _, declaration := range file.Decls {
		if _, isImport := importDeclaration(declaration); isImport {
			continue
		}
		ast.Inspect(declaration, names.recordSelector)
	}
	return names
}

func importDeclaration(declaration ast.Decl) (*ast.GenDecl, bool) {
	general, ok := declaration.(*ast.GenDecl)
	return general, ok && general.Tok == token.IMPORT
}

func (names qualifiers) recordSelector(node ast.Node) bool {
	if selector, ok := node.(*ast.SelectorExpr); ok {
		if identifier, ok := selector.X.(*ast.Ident); ok && identifier.Obj == nil {
			names[identifier.Name] = true
		}
	}
	return true
}

// importName returns the qualifier an import introduces. Blank, dot and cgo
// imports are reported as unknown so they are always kept.
func importName(spec *ast.ImportSpec) (string, bool) {
	if spec.Name != nil {
		switch spec.Name.Name {
		case "_", ".":
			return "", false
		}
		return spec.Name.Name, true
	}
	importPath, err := strconv.Unquote(spec.Path.Value)
	if err != nil || importPath == "C" {
		return "", false
	}
	name := path.Base(importPath)
	if isImportMajorVersion(name) {
		name = path.Base(path.Dir(importPath))
	}
	return name, true
}

func isImportMajorVersion(name string) bool {
	return len(name) > 1 && name[0] == 'v' && isDigits(name[1:])
}

func isDigits(text string) bool {
	for _, character := range text {
		if character < '0' || character > '9' {
			return false
		}
	}
	return text != ""
}

func removeImportSpec(file *ast.File, spec *ast.ImportSpec) {
	for _, declaration := range file.Decls {
		if general, isImport := importDeclaration(declaration); isImport && removeDeclarationSpec(general, spec) {
			return
		}
	}
}

func removeDeclarationSpec(general *ast.GenDecl, spec *ast.ImportSpec) bool {
	for i, candidate := range general.Specs {
		if candidate == spec {
			general.Specs = append(general.Specs[:i], general.Specs[i+1:]...)
			return true
		}
	}
	return false
}
