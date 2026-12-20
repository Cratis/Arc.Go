// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package artifacts

import (
	"fmt"
	"go/ast"
	"go/types"
	"reflect"
	"strings"

	goanalysis "golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/packages"
)

// AuthoringAnalyzer checks admitted, opted-in query bodies without executing
// application code or generating adapters. It shares arc-gen's declaration
// admission and Fundamentals' concept classifier; it is not a runtime validator.
var AuthoringAnalyzer = &goanalysis.Analyzer{
	Name: "arcauthoring",
	Doc:  "report ARC0015 when a primitive query argument field is converted directly to a concept",
	Run:  runAuthoringDiagnostics,
}

const queryArgumentConceptDiagnostic = "ARC0015"

func runAuthoringDiagnostics(pass *goanalysis.Pass) (any, error) {
	pkg := authoringPackage(pass)
	a, err := analyzeDeclarations(pkg, true)
	if err != nil {
		return nil, err
	}
	diagnostics, err := collectQueryArgumentDiagnostics(pkg, a.queries)
	if err != nil {
		return nil, err
	}
	for _, finding := range diagnostics {
		pass.Report(finding)
	}
	return nil, nil
}

func authoringPackage(pass *goanalysis.Pass) *packages.Package {
	// Use the driver's already type-checked package. Do not load it again, strip
	// generated symbols from its scope, or mutate the shared syntax/type graph.
	pkg := &packages.Package{
		Fset: pass.Fset, Types: pass.Pkg, TypesInfo: pass.TypesInfo, TypesSizes: pass.TypesSizes,
	}
	for _, file := range pass.Files {
		if !ast.IsGenerated(file) {
			pkg.Syntax = append(pkg.Syntax, file)
		}
	}
	return pkg
}

func collectQueryArgumentDiagnostics(pkg *packages.Package, queries []query) ([]goanalysis.Diagnostic, error) {
	var diagnostics []goanalysis.Diagnostic
	for _, q := range queries {
		found, err := queryArgumentDiagnostics(pkg, q)
		if err != nil {
			return nil, err
		}
		diagnostics = append(diagnostics, found...)
	}
	return diagnostics, nil
}

func queryArgumentDiagnostics(pkg *packages.Package, q query) ([]goanalysis.Diagnostic, error) {
	decl := q.call.decl
	if decl.Body == nil || q.args == nil {
		return nil, nil
	}
	argument := queryArgumentVariable(pkg.TypesInfo, q)
	var diagnostics []goanalysis.Diagnostic
	var failure error
	ast.Inspect(decl.Body, func(node ast.Node) bool {
		if failure != nil {
			return false
		}
		if _, closure := node.(*ast.FuncLit); closure {
			return false // No interprocedural or closure-capture analysis.
		}
		finding, err := queryConversionDiagnostic(pkg, argument, node)
		if finding != nil {
			diagnostics = append(diagnostics, *finding)
		}
		failure = err
		return failure == nil
	})
	return diagnostics, failure
}

func queryArgumentVariable(info *types.Info, q query) *types.Var {
	sig := info.Defs[q.call.decl.Name].Type().(*types.Signature)
	for i, parameter := range q.call.params {
		if parameter.kind == "arguments" {
			return sig.Params().At(i)
		}
	}
	return nil
}

func queryConversionDiagnostic(pkg *packages.Package, argument *types.Var, node ast.Node) (*goanalysis.Diagnostic, error) {
	call, ok := node.(*ast.CallExpr)
	if !ok {
		return nil, nil
	}
	if len(call.Args) != 1 || !pkg.TypesInfo.Types[call.Fun].IsType() {
		return nil, nil
	}
	selector, ok := ast.Unparen(call.Args[0]).(*ast.SelectorExpr)
	if !ok {
		return nil, nil
	}
	field := primitiveQueryArgumentField(pkg.TypesInfo, argument, selector)
	if field == nil {
		return nil, nil
	}
	target := pkg.TypesInfo.TypeOf(call)
	_, recognized, err := conceptWire(target)
	if err != nil {
		return nil, diagnostic(pkg, call.Pos(), "%v", err)
	}
	if !recognized {
		return nil, nil
	}
	return &goanalysis.Diagnostic{
		Pos: selector.Sel.Pos(), End: selector.Sel.End(), Category: queryArgumentConceptDiagnostic,
		Message: fmt.Sprintf("%s: query argument %s.%s is declared as %s and converted to %s in the body; declare the argument field as the concept so input concept validation can run",
			queryArgumentConceptDiagnostic, argument.Name(), field.Name(), field.Type(), target),
	}, nil
}

func primitiveQueryArgumentField(info *types.Info, argument *types.Var, selector *ast.SelectorExpr) *types.Var {
	receiver, ok := ast.Unparen(selector.X).(*ast.Ident)
	if !ok || info.Uses[receiver] != argument {
		return nil
	}
	selection := info.Selections[selector]
	if !isDirectArgumentField(selection) {
		return nil
	}
	field := selection.Obj().(*types.Var)
	if !field.Exported() || field.Anonymous() {
		return nil
	}
	structure := types.Unalias(argument.Type()).Underlying().(*types.Struct)
	jsonName := strings.SplitN(reflect.StructTag(structure.Tag(selection.Index()[0])).Get("json"), ",", 2)[0]
	if jsonName == "-" || !isPrimitiveArgumentFieldType(field.Type()) {
		return nil
	}
	return field
}

func isDirectArgumentField(selection *types.Selection) bool {
	return selection != nil && selection.Kind() == types.FieldVal && len(selection.Index()) == 1
}

func isPrimitiveArgumentFieldType(t types.Type) bool {
	// Aliases of built-in scalars remain primitive. Distinct named scalars,
	// pointers, nested fields, and UUID representations are outside this rule.
	primitive, ok := types.Unalias(t).(*types.Basic)
	return ok && primitive.Info()&(types.IsBoolean|types.IsInteger|types.IsFloat|types.IsString) != 0
}
