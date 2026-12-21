// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package artifacts

import (
	"fmt"
	"go/types"
)

// queryShape separates declared returns/emissions from finalized wire data.
// An element retains pointer nullability for TS preflight; wrappers are not data.
type queryShape struct {
	element                     types.Type
	collection, nullable, paged bool
}

func classifyQueryShape(model, output types.Type) (queryShape, bool) {
	shape := queryShape{}
	output = types.Unalias(output)
	if types.Identical(model, output) {
		return shape, true
	}
	if ptr, ok := output.(*types.Pointer); ok {
		shape.nullable = true
		return shape, types.Identical(types.Unalias(ptr.Elem()), model)
	}
	shape.element, shape.paged = queryOutputCollection(output)
	if shape.element == nil {
		return shape, false
	}
	shape.collection = true
	elem := types.Unalias(shape.element)
	if ptr, ok := elem.(*types.Pointer); ok {
		elem = types.Unalias(ptr.Elem())
	}
	return shape, types.Identical(elem, model)
}

func queryOutputCollection(output types.Type) (element types.Type, paged bool) {
	if elem, ok := queryCollectionElement(output); ok {
		return elem, false
	}
	named, ok := output.(*types.Named)
	if !ok || named.TypeArgs().Len() != 1 {
		return nil, false
	}
	switch {
	case namedType(named, runtimePath+"/queries", "Page"):
		return named.TypeArgs().At(0), true
	case namedType(named, runtimePath+"/queries", "ObservedCollection"):
		return named.TypeArgs().At(0), false
	default:
		return nil, false
	}
}

func queryCandidate(model, output types.Type) bool {
	_, recognized, _ := sourceEmission(output)
	return recognized || modelShape(model, output)
}

// sourceEmission recognizes declarations by package/type identity, never by
// structural searching. Ordinary assignment preserves CurrentSource at runtime.
func sourceEmission(output types.Type) (types.Type, bool, error) {
	declared := types.Unalias(output)
	base := declared
	pointer := false
	if ptr, ok := base.(*types.Pointer); ok {
		pointer, base = true, types.Unalias(ptr.Elem())
	}
	named, recognized := asObservableDeclaration(base)
	if !recognized {
		return nil, false, nil
	}
	if named.TypeArgs().Len() != 1 || pointer != observableDeclarationRequiresPointer(named.Obj().Name()) {
		return nil, true, fmt.Errorf("unsupported observable declaration: use Source[O], CurrentSource[O], *State[O] or *Subject[O]")
	}
	emission := named.TypeArgs().At(0)
	if err := validateObservableSourceAssignment(declared, emission, named.Obj().Pkg()); err != nil {
		return nil, true, err
	}
	return emission, true, nil
}

func asObservableDeclaration(base types.Type) (*types.Named, bool) {
	named, ok := base.(*types.Named)
	if !ok {
		return nil, false
	}
	pkg := named.Obj().Pkg()
	if pkg == nil || pkg.Path() != runtimePath+"/observable" {
		return nil, false
	}
	switch named.Obj().Name() {
	case "Source", "CurrentSource", "State", "Subject":
		return named, true
	default:
		return nil, false
	}
}

func observableDeclarationRequiresPointer(name string) bool {
	return name == "State" || name == "Subject"
}

func validateObservableSourceAssignment(declared, emission types.Type, pkg *types.Package) error {
	source := pkg.Scope().Lookup("Source")
	if source == nil {
		return fmt.Errorf("observable.Source is unavailable")
	}
	target, err := types.Instantiate(nil, source.Type(), []types.Type{emission}, true)
	if err != nil || !types.AssignableTo(declared, target) {
		return fmt.Errorf("observable declaration is not assignable to Source[O]")
	}
	return nil
}
