// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package artifacts

import (
	"go/ast"
	"go/token"
	"go/types"
	"sort"
)

// constructor is a package-level function whose result is registered lazily.
// Every non-context parameter is a dependency resolved like Handle dependencies.
type constructor struct {
	fn           *types.Func
	call         method
	result       types.Type
	returnsError bool
}

// validator is an arc:validator declaration. Exactly one of value and
// constructor is set: value registers one shared instance, constructor a
// scoped factory.
type validator struct {
	name        string
	pos         token.Pos
	model       types.Type
	concept     bool
	value       types.Type
	constructor *constructor
}

// policy is an arc:policy declaration with the same shared/scoped split.
type policy struct {
	name        string
	declaration string
	pos         token.Pos
	anonymous   bool
	value       types.Type
	constructor *constructor
}

// addRegisteredType records an arc:validator or arc:policy on a type
// declaration. The zero value of the struct is registered as a shared instance,
// by value when the value method set satisfies the contract, otherwise by pointer.
func (a *analysis) addRegisteredType(ts *ast.TypeSpec, d directives) error {
	pkg := a.pkg
	named := definedRegistrationType(pkg.TypesInfo.Defs[ts.Name].Type(), ts.Assign)
	if named == nil {
		return diagnostic(pkg, ts.Pos(), "arc:%s requires a defined nongeneric struct type", d.kind)
	}
	if _, ok := named.Underlying().(*types.Struct); !ok {
		return diagnostic(pkg, ts.Pos(), "arc:%s requires a struct type; use a constructor function for other types", d.kind)
	}
	model, value, err := sharedRegistrationContract(d.kind, named)
	if err != nil {
		return diagnostic(pkg, ts.Pos(), "%s %s", named.Obj().Name(), err.Error())
	}
	source := registrationSource{directives: d, declaration: ts.Name.Name, pos: ts.Pos()}
	return a.record(source, model, value, nil)
}

func definedRegistrationType(t types.Type, alias token.Pos) *types.Named {
	named, ok := t.(*types.Named)
	if !ok || alias.IsValid() {
		return nil
	}
	if named.TypeParams().Len() > 0 {
		return nil
	}
	return named
}

func sharedRegistrationContract(kind string, named *types.Named) (model, value types.Type, err error) {
	model, err = registrationContract(kind, named)
	if err == nil {
		return model, named, nil
	}
	pointer := types.NewPointer(named)
	pointerModel, pointerErr := registrationContract(kind, pointer)
	if pointerErr == nil {
		return pointerModel, pointer, nil
	}
	return nil, nil, err
}

// addConstructor records an arc:validator or arc:policy on a package-level
// constructor function, registered as a scoped factory.
func (a *analysis) addConstructor(decl *ast.FuncDecl, d directives) error {
	pkg := a.pkg
	if decl.Recv != nil {
		return diagnostic(pkg, decl.Pos(), "arc:%s requires a type declaration or a package-level constructor function, not a method", d.kind)
	}
	fn := pkg.TypesInfo.Defs[decl.Name].(*types.Func)
	sig := fn.Type().(*types.Signature)
	if sig.Variadic() || sig.TypeParams().Len() > 0 {
		return diagnostic(pkg, decl.Pos(), "variadic or generic arc:%s constructors are unsupported", d.kind)
	}
	c := &constructor{fn: fn, call: method{decl: decl}}
	if !c.readResults(sig.Results()) {
		return diagnostic(pkg, decl.Pos(), "arc:%s constructor must return T or (T, error)", d.kind)
	}
	if !c.readParameters(sig.Params()) {
		return diagnostic(pkg, decl.Pos(), "duplicate infrastructure parameter context")
	}
	model, err := registrationContract(d.kind, c.result)
	if err != nil {
		return diagnostic(pkg, decl.Pos(), "%s result %s", decl.Name.Name, err.Error())
	}
	source := registrationSource{directives: d, declaration: decl.Name.Name, pos: decl.Pos()}
	return a.record(source, model, nil, c)
}

func (c *constructor) readResults(results *types.Tuple) bool {
	errorType := types.Universe.Lookup("error").Type()
	switch {
	case results.Len() == 1 && !types.Identical(results.At(0).Type(), errorType):
		c.result = results.At(0).Type()
	case results.Len() == 2 && types.Identical(results.At(1).Type(), errorType):
		c.result, c.returnsError = results.At(0).Type(), true
	default:
		return false
	}
	return true
}

func (c *constructor) readParameters(params *types.Tuple) bool {
	hasContext := false
	for i := range params.Len() {
		t := params.At(i).Type()
		role := "dependency"
		if namedType(t, "context", "Context") {
			if hasContext {
				return false
			}
			role, hasContext = "context", true
		}
		c.call.params = append(c.call.params, parameter{typ: t, kind: role})
	}
	return true
}

type registrationSource struct {
	directives  directives
	declaration string
	pos         token.Pos
}

func (a *analysis) record(source registrationSource, model, value types.Type, c *constructor) error {
	d := source.directives
	if d.kind == "policy" {
		a.policies = append(a.policies, policy{name: d.name, declaration: source.declaration, pos: source.pos, anonymous: d.evaluatesAnonymous, value: value, constructor: c})
		return nil
	}
	if err := a.validatedModel(source.pos, model); err != nil {
		return err
	}
	a.validators = append(a.validators, validator{name: source.declaration, pos: source.pos, model: model, concept: d.concept, value: value, constructor: c})
	return nil
}

// checkRegistrationIdentities rejects duplicates the runtime registries would
// reject at composition, and orders registrations deterministically.
func (a *analysis) checkRegistrationIdentities() error {
	if err := a.checkValidatorIdentities(); err != nil {
		return err
	}
	return a.checkPolicyIdentities()
}

func (a *analysis) checkValidatorIdentities() error {
	key := func(t types.Type) string { return types.TypeString(t, nil) }
	sort.SliceStable(a.validators, func(i, j int) bool { return key(a.validators[i].model) < key(a.validators[j].model) })
	for i, current := range a.validators {
		// Display names determine emission order, not identity: aliases of the
		// same type need not be adjacent in that order.
		if previous, duplicate := firstValidatorFor(a.validators[:i], current.model); duplicate {
			return diagnostic(a.pkg, current.pos, "duplicate arc:validator for %s; %s already validates it", key(current.model), previous.name)
		}
	}
	return nil
}

func firstValidatorFor(ordered []validator, model types.Type) (validator, bool) {
	for _, previous := range ordered {
		if types.Identical(previous.model, model) {
			return previous, true
		}
	}
	return validator{}, false
}

func (a *analysis) checkPolicyIdentities() error {
	sort.SliceStable(a.policies, func(i, j int) bool { return a.policies[i].name < a.policies[j].name })
	for i := 1; i < len(a.policies); i++ {
		if a.policies[i-1].name == a.policies[i].name {
			return diagnostic(a.pkg, a.policies[i].pos, "duplicate arc:policy name %q; %s already declares it", a.policies[i].name, a.policies[i-1].declaration)
		}
	}
	return nil
}
