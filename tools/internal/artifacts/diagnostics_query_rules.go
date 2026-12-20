// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package artifacts

import (
	"go/ast"
	"go/types"
)

func (s *declarationDiagnostics) reportQuery(f diagnosticFunction) {
	modelType := s.queryModelType(f)
	if s.declarations[diagnosticDeclarationType(modelType)].kind != "readmodel" {
		return
	}
	if !f.d.query && !diagnosticQueryConvention(f.decl) {
		return
	}
	reportAuthorizationConflict(f.decl.Doc, s.report)
	output, validResults := diagnosticOutput(f.sig)
	if output == nil {
		if f.d.query {
			s.report(f.decl.Name, "ARC0001", "query must return (owning-model shape, error)")
		}
		return
	}
	s.reportQueryOutput(f, modelType, output, validResults)
}

func (s *declarationDiagnostics) queryModelType(f diagnosticFunction) types.Type {
	hasModelDirective := f.d.query && f.d.model != ""
	if f.receiver != nil || !hasModelDirective {
		return f.receiver
	}
	if object := s.pass.Pkg.Scope().Lookup(f.d.model); object != nil {
		return types.Unalias(object.Type())
	}
	return nil
}

func (s *declarationDiagnostics) reportQueryOutput(f diagnosticFunction, modelType, output types.Type, validResults bool) {
	shape, source := diagnosticQueryShape(modelType, output)
	// Implicit discovery deliberately ignores unrelated returns, unlike
	// C# static-method discovery. Explicit queries still diagnose them.
	recognized := f.d.query || source || shape
	valid := validResults && shape
	if recognized && !valid {
		s.report(f.decl.Name, "ARC0001", "query must return (owning-model shape, error), optionally in an admitted observable source")
	}
	if shape && hasDiagnosticTypeParams(f.sig) {
		s.report(f.decl.Name, "ARC0014", "query cannot be generic; use a concrete declaration or move the helper outside query discovery")
	}
}

func hasDiagnosticTypeParams(sig *types.Signature) bool {
	return sig.TypeParams().Len() > 0 || sig.RecvTypeParams().Len() > 0
}

func diagnosticQueryShape(modelType, output types.Type) (shape, source bool) {
	emission, source, sourceError := sourceEmission(output)
	if source {
		output = emission
	}
	return sourceError == nil && output != nil && modelShape(modelType, output), source
}

func diagnosticQueryConvention(decl *ast.FuncDecl) bool {
	if !decl.Name.IsExported() {
		return false
	}
	if decl.Recv == nil || len(decl.Recv.List) != 1 {
		return false
	}
	receiver := decl.Recv.List[0]
	if _, pointer := receiver.Type.(*ast.StarExpr); pointer {
		return false
	}
	return len(receiver.Names) == 0 || len(receiver.Names) == 1 && receiver.Names[0].Name == "_"
}

func diagnosticOutput(sig *types.Signature) (types.Type, bool) {
	results := sig.Results()
	if results.Len() == 0 || types.Identical(results.At(0).Type(), types.Universe.Lookup("error").Type()) {
		return nil, false
	}
	return results.At(0).Type(), results.Len() == 2 && types.Identical(results.At(1).Type(), types.Universe.Lookup("error").Type())
}
