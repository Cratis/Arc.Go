// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package artifacts

import (
	"go/ast"
	"go/types"
	"reflect"

	"github.com/cratis/arc.go/metadata"
	"golang.org/x/tools/go/packages"
)

// artifactDeclarations indexes types and methods before resolving command and
// query declarations. Directives left unconsumed after those passes are misplaced.
type artifactDeclarations struct {
	a            *analysis
	docs         map[*ast.CommentGroup]directives
	models       map[string]*model
	methods      map[string]map[string]*ast.FuncDecl
	functions    []*ast.FuncDecl
	identities   map[string]bool
	namespaceSet bool
}

func collectArtifactDirectives(pkg *packages.Package) (map[*ast.CommentGroup]directives, error) {
	docs := map[*ast.CommentGroup]directives{}
	for _, file := range pkg.Syntax {
		if err := collectFileDirectives(pkg, file, docs); err != nil {
			return nil, err
		}
	}
	return docs, nil
}

func collectFileDirectives(pkg *packages.Package, file *ast.File, docs map[*ast.CommentGroup]directives) error {
	for _, group := range file.Comments {
		d, err := parseDirectives(group)
		if err != nil {
			pos := d.pos
			if !pos.IsValid() {
				pos = group.Pos()
			}
			return diagnostic(pkg, pos, "%v", err)
		}
		if d.pos.IsValid() {
			docs[group] = d
		}
	}
	return nil
}

func (s *artifactDeclarations) collect() error {
	for _, file := range s.a.pkg.Syntax {
		if err := s.collectFile(file); err != nil {
			return err
		}
	}
	return nil
}

func (s *artifactDeclarations) collectFile(file *ast.File) error {
	if err := s.collectNamespace(file.Doc); err != nil {
		return err
	}
	for _, decl := range file.Decls {
		if err := s.collectDeclaration(decl); err != nil {
			return err
		}
	}
	return nil
}

func (s *artifactDeclarations) collectDeclaration(decl ast.Decl) error {
	switch decl := decl.(type) {
	case *ast.GenDecl:
		return s.collectTypes(decl)
	case *ast.FuncDecl:
		s.functions = append(s.functions, decl)
		s.indexMethod(decl)
	}
	return nil
}

func (s *artifactDeclarations) collectNamespace(group *ast.CommentGroup) error {
	d, marked := s.docs[group]
	if !marked {
		return nil
	}
	if s.namespaceSet || !isNamespaceDirective(d) {
		return diagnostic(s.a.pkg, d.pos, "package documentation permits one arc:namespace only")
	}
	s.a.namespace, s.namespaceSet = d.namespace, true
	delete(s.docs, group)
	return nil
}

func isNamespaceDirective(d directives) bool {
	return d.hasNamespace && d.kind == "" && d.auth == nil && !d.exclude && !d.ignore
}

func (s *artifactDeclarations) collectTypes(decl *ast.GenDecl) error {
	for _, spec := range decl.Specs {
		ts, ok := spec.(*ast.TypeSpec)
		if !ok {
			continue
		}
		group := ts.Doc
		if group == nil && len(decl.Specs) == 1 {
			group = decl.Doc
		}
		if err := s.collectType(ts, group); err != nil {
			return err
		}
	}
	return nil
}

func (s *artifactDeclarations) collectType(ts *ast.TypeSpec, group *ast.CommentGroup) error {
	d, marked := s.docs[group]
	if !marked {
		return nil
	}
	delete(s.docs, group)
	if d.ignore {
		return nil
	}
	if isRegistrationDirective(d) {
		return s.a.addRegisteredType(ts, d)
	}
	return s.collectModel(ts, d)
}

func isRegistrationDirective(d directives) bool {
	return d.kind == "validator" || d.kind == "policy"
}

func (s *artifactDeclarations) collectModel(ts *ast.TypeSpec, d directives) error {
	pkg := s.a.pkg
	if d.hasNamespace || !isModelKind(d.kind) {
		return diagnostic(pkg, ts.Pos(), "type directives require arc:command or arc:readmodel")
	}
	named := definedArtifactType(pkg.TypesInfo, ts)
	if named == nil {
		return diagnostic(pkg, ts.Pos(), "artifacts require a defined nongeneric struct")
	}
	if d.name == "" {
		d.name = named.Obj().Name()
	}
	m := &model{typ: named, d: d, pos: ts.Pos()}
	switch d.kind {
	case "enum":
		s.a.enums = append(s.a.enums, m)
	case "model":
		s.a.exports = append(s.a.exports, m)
	default:
		return s.collectStructModel(ts, m)
	}
	return nil
}

func definedArtifactType(info *types.Info, ts *ast.TypeSpec) *types.Named {
	named, ok := info.Defs[ts.Name].Type().(*types.Named)
	if !ok || ts.Assign.IsValid() {
		return nil
	}
	if named.TypeParams().Len() > 0 {
		return nil
	}
	return named
}

func isModelKind(kind string) bool {
	switch kind {
	case "command", "readmodel", "enum", "model":
		return true
	default:
		return false
	}
}

func (s *artifactDeclarations) collectStructModel(ts *ast.TypeSpec, m *model) error {
	st, ok := m.typ.Underlying().(*types.Struct)
	if !ok {
		return diagnostic(s.a.pkg, ts.Pos(), "artifacts require a struct")
	}
	for i := range st.NumFields() {
		if hasArtifactDeclarationTag(st.Field(i), st.Tag(i)) {
			return diagnostic(s.a.pkg, st.Field(i).Pos(), "declaration tags and artifact directives cannot be combined")
		}
	}
	s.models[ts.Name.Name] = m
	return nil
}

func hasArtifactDeclarationTag(field *types.Var, rawTag string) bool {
	if field.Name() != "_" {
		return false
	}
	tag := reflect.StructTag(rawTag)
	_, arcTag := tag.Lookup("arc")
	_, authTag := tag.Lookup("authorize")
	return arcTag || authTag
}

func (s *artifactDeclarations) indexMethod(decl *ast.FuncDecl) {
	if decl.Recv == nil || s.ignoresMethod(decl) {
		return
	}
	t := artifactSignature(s.a.pkg, decl).Recv().Type()
	if ptr, ok := t.(*types.Pointer); ok {
		t = ptr.Elem()
	}
	named, ok := t.(*types.Named)
	if !ok {
		return
	}
	name := named.Obj().Name()
	if s.methods[name] == nil {
		s.methods[name] = map[string]*ast.FuncDecl{}
	}
	s.methods[name][decl.Name.Name] = decl
}

func (s *artifactDeclarations) ignoresMethod(decl *ast.FuncDecl) bool {
	return s.docs[decl.Doc].ignore && decl.Name.Name != "Validate"
}

func (s *artifactDeclarations) analyzeModels() error {
	for _, name := range sortedKeys(s.models) {
		if err := s.analyzeModel(name, s.models[name]); err != nil {
			return err
		}
	}
	return nil
}

func (s *artifactDeclarations) analyzeModel(name string, m *model) error {
	pkg := s.a.pkg
	declaration := metadata.Model{
		Kind: metadata.ModelKind(m.d.kind), Type: metadata.TypeName{Namespace: s.a.namespace, Name: m.d.name},
		Path: m.d.path, Authorization: m.d.auth, BlockOnValidationSeverity: m.d.severity,
	}
	if err := declaration.Validate(); err != nil {
		return diagnostic(pkg, m.pos, "invalid model metadata: %v", err)
	}
	identity := m.d.kind + ":" + m.d.name
	if s.identities[identity] {
		return diagnostic(pkg, m.pos, "duplicate artifact identity %q", m.d.name)
	}
	s.identities[identity] = true
	if m.d.kind == "readmodel" {
		s.a.models = append(s.a.models, m)
		return nil
	}
	c, err := analyzeCommand(pkg, m, s.methods[name])
	if err != nil {
		return err
	}
	s.a.commands = append(s.a.commands, c)
	return nil
}

func (s *artifactDeclarations) analyzeFunctions() error {
	for _, decl := range s.functions {
		if err := s.analyzeFunction(decl); err != nil {
			return err
		}
	}
	return nil
}

func (s *artifactDeclarations) analyzeFunction(decl *ast.FuncDecl) error {
	d, explicit := s.docs[decl.Doc]
	delete(s.docs, decl.Doc)
	if d.ignore {
		return s.checkIgnoredFunction(decl)
	}
	if explicit && isRegistrationDirective(d) {
		return s.a.addConstructor(decl, d)
	}
	owner, err := s.queryOwner(decl, d, explicit)
	if err != nil || owner == nil {
		return err
	}
	return s.addQuery(owner, d, decl)
}

func (s *artifactDeclarations) checkIgnoredFunction(decl *ast.FuncDecl) error {
	if decl.Recv != nil && decl.Name.Name == "Validate" {
		return diagnostic(s.a.pkg, decl.Pos(), "arc:ignore cannot disable runtime model validation; use explicit manual registration options")
	}
	return nil
}

func (s *artifactDeclarations) queryOwner(decl *ast.FuncDecl, d directives, explicit bool) (*model, error) {
	if explicit && !allowsQueryDirective(d) {
		return nil, diagnostic(s.a.pkg, decl.Pos(), "function directives require arc:query")
	}
	if decl.Recv != nil {
		return s.receiverQueryOwner(decl, d, explicit)
	}
	if !explicit {
		return nil, nil
	}
	owner := s.models[d.model]
	if d.kind != "query" || !isReadModel(owner) {
		return nil, diagnostic(s.a.pkg, decl.Pos(), "arc:query requires model=<local arc:readmodel type>")
	}
	return owner, nil
}

func allowsQueryDirective(d directives) bool {
	return !d.hasNamespace && (d.kind == "" || d.kind == "query")
}

func (s *artifactDeclarations) receiverQueryOwner(decl *ast.FuncDecl, d directives, explicit bool) (*model, error) {
	pkg := s.a.pkg
	sig := artifactSignature(pkg, decl)
	receiver, valueReceiver := sig.Recv().Type().(*types.Named)
	if !valueReceiver {
		return nil, queryReceiverError(pkg, decl, explicit, "query requires an unnamed value receiver")
	}
	name := receiver.Obj().Name()
	owner := s.models[name]
	if !isReadModel(owner) || !unnamedReceiver(decl) {
		return nil, queryReceiverError(pkg, decl, explicit, "query requires an unnamed value receiver on an arc:readmodel")
	}
	if d.model != "" && d.model != name {
		return nil, diagnostic(pkg, decl.Pos(), "query model conflicts with receiver")
	}
	if !explicit && !implicitQueryCandidate(owner, decl, sig) {
		return nil, nil
	}
	return owner, nil
}

func queryReceiverError(pkg *packages.Package, decl *ast.FuncDecl, explicit bool, message string) error {
	if !explicit {
		return nil
	}
	return diagnostic(pkg, decl.Pos(), "%s", message)
}

func isReadModel(m *model) bool {
	return m != nil && m.d.kind == "readmodel"
}

func unnamedReceiver(decl *ast.FuncDecl) bool {
	names := decl.Recv.List[0].Names
	return len(names) == 0 || names[0].Name == "_"
}

func implicitQueryCandidate(owner *model, decl *ast.FuncDecl, sig *types.Signature) bool {
	return decl.Name.IsExported() && sig.Results().Len() > 0 && queryCandidate(owner.typ, sig.Results().At(0).Type())
}

func (s *artifactDeclarations) addQuery(owner *model, d directives, decl *ast.FuncDecl) error {
	pkg := s.a.pkg
	q, err := analyzeQuery(pkg, owner, d, decl)
	if err != nil {
		return err
	}
	identity := "query:" + queryOrderKey(q)
	if s.identities[identity] {
		return diagnostic(pkg, decl.Pos(), "duplicate query identity %q", identity)
	}
	s.identities[identity] = true
	s.a.queries = append(s.a.queries, q)
	return nil
}

func (s *artifactDeclarations) checkRemainingDirectives() error {
	for _, file := range s.a.pkg.Syntax {
		if err := s.checkRemainingFileDirectives(file); err != nil {
			return err
		}
	}
	return nil
}

func (s *artifactDeclarations) checkRemainingFileDirectives(file *ast.File) error {
	for _, group := range file.Comments {
		if d, exists := s.docs[group]; exists {
			return diagnostic(s.a.pkg, d.pos, "misplaced arc directive")
		}
	}
	return nil
}
