// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package artifacts

import (
	"fmt"
	"go/constant"
	"go/types"
	"slices"

	"github.com/cratis/arc.go/serialization"
)

// int32EnumMembers validates the generator-owned parser independently of wire
// consumers. Parse names are Go constant declarations, never TS export renames.
func int32EnumMembers(enum *model) (map[string]int32, error) {
	methods := codecMethodNames(enum.typ)
	if slices.Contains(methods, "UnmarshalJSON") {
		return nil, fmt.Errorf("arc:enum parse=int32 owns UnmarshalJSON; remove the hand-written method")
	}
	if len(methods) > 0 {
		return nil, fmt.Errorf("arc:enum parse=int32 cannot be combined with a custom codec (%s)", methods[0])
	}
	return int32EnumDeclarationMembers(enum)
}

func int32EnumDeclarationMembers(enum *model) (map[string]int32, error) {
	base, ok := enum.typ.Underlying().(*types.Basic)
	if !ok || base.Kind() != types.Int32 {
		return nil, fmt.Errorf("arc:enum parse=int32 requires an int32 underlying type")
	}
	members := map[string]int32{}
	scope := enum.typ.Obj().Pkg().Scope()
	for _, name := range scope.Names() {
		object, ok := scope.Lookup(name).(*types.Const)
		if !ok || !types.Identical(object.Type(), enum.typ) {
			continue
		}
		value, err := int32EnumMemberValue(name, object.Val())
		if err != nil {
			return nil, err
		}
		members[name] = value
	}
	if _, err := serialization.NewInt32Enum(members); err != nil {
		return nil, fmt.Errorf("arc:enum parse=int32: %w", err)
	}
	return members, nil
}

func int32EnumMemberValue(name string, value constant.Value) (int32, error) {
	integer, fits := constant.Int64Val(value)
	if !fits || integer < -2147483648 || integer > 2147483647 {
		return 0, fmt.Errorf("arc:enum parse=int32 member %s is outside int32", name)
	}
	return int32(integer), nil
}
