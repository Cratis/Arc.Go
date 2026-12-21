// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package artifacts

import (
	"errors"
	"go/ast"
	"go/constant"
	"go/types"
	"testing"

	"github.com/cratis/fundamentals.go/concepts"
	"github.com/cratis/fundamentals.go/concepts/conceptstypes"
	"golang.org/x/tools/go/packages"
)

// Load the actual pinned dependency corpus; do not vendor an independently
// evolving recognizer or execute its panic-bearing application declarations.
func TestConceptProjectionUsesTheSharedDeclarationCorpus(t *testing.T) {
	loaded, err := packages.Load(&packages.Config{Context: t.Context(), Mode: packages.NeedName | packages.NeedTypes | packages.NeedSyntax | packages.NeedTypesInfo | packages.NeedImports | packages.NeedDeps, ParseFile: standardLibrarySourceParser(standardLibraryRoot(t.Context(), ""))}, "github.com/cratis/fundamentals.go/concepts/internal/corpus")
	switch {
	case err != nil,
		len(loaded) != 1,
		len(loaded[0].Errors) != 0:
		t.Fatal(loaded, err)
	}
	pkg := loaded[0]
	count := 0
	for _, file := range pkg.Syntax {
		ast.Inspect(file, func(node ast.Node) bool {
			literal := sharedConceptCaseLiteral(pkg, node)
			if literal == nil {
				return true
			}
			entry := readConceptProjectionCase(t, pkg, literal)
			count++
			t.Run(entry.name, func(t *testing.T) {
				assertConceptProjectionCase(t, pkg, literal, entry)
			})
			return false
		})
	}
	if count < 110 {
		t.Fatalf("incomplete shared declaration corpus: %d", count)
	}
}

type conceptProjectionCase struct {
	name   string
	input  types.Type
	kind   concepts.ScalarKind
	reason string
}

func readConceptProjectionCase(t *testing.T, pkg *packages.Package, literal *ast.CompositeLit) conceptProjectionCase {
	t.Helper()
	text := func(index int) string { return constant.StringVal(pkg.TypesInfo.Types[literal.Elts[index]].Value) }
	name, typeName, reason := text(0), text(1), text(6)
	kindValue, ok := constant.Uint64Val(pkg.TypesInfo.Types[literal.Elts[5]].Value)
	if !ok {
		t.Fatal("missing scalar kind", name)
	}
	var input types.Type
	if typeName != "" {
		object := pkg.Types.Scope().Lookup(typeName)
		if object == nil {
			t.Fatal("missing shared type", typeName)
		}
		input = object.Type()
	}
	return conceptProjectionCase{name: name, input: input, kind: concepts.ScalarKind(kindValue), reason: reason}
}

func assertConceptProjectionCase(t *testing.T, pkg *packages.Package, literal *ast.CompositeLit, entry conceptProjectionCase) {
	t.Helper()
	for depth := 0; depth < 3; depth++ {
		candidate := entry.input
		if candidate == nil && depth != 0 {
			continue
		}
		for range depth {
			candidate = types.NewPointer(candidate)
		}
		wire, recognized, err := conceptWire(candidate)
		assertConceptProjectionDepth(t, entry, conceptProjectionObservation{wire: wire, recognized: recognized, err: err}, func() bool {
			originalDepth, _ := constant.Int64Val(pkg.TypesInfo.Types[literal.Elts[8]].Value)
			return originalDepth+int64(depth) > 0
		})
	}
}

type conceptProjectionObservation struct {
	wire       WireType
	recognized bool
	err        error
}

func assertRejectedConceptProjection(t *testing.T, reason string, observation conceptProjectionObservation) {
	t.Helper()
	wire, recognized, err := observation.wire, observation.recognized, observation.err
	var failure *conceptstypes.TypeError
	switch {
	case !errors.Is(err, concepts.ErrInvalidConcept),
		!errors.As(err, &failure),
		string(failure.Reason) != reason,
		recognized:
		t.Fatalf("shared rejection: %v, %v, %v", wire, recognized, err)
	}
}

func expectedConceptProjectionKind(kind concepts.ScalarKind) string {
	nonNumericKinds := map[concepts.ScalarKind]string{
		concepts.KindString:   "string",
		concepts.KindBool:     "boolean",
		concepts.KindUUID:     "Guid",
		concepts.KindDateOnly: "DateOnly",
		concepts.KindTimeOnly: "TimeOnly",
		concepts.KindTimeSpan: "TimeSpan",
	}
	if expected, ok := nonNumericKinds[kind]; ok {
		return expected
	}
	return "number"
}

func sharedConceptCaseLiteral(pkg *packages.Package, node ast.Node) *ast.CompositeLit {
	literal, ok := node.(*ast.CompositeLit)
	if !ok || len(literal.Elts) != 9 {
		return nil
	}
	typ := pkg.TypesInfo.TypeOf(literal)
	if typ == nil {
		return nil
	}
	named, ok := types.Unalias(typ).(*types.Named)
	if !ok || named.Obj().Name() != "Case" {
		return nil
	}
	return literal
}

func assertConceptProjectionDepth(t *testing.T, entry conceptProjectionCase, observation conceptProjectionObservation, expectedNullable func() bool) {
	t.Helper()
	wire, recognized := observation.wire, observation.recognized
	if entry.reason != "" {
		assertRejectedConceptProjection(t, entry.reason, observation)
		return
	}
	if observation.err != nil {
		t.Fatal(observation.err)
	}
	kind := entry.kind
	if kind == concepts.KindInvalid {
		if recognized || wire != (WireType{}) {
			t.Fatal("ordinary declaration recognized", wire)
		}
		return
	}
	expected := expectedConceptProjectionKind(kind)
	nullable := expectedNullable()
	switch {
	case !recognized,
		wire.Kind != expected,
		wire.Nullable != nullable,
		wire.Target != "":
		t.Fatal("wrong scalar projection", wire, kind)
	}
}
