// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package artifacts

import (
	"go/ast"
	"go/token"
	"go/types"
	"strings"

	goanalysis "golang.org/x/tools/go/analysis"
)

// DeclarationAnalyzer checks Arc authoring conventions before generator admission.
// It uses the driver's type graph, ignores generated files and arc:ignore, and
// never loads packages or executes user code. Diagnostics are advisory; arc-gen
// and runtime registration remain the admission authorities.
var DeclarationAnalyzer = &goanalysis.Analyzer{
	Name:      "arcdeclarations",
	Doc:       "report ARC0001-0006, ARC0014 and ARC0019 on Arc declarations",
	Run:       runDeclarationDiagnostics,
	FactTypes: []goanalysis.Fact{new(declarationFact)},
}

// declarationFact carries only opted-in identities, never source names or paths.
// The analysis driver transports these across imports for the selected build.
type declarationFact struct{ Kind string }

func (*declarationFact) AFact() {}

type diagnosticDeclaration struct {
	kind    string
	ignored bool
	query   bool
	model   string
}

type diagnosticFunction struct {
	decl     *ast.FuncDecl
	sig      *types.Signature
	receiver types.Type
	owner    diagnosticDeclaration
	d        diagnosticDeclaration
}

// declarationDiagnostics indexes declarations before running checks that need
// to see methods and opt-in identities from the whole package.
type declarationDiagnostics struct {
	pass               *goanalysis.Pass
	declarations       map[types.Type]diagnosticDeclaration
	methods            map[types.Type]map[string]*ast.FuncDecl
	typesInSource      []*ast.TypeSpec
	functions          []*ast.FuncDecl
	generatorSelected  bool
	manuallyRegistered map[types.Type]bool
	responseHandler    *types.Interface
}

func runDeclarationDiagnostics(pass *goanalysis.Pass) (any, error) {
	s := declarationDiagnostics{
		pass:               pass,
		declarations:       map[types.Type]diagnosticDeclaration{},
		methods:            map[types.Type]map[string]*ast.FuncDecl{},
		manuallyRegistered: diagnosticManualCommands(pass),
		responseHandler:    diagnosticResponseHandler(pass.Pkg),
	}
	s.collect()
	s.exportFacts()
	// Replay declarations in source order, never map order, for reproducible diagnostics.
	for _, ts := range s.typesInSource {
		s.reportType(ts)
	}
	for _, decl := range s.functions {
		s.reportFunction(decl)
	}
	return nil, nil
}

func (s *declarationDiagnostics) report(node ast.Node, code, message string) {
	s.pass.Report(goanalysis.Diagnostic{Pos: node.Pos(), End: node.End(), Category: code, Message: code + ": " + message})
}

func (s *declarationDiagnostics) collect() {
	for _, file := range s.pass.Files {
		if !ast.IsGenerated(file) {
			s.collectFile(file)
		}
	}
}

func (s *declarationDiagnostics) collectFile(file *ast.File) {
	for _, declaration := range file.Decls {
		switch decl := declaration.(type) {
		case *ast.GenDecl:
			s.collectTypes(decl)
		case *ast.FuncDecl:
			s.collectFunction(decl)
		}
	}
}

func (s *declarationDiagnostics) collectTypes(decl *ast.GenDecl) {
	for _, spec := range decl.Specs {
		ts, ok := spec.(*ast.TypeSpec)
		if !ok {
			continue
		}
		group := ts.Doc
		if group == nil && len(decl.Specs) == 1 {
			group = decl.Doc
		}
		s.collectType(ts, group)
	}
}

func (s *declarationDiagnostics) collectType(ts *ast.TypeSpec, group *ast.CommentGroup) {
	d := s.selectDeclaration(group)
	// An alias is a reference, not a second model declaration.
	if ts.Assign.IsValid() {
		return
	}
	t := s.pass.TypesInfo.Defs[ts.Name].Type()
	s.declarations[t] = d
	s.typesInSource = append(s.typesInSource, ts)
	if d.isActiveCommandOrReadModel() {
		reportAuthorizationConflict(group, s.report)
	}
}

func (s *declarationDiagnostics) collectFunction(decl *ast.FuncDecl) {
	d := s.selectDeclaration(decl.Doc)
	s.functions = append(s.functions, decl)
	if decl.Recv == nil {
		return
	}
	sig := s.signature(decl)
	t := diagnosticDeclarationType(sig.Recv().Type())
	if s.methods[t] == nil {
		s.methods[t] = map[string]*ast.FuncDecl{}
	}
	if !d.ignored {
		s.methods[t][decl.Name.Name] = decl
	}
}

func (s *declarationDiagnostics) selectDeclaration(group *ast.CommentGroup) diagnosticDeclaration {
	d := diagnosticDirectives(group)
	s.generatorSelected = s.generatorSelected || d.kind != "" && !d.ignored
	return d
}

func (s *declarationDiagnostics) signature(decl *ast.FuncDecl) *types.Signature {
	return s.pass.TypesInfo.Defs[decl.Name].Type().(*types.Signature)
}

func (s *declarationDiagnostics) reportFunction(decl *ast.FuncDecl) {
	d := diagnosticDirectives(decl.Doc)
	if d.ignored {
		return
	}
	sig := s.signature(decl)
	receiver := diagnosticReceiver(sig)
	owner := s.declarations[diagnosticDeclarationType(receiver)]
	if owner.ignored {
		return
	}
	f := diagnosticFunction{decl: decl, sig: sig, receiver: receiver, owner: owner, d: d}
	s.reportCommandDependencies(f)
	s.reportQuery(f)
}

func diagnosticReceiver(sig *types.Signature) types.Type {
	if sig.Recv() == nil {
		return nil
	}
	return diagnosticBaseType(sig.Recv().Type())
}

func (d diagnosticDeclaration) isActiveCommandOrReadModel() bool {
	return !d.ignored && (d.kind == "command" || d.kind == "readmodel")
}

func (s *declarationDiagnostics) exportFacts() {
	if s.pass.ExportObjectFact == nil {
		return
	}
	for typ, d := range s.declarations {
		named, ok := typ.(*types.Named)
		if ok && d.isActiveCommandOrReadModel() {
			s.pass.ExportObjectFact(named.Obj(), &declarationFact{Kind: d.kind})
		}
	}
}

func (s *declarationDiagnostics) kindOf(t types.Type) string {
	t = diagnosticDeclarationType(t)
	if d, exists := s.declarations[t]; exists {
		if d.ignored {
			return ""
		}
		return d.kind
	}
	named, ok := t.(*types.Named)
	if !ok || s.pass.ImportObjectFact == nil {
		return ""
	}
	var fact declarationFact
	if s.pass.ImportObjectFact(named.Obj(), &fact) {
		return fact.Kind
	}
	return ""
}

// diagnosticDirectives records artifact selection without validating admission.
// Deliberately do not call parseDirectives: contradictory authorization and
// generic query declarations must be reportable before arc-gen rejects them.
func diagnosticDirectives(group *ast.CommentGroup) diagnosticDeclaration {
	var d diagnosticDeclaration
	if group == nil {
		return d
	}
	for _, comment := range group.List {
		d.applyDirective(diagnosticDirectiveWords(comment))
	}
	return d
}

func diagnosticDirectiveWords(comment *ast.Comment) []string {
	return strings.Fields(strings.TrimSpace(strings.TrimPrefix(comment.Text, "//")))
}

func (d *diagnosticDeclaration) applyDirective(words []string) {
	if len(words) == 0 {
		return
	}
	switch words[0] {
	case "arc:command", "arc:readmodel", "arc:validator", "arc:model", "arc:enum", "arc:policy", "arc:derived":
		d.kind = strings.TrimPrefix(words[0], "arc:")
	case "arc:query":
		d.kind = "query"
		d.query = true
		d.applyQueryModel(words[1:])
	case "arc:ignore":
		d.ignored = true
	}
}

func (d *diagnosticDeclaration) applyQueryModel(words []string) {
	for _, word := range words {
		if value, ok := strings.CutPrefix(word, "model="); ok {
			d.model = value
		}
	}
}

func diagnosticDeclarationType(t types.Type) types.Type {
	t = diagnosticBaseType(t)
	if named, ok := t.(*types.Named); ok {
		return named.Origin()
	}
	return t
}

func diagnosticBaseType(t types.Type) types.Type {
	if t == nil {
		return nil
	}
	t = types.Unalias(t)
	if pointer, ok := t.(*types.Pointer); ok {
		return types.Unalias(pointer.Elem())
	}
	return t
}

func reportAuthorizationConflict(group *ast.CommentGroup, report func(ast.Node, string, string)) {
	if group == nil {
		return
	}
	var anonymous *ast.Comment
	restricted := false
	for _, comment := range group.List {
		words := diagnosticDirectiveWords(comment)
		if len(words) == 0 {
			continue
		}
		switch words[0] {
		case "arc:allow-anonymous":
			anonymous = comment
		case "arc:authorize":
			restricted = true
		}
	}
	if anonymous != nil && restricted {
		// Point at the marker, not the entire comment including its //.
		node := &ast.Ident{NamePos: anonymous.Pos() + token.Pos(strings.Index(anonymous.Text, "arc:")), Name: "arc:allow-anonymous"}
		report(node, "ARC0019", "allow-anonymous conflicts with authorize on this declaration; keep one authorization level")
	}
}
