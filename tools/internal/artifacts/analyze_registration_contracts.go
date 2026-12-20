// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package artifacts

import (
	"errors"
	"go/token"
	"go/types"
)

const (
	validateSignature  = "Validate(context.Context, T) ([]validation.Result, error)"
	authorizeSignature = "Authorize(context.Context, authorization.Context) (authorization.Decision, error)"
)

// registrationContract returns the validated model for a validator, or nil for
// a policy, when t's method set satisfies the runtime interface exactly.
// Lookalike context, validation and authorization types never match.
func registrationContract(kind string, t types.Type) (types.Type, error) {
	if kind == "policy" {
		return nil, policyContract(t)
	}
	return validatorContract(t)
}

func policyContract(t types.Type) error {
	sig := registrationMethod(t, "Authorize")
	if sig == nil {
		return errors.New("must implement " + authorizeSignature)
	}
	context := namedType(sig.Params().At(1).Type(), runtimePath+"/authorization", "Context")
	decision := namedType(sig.Results().At(0).Type(), runtimePath+"/authorization", "Decision")
	if !context || !decision {
		return errors.New("must implement " + authorizeSignature)
	}
	return nil
}

func validatorContract(t types.Type) (types.Type, error) {
	sig := registrationMethod(t, "Validate")
	if sig == nil {
		return nil, errors.New("must implement " + validateSignature)
	}
	slice, ok := types.Unalias(sig.Results().At(0).Type()).(*types.Slice)
	if !ok || !namedType(slice.Elem(), runtimePath+"/validation", "Result") {
		return nil, errors.New("must implement " + validateSignature)
	}
	return sig.Params().At(1).Type(), nil
}

func registrationMethod(t types.Type, name string) *types.Signature {
	selection := types.NewMethodSet(t).Lookup(nil, name)
	if selection == nil {
		return nil
	}
	sig := selection.Obj().Type().(*types.Signature)
	if !isRegistrationSignature(sig) {
		return nil
	}
	return sig
}

func isRegistrationSignature(sig *types.Signature) bool {
	params, results := sig.Params(), sig.Results()
	paired := params.Len() == 2 && results.Len() == 2
	if sig.Variadic() || !paired {
		return false
	}
	errorType := types.Universe.Lookup("error").Type()
	return namedType(params.At(0).Type(), "context", "Context") && types.Identical(results.At(1).Type(), errorType)
}

// validatedModel rejects models the runtime registry refuses and models the
// generated adapter cannot name from the declaring package.
func (a *analysis) validatedModel(pos token.Pos, model types.Type) error {
	switch underlying := types.Unalias(model).Underlying().(type) {
	case *types.Interface, *types.Signature, *types.Chan:
		return diagnostic(a.pkg, pos, "arc:validator model %s must be a concrete type, not an interface, function or channel", types.TypeString(model, nil))
	case *types.Basic:
		if underlying.Kind() == types.UnsafePointer {
			return diagnostic(a.pkg, pos, "arc:validator model must not be unsafe.Pointer")
		}
	}
	names := registrationNames{pkg: a.pkg.Types, seen: map[types.Type]bool{}}
	if !names.nameable(model) {
		return diagnostic(a.pkg, pos, "arc:validator model %s is not nameable from package %s", types.TypeString(model, nil), a.pkg.Name)
	}
	return nil
}

type registrationNames struct {
	pkg  *types.Package
	seen map[types.Type]bool
}

func (n registrationNames) nameable(t types.Type) bool {
	if n.seen[t] {
		return true
	}
	n.seen[t] = true
	switch t := t.(type) {
	case *types.Alias:
		// The emitter names the alias, not its possibly inaccessible target.
		return n.nameableInstance(t.Obj(), t.TypeArgs())
	case *types.Named:
		return n.nameableInstance(t.Obj(), t.TypeArgs())
	case *types.Pointer, *types.Slice, *types.Array:
		return n.nameable(t.(interface{ Elem() types.Type }).Elem())
	case *types.Map:
		return n.nameableMap(t)
	case *types.Struct:
		return n.nameableStruct(t)
	default:
		return true
	}
}

func (n registrationNames) nameableInstance(obj *types.TypeName, args *types.TypeList) bool {
	foreign := obj.Pkg() != nil && obj.Pkg() != n.pkg
	if foreign && !obj.Exported() {
		return false
	}
	for i := range args.Len() {
		if !n.nameable(args.At(i)) {
			return false
		}
	}
	return true
}

func (n registrationNames) nameableMap(t *types.Map) bool {
	return n.nameable(t.Key()) && n.nameable(t.Elem())
}

func (n registrationNames) nameableStruct(t *types.Struct) bool {
	for i := range t.NumFields() {
		field := t.Field(i)
		accessible := field.Exported() || field.Pkg() == n.pkg
		if !accessible || !n.nameable(field.Type()) {
			return false
		}
	}
	return true
}
