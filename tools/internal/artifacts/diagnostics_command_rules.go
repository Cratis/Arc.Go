// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package artifacts

import (
	"fmt"
	"go/ast"
	"go/types"
	"strings"

	goanalysis "golang.org/x/tools/go/analysis"
)

func (s *declarationDiagnostics) reportType(ts *ast.TypeSpec) {
	t := s.pass.TypesInfo.Defs[ts.Name].Type()
	d := s.declarations[t]
	if d.ignored {
		return
	}
	handle := s.methods[t]["Handle"]
	if d.kind == "command" {
		s.reportCommandMethods(ts, handle, s.methods[t]["Provide"])
		return
	}
	if s.isUnmarkedCommand(d, t, handle) {
		s.report(ts.Name, "ARC0002", "type has exported data and Handle in a generator-selected package; add arc:command for generated registration, use commands.Register[T] in this package for manual registration, or arc:ignore if registered elsewhere, through a generic wrapper, or not a command")
	}
}

func (s *declarationDiagnostics) isUnmarkedCommand(d diagnosticDeclaration, t types.Type, handle *ast.FuncDecl) bool {
	return s.generatorSelected && d.kind == "" && handle != nil && commandLikeType(t) &&
		!s.manuallyRegistered[t] && !diagnosticCommandHelper(t, s.responseHandler)
}

func (s *declarationDiagnostics) reportCommandMethods(ts *ast.TypeSpec, handle, provide *ast.FuncDecl) {
	if handle == nil {
		s.report(ts.Name, "ARC0004", "command requires a directly declared exported Handle method; promoted or ignored methods do not count")
		return
	}
	if provide != nil {
		reportUnusedPreparation(s.pass, handle, provide, s.report)
	}
}

func (s *declarationDiagnostics) reportCommandDependencies(f diagnosticFunction) {
	if f.isExternalHandler() {
		s.reportExternalCommandHandler(f.decl, f.sig.Params())
	}
	if f.usesReadModelDependencies() {
		s.reportReadModelDependencies(f.decl, f.sig.Params())
	}
}

func (f diagnosticFunction) isExternalHandler() bool {
	return f.decl.Name.Name == "Handle" && f.receiver != nil && f.owner.kind != "command"
}

func (f diagnosticFunction) usesReadModelDependencies() bool {
	name := f.decl.Name.Name
	commandMethod := f.owner.kind == "command" && (name == "Handle" || name == "Provide")
	return commandMethod || f.d.kind == "validator" && f.receiver == nil
}

func (s *declarationDiagnostics) reportExternalCommandHandler(decl *ast.FuncDecl, params *types.Tuple) {
	for i := range params.Len() {
		if s.kindOf(params.At(i).Type()) == "command" {
			s.report(decl.Name, "ARC0003", "external Handle receives an arc:command; move handling to that command's Handle method")
			return
		}
	}
}

func (s *declarationDiagnostics) reportReadModelDependencies(decl *ast.FuncDecl, params *types.Tuple) {
	for i := range params.Len() {
		parameter := params.At(i)
		if s.isRequiredReadModel(parameter.Type()) {
			s.report(diagnosticParameterNode(decl, parameter), "ARC0006", "read-model dependency is a value; use an absence-aware pointer/resolver or keep required-dependency failure deliberately")
		}
	}
}

func (s *declarationDiagnostics) isRequiredReadModel(t types.Type) bool {
	// Pointers are not unwrapped: they preserve absence in a resolver
	// that explicitly supports optional read models.
	_, pointer := types.Unalias(t).(*types.Pointer)
	return !pointer && s.kindOf(t) == "readmodel"
}

func diagnosticParameterNode(decl *ast.FuncDecl, parameter *types.Var) ast.Node {
	if parameter.Pos().IsValid() {
		return &ast.Ident{NamePos: parameter.Pos(), Name: parameter.Name()}
	}
	return decl.Name
}

// A typed Register reference in the current package establishes manual registration
// intent, including aliases and inferred type arguments. Registrations in importers
// and through generic wrappers are not traced; arc:ignore suppresses those cases.
// Spelling-only lookalikes do not count.
func diagnosticManualCommands(pass *goanalysis.Pass) map[types.Type]bool {
	registered := map[types.Type]bool{}
	for identifier, instance := range pass.TypesInfo.Instances {
		if !isDiagnosticCommandRegister(pass.TypesInfo.Uses[identifier]) || instance.TypeArgs.Len() != 1 {
			continue
		}
		registered[diagnosticDeclarationType(instance.TypeArgs.At(0))] = true
	}
	return registered
}

func isDiagnosticCommandRegister(object types.Object) bool {
	function, ok := object.(*types.Func)
	return ok && function.Pkg() != nil && function.Pkg().Path() == "github.com/cratis/arc.go/commands" && function.Name() == "Register"
}

func diagnosticResponseHandler(pkg *types.Package) *types.Interface {
	for _, imported := range pkg.Imports() {
		if imported.Path() != "github.com/cratis/arc.go/commands" {
			continue
		}
		object := imported.Scope().Lookup("ResponseValueHandler")
		if object == nil {
			continue
		}
		contract, _ := object.Type().Underlying().(*types.Interface)
		return contract
	}
	return nil
}

func diagnosticCommandHelper(t types.Type, responseHandler *types.Interface) bool {
	if named, ok := t.(*types.Named); ok && diagnosticHelperName(named.Obj().Name()) {
		return true
	}
	return responseHandler != nil && (types.Implements(t, responseHandler) || types.Implements(types.NewPointer(t), responseHandler))
}

func diagnosticHelperName(name string) bool {
	return strings.HasSuffix(name, "Helper") || strings.HasSuffix(name, "Helpers") || strings.HasSuffix(name, "Extensions")
}

func commandLikeType(t types.Type) bool {
	structure, ok := t.Underlying().(*types.Struct)
	if !ok {
		return false
	}
	for i := range structure.NumFields() {
		if structure.Field(i).Exported() && !structure.Field(i).Embedded() {
			return true
		}
	}
	return false
}

func reportUnusedPreparation(pass *goanalysis.Pass, handle, provide *ast.FuncDecl, report func(ast.Node, string, string)) {
	provided, valid := diagnosticOutput(pass.TypesInfo.Defs[provide.Name].Type().(*types.Signature))
	if !valid {
		return // Invalid signatures remain arc-gen's responsibility.
	}
	payload, control := preparationType(provided)
	if control != "" && control != "preparation" {
		return
	}
	sig := pass.TypesInfo.Defs[handle.Name].Type().(*types.Signature)
	for i := range sig.Params().Len() {
		if types.Identical(sig.Params().At(i).Type(), payload) {
			return // Arc uses exact identity, not C#'s implicit assignability.
		}
	}
	report(provide.Name, "ARC0005", fmt.Sprintf("Provide payload %s is not consumed by Handle; add an exact-type parameter or return a control-only result", payload))
}
