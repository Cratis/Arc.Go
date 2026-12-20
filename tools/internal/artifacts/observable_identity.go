// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package artifacts

import (
	"fmt"
	"go/types"

	"github.com/cratis/arc-go/internal/modelshape"
)

// validateObservableGoIdentity admits an observable collection element whose
// client key agrees with the server delta key. Like C# ChangeSetComputor and the
// Arc client (7c1e780), an element without any conventional ID/Id member and
// without a serialized id property is identity-less: the server falls back to
// JSON-set deltas and the client removes and reconciles by JSON or position.
func validateObservableGoIdentity(model *types.Named) error {
	members, err := compilerFields(model)
	if err != nil {
		return err
	}
	st := model.Underlying().(*types.Struct)
	// Runtime identity discovery ignores JSON visibility and visits promoted
	// fields too. Reject competing conventional members, including hidden ones,
	// rather than publish a client key that can differ from the server delta key.
	switch conventionalIdentityMembers(st, map[*types.Struct]bool{}) {
	case 0:
		return validateIdentitylessObservableMembers(members)
	case 1:
		return validateDirectObservableIdentity(st, members)
	default:
		return fmt.Errorf("observable collection requires one unambiguous conventional identity member ID/Id, including JSON-hidden and embedded members")
	}
}

func validateIdentitylessObservableMembers(members []modelshape.WireField[types.Type]) error {
	for _, member := range members {
		if member.Name == "id" {
			return fmt.Errorf("observable collection serializes id without a conventional identity member ID/Id; the client would key by id while the server delta falls back to JSON comparison")
		}
	}
	return nil
}

func validateDirectObservableIdentity(st *types.Struct, members []modelshape.WireField[types.Type]) error {
	for _, member := range members {
		if isDirectRequiredID(member) && isConventionalIdentityName(st.Field(member.Index[0]).Name()) {
			return nil
		}
	}
	return fmt.Errorf("observable collection requires a selected direct ID/Id serialized as id; identity metadata alone is not a client delta extractor")
}

func isDirectRequiredID(member modelshape.WireField[types.Type]) bool {
	return member.Name == "id" && len(member.Index) == 1 && !member.OmitEmpty && !member.OmitZero
}

func isConventionalIdentityName(name string) bool {
	return name == "ID" || name == "Id"
}

func conventionalIdentityMembers(st *types.Struct, seen map[*types.Struct]bool) int {
	if seen[st] {
		return 0
	}
	seen[st] = true
	defer delete(seen, st)
	count := 0
	for i := 0; i < st.NumFields(); i++ {
		field := st.Field(i)
		if field.Exported() && isConventionalIdentityName(field.Name()) {
			count++
		}
		if embedded, ok := embeddedIdentityStruct(field); ok {
			count += conventionalIdentityMembers(embedded, seen)
		}
	}
	return count
}

func embeddedIdentityStruct(field *types.Var) (*types.Struct, bool) {
	if !field.Embedded() {
		return nil, false
	}
	typ := types.Unalias(field.Type())
	if pointer, ok := typ.(*types.Pointer); ok {
		typ = types.Unalias(pointer.Elem())
	}
	st, ok := typ.Underlying().(*types.Struct)
	return st, ok
}
