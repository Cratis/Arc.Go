// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

// Package artifacts analyzes explicitly selected packages and emits typed Arc adapters.
package artifacts

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"sort"

	"github.com/cratis/arc.go/metadata"
	"golang.org/x/tools/go/packages"
)

const runtimePath = "github.com/cratis/arc.go"

type model struct {
	typ *types.Named
	d   directives
	pos token.Pos
}

type parameter struct {
	typ  types.Type
	kind string
}

type method struct {
	decl   *ast.FuncDecl
	params []parameter
	output types.Type // nil means error-only
}

type command struct {
	descriptor *CommandDescriptor
	model
	receiver types.Type
	handle   method
	provide  *method
	payload  types.Type
	control  string
}

type query struct {
	descriptor *QueryDescriptor
	model      *model
	d          directives
	call       method
	args       types.Type // nil means queries.NoArguments
	emission   types.Type // nonnil only for declared observable sources
	shape      queryShape
}

type analysis struct {
	pkg             *packages.Package
	namespace       string
	commands        []command
	models          []*model
	queries         []query
	exports         []*model
	enums           []*model
	validators      []validator
	policies        []policy
	graph           *Graph
	staticNamespace bool
	wireTypes       map[string]types.Type
}

func diagnostic(pkg *packages.Package, pos token.Pos, format string, args ...any) error {
	return fmt.Errorf("%s: %s", pkg.Fset.Position(pos), fmt.Sprintf(format, args...))
}

func analyze(pkg *packages.Package) (*analysis, error) {
	a, err := analyzeDeclarations(pkg, false)
	if err != nil {
		return nil, err
	}
	if needsRegistrationAnchor(a) {
		return nil, diagnostic(pkg, firstRegistrationPosition(a), "arc:validator and arc:policy are registered by RegisterArtifacts and need an arc:command, arc:readmodel or derived model in the same package")
	}
	return a, nil
}

func needsRegistrationAnchor(a *analysis) bool {
	hasRegistrations := len(a.validators)+len(a.policies) > 0
	return hasRegistrations && len(a.commands)+len(a.models) == 0 && !hasDerivedModels(a)
}

func firstRegistrationPosition(a *analysis) token.Pos {
	if len(a.validators) > 0 {
		return a.validators[0].pos
	}
	return a.policies[0].pos
}

// analyzeDeclarations can inspect handwritten declarations in an already generated
// package. Generation still reserves its output names through analyze.
func analyzeDeclarations(pkg *packages.Package, allowGeneratedNames bool) (*analysis, error) {
	docs, err := collectArtifactDirectives(pkg)
	if err != nil {
		return nil, err
	}
	a := &analysis{pkg: pkg}
	decls := artifactDeclarations{
		a: a, docs: docs, models: map[string]*model{}, methods: map[string]map[string]*ast.FuncDecl{},
		identities: map[string]bool{},
	}
	if err := decls.collect(); err != nil {
		return nil, err
	}
	if err := decls.analyzeModels(); err != nil {
		return nil, err
	}
	if err := decls.analyzeFunctions(); err != nil {
		return nil, err
	}
	if err := decls.checkRemainingDirectives(); err != nil {
		return nil, err
	}
	if err := a.checkRegistrationIdentities(); err != nil {
		return nil, err
	}
	if err := a.checkGeneratedNames(allowGeneratedNames); err != nil {
		return nil, err
	}
	sort.Slice(a.queries, func(i, j int) bool {
		return queryOrderKey(a.queries[i]) < queryOrderKey(a.queries[j])
	})
	return a, nil
}

func (a *analysis) checkGeneratedNames(allowGeneratedNames bool) error {
	if allowGeneratedNames || len(a.commands)+len(a.models)+len(a.validators)+len(a.policies) == 0 {
		return nil
	}
	for _, name := range []string{"RegisterArtifacts", "ArcBindings"} {
		if obj := a.pkg.Types.Scope().Lookup(name); obj != nil {
			return diagnostic(a.pkg, obj.Pos(), "%s is reserved for generated adapters; keep composition in another package", name)
		}
	}
	return nil
}

func queryOrderKey(q query) string {
	return q.model.d.name + "." + q.d.name
}

func analyzeCommand(pkg *packages.Package, m *model, methods map[string]*ast.FuncDecl) (command, error) {
	c := command{model: *m}
	handle := methods["Handle"]
	if handle == nil {
		return c, diagnostic(pkg, m.pos, "command requires a declared Handle method (promoted methods are not discovered)")
	}
	c.receiver = artifactSignature(pkg, handle).Recv().Type()
	var err error
	c.handle, err = analyzeMethod(pkg, handle, "command", true)
	if err != nil {
		return c, err
	}
	if err := checkValidate(pkg, m.typ, c.receiver); err != nil {
		return c, err
	}
	if provide := methods["Provide"]; provide != nil {
		err = c.analyzeProvide(pkg, provide)
	}
	return c, err
}

func (c *command) analyzeProvide(pkg *packages.Package, provide *ast.FuncDecl) error {
	p, err := analyzeMethod(pkg, provide, "command", false)
	if err != nil {
		return err
	}
	_, pointerProvider := artifactSignature(pkg, provide).Recv().Type().(*types.Pointer)
	if pointerProvider && types.Identical(c.receiver, c.typ) {
		return diagnostic(pkg, provide.Pos(), "pointer Provide cannot prepare a value-registered command")
	}
	c.provide = &p
	c.payload, c.control = preparationType(p.output)
	if c.control == "" || c.control == "preparation" {
		return c.bindProvidedPayload(pkg)
	}
	return nil
}

func (c *command) bindProvidedPayload(pkg *packages.Package) error {
	matches := 0
	for i := range c.handle.params {
		p := &c.handle.params[i]
		if !types.Identical(p.typ, c.payload) {
			continue
		}
		if p.kind != "dependency" {
			return diagnostic(pkg, c.handle.decl.Pos(), "provided payload conflicts with an infrastructure parameter")
		}
		p.kind = "provided"
		matches++
	}
	if matches != 1 {
		return diagnostic(pkg, c.handle.decl.Pos(), "Provide payload must match exactly one Handle parameter; found %d", matches)
	}
	return nil
}

func artifactSignature(pkg *packages.Package, decl *ast.FuncDecl) *types.Signature {
	return pkg.TypesInfo.Defs[decl.Name].Type().(*types.Signature)
}

func analyzeMethod(pkg *packages.Package, decl *ast.FuncDecl, kind string, allowVoid bool) (method, error) {
	m := method{decl: decl}
	sig := artifactSignature(pkg, decl)
	if !supportedArtifactSignature(sig) {
		return m, diagnostic(pkg, decl.Pos(), "variadic or generic artifact methods are unsupported")
	}
	output, ok := artifactMethodOutput(sig.Results(), allowVoid)
	if !ok {
		return m, diagnostic(pkg, decl.Pos(), "unsupported results: expected (T, error)%s", map[bool]string{true: " or error"}[allowVoid])
	}
	m.output = output
	seen := map[string]bool{}
	for i := range sig.Params().Len() {
		t := sig.Params().At(i).Type()
		role := parameterRole(t, kind)
		if role != "dependency" && seen[role] {
			return m, diagnostic(pkg, decl.Pos(), "duplicate infrastructure parameter %s", role)
		}
		seen[role] = true
		m.params = append(m.params, parameter{typ: t, kind: role})
	}
	return m, nil
}

func supportedArtifactSignature(sig *types.Signature) bool {
	return !sig.Variadic() && sig.TypeParams().Len() == 0 && sig.RecvTypeParams().Len() == 0
}

func artifactMethodOutput(results *types.Tuple, allowVoid bool) (types.Type, bool) {
	switch results.Len() {
	case 1:
		return nil, allowVoid && isErrorType(results.At(0).Type())
	case 2:
		if isErrorType(results.At(1).Type()) {
			return results.At(0).Type(), true
		}
	}
	return nil, false
}

func isErrorType(t types.Type) bool {
	return types.Identical(t, types.Universe.Lookup("error").Type())
}

func parameterRole(t types.Type, kind string) string {
	if namedType(t, "context", "Context") {
		return "context"
	}
	switch kind {
	case "command":
		if namedType(t, runtimePath+"/commands", "CommandContext") {
			return "commandContext"
		}
	case "query":
		if namedType(t, runtimePath+"/queries", "QueryContext") {
			return "queryContext"
		}
		if namedType(t, runtimePath+"/queries", "Parameters") {
			return "parameters"
		}
	}
	return "dependency"
}

func analyzeQuery(pkg *packages.Package, owner *model, d directives, decl *ast.FuncDecl) (query, error) {
	q := query{model: owner, d: d}
	if q.d.name == "" {
		q.d.name = decl.Name.Name
	}
	m, err := analyzeMethod(pkg, decl, "query", false)
	if err != nil {
		return q, err
	}
	if err := q.analyzeOutput(pkg, decl, m.output); err != nil {
		return q, err
	}
	if err := q.bindArguments(pkg, &m); err != nil {
		return q, err
	}
	q.call = m
	if err := (metadata.Model{Type: metadata.TypeName{Name: q.d.name}, Path: d.path, Authorization: d.auth}).Validate(); err != nil {
		return q, diagnostic(pkg, decl.Pos(), "invalid query metadata: %v", err)
	}
	return q, nil
}

func (q *query) analyzeOutput(pkg *packages.Package, decl *ast.FuncDecl, output types.Type) error {
	emission, recognized, err := sourceEmission(output)
	if recognized && err != nil {
		return diagnostic(pkg, decl.Pos(), "%v", err)
	}
	if recognized {
		q.emission, output = emission, emission
	}
	var supported bool
	q.shape, supported = classifyQueryShape(q.model.typ, output)
	if !supported {
		return diagnostic(pkg, decl.Pos(), "query must return or emit its owning model, pointer, slice, array, value queries.Page or queries.ObservedCollection")
	}
	return nil
}

func (q *query) bindArguments(pkg *packages.Package, m *method) error {
	for i := range m.params {
		if m.params[i].kind == "dependency" {
			return q.bindArgument(pkg, m.decl.Pos(), &m.params[i])
		}
	}
	return nil
}

func (q *query) bindArgument(pkg *packages.Package, pos token.Pos, p *parameter) error {
	named, ok := types.Unalias(p.typ).(*types.Named)
	if !ok {
		return diagnostic(pkg, pos, "first ordinary query parameter must be a named argument struct; use queries.NoArguments before services")
	}
	if _, ok := named.Underlying().(*types.Struct); !ok {
		return diagnostic(pkg, pos, "query arguments must be a named struct; use queries.NoArguments before services")
	}
	q.args = p.typ
	p.kind = "arguments"
	return checkValidate(pkg, named, p.typ)
}

func checkValidate(pkg *packages.Package, named *types.Named, receiver types.Type) error {
	for i := range named.NumMethods() {
		fn := named.Method(i)
		if fn.Name() != "Validate" {
			continue
		}
		sig := fn.Type().(*types.Signature)
		if !isValidationSignature(sig) || !matchesValidationReceiver(sig, receiver) {
			return diagnostic(pkg, fn.Pos(), "Validate must match the registered receiver and Validate(context.Context) ([]validation.Result, error)")
		}
	}
	return nil
}

func isValidationSignature(sig *types.Signature) bool {
	if sig.Variadic() || sig.Params().Len() != 1 || sig.Results().Len() != 2 {
		return false
	}
	if !namedType(sig.Params().At(0).Type(), "context", "Context") {
		return false
	}
	return isValidationResults(sig.Results().At(0).Type()) && isErrorType(sig.Results().At(1).Type())
}

func matchesValidationReceiver(sig *types.Signature, receiver types.Type) bool {
	_, methodPointer := sig.Recv().Type().(*types.Pointer)
	_, registeredPointer := receiver.(*types.Pointer)
	return !methodPointer || registeredPointer
}

func isValidationResults(t types.Type) bool {
	slice, ok := t.(*types.Slice)
	return ok && namedType(slice.Elem(), runtimePath+"/validation", "Result")
}

func namedType(t types.Type, path, name string) bool {
	n, ok := types.Unalias(t).(*types.Named)
	return ok && n.Obj().Pkg() != nil && n.Obj().Pkg().Path() == path && n.Obj().Name() == name
}

func modelShape(model, output types.Type) bool {
	_, supported := classifyQueryShape(model, output)
	return supported
}

func preparationType(t types.Type) (types.Type, string) {
	switch {
	case namedType(t, runtimePath+"/commands", "Preparation"):
		return types.Unalias(t).(*types.Named).TypeArgs().At(0), "preparation"
	case namedType(t, runtimePath+"/validation", "Result"):
		return nil, "validation"
	case isValidationResults(types.Unalias(t)):
		return nil, "validations"
	case namedType(t, runtimePath+"/authorization", "Decision"):
		return nil, "authorization"
	case isNoResponseResult(t):
		return nil, "result"
	default:
		return t, ""
	}
}

func isNoResponseResult(t types.Type) bool {
	if !namedType(t, runtimePath+"/commands", "Result") {
		return false
	}
	args := types.Unalias(t).(*types.Named).TypeArgs()
	return args.Len() == 1 && namedType(args.At(0), runtimePath+"/commands", "NoResponse")
}
