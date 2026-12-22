// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package enumcontract_test

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"reflect"
	"strconv"
	"testing"

	"github.com/cratis/arc.go/serialization"
)

type outcome struct {
	Accepted bool
	Output   *string
	Error    *string
}

type readCase struct {
	ID, Type, Input string
	Nullable        bool
	Accepted        bool
	Value           *string
	Write           *outcome
	Error           *string
}

type writeCase struct {
	ID, Type, Value string
	Accepted        bool
	Output          *string
	Error           *string
}

type member struct{ Name, Value string }
type profile struct {
	Runtime, Arc, Fundamentals string
	Members                    map[string][]member
	Reads                      []readCase
	Writes                     []writeCase
	Inputs                     map[string]string
}

func loadJSON(t *testing.T, file string, target any) {
	t.Helper()
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, target); err != nil {
		t.Fatal(err)
	}
}

func pinnedProfile(t *testing.T) profile {
	t.Helper()
	var actual profile
	loadJSON(t, "profile.json", &actual)
	if [3]string{actual.Runtime, actual.Arc, actual.Fundamentals} != [3]string{"10.0.12", "1.0.0+7c1e78075b737df64f69fddfaae83374f75e3612", "1.0.0+14037b1ff8346b7944ad48065b8f66feca80dab5"} {
		t.Fatal("unexpected reference profile")
	}
	assertReferenceProfileInventory(t, actual)
	var corpus struct {
		Reads  []readCase
		Writes []writeCase
	}
	loadJSON(t, "corpus.json", &corpus)
	if len(actual.Reads) != len(corpus.Reads) || len(actual.Writes) != len(corpus.Writes) {
		t.Fatal("missing observations")
	}
	assertEnumReadObservations(t, actual.Reads, corpus.Reads)
	assertEnumWriteObservations(t, actual.Writes, corpus.Writes)
	return actual
}

func assertReferenceProfileInventory(t *testing.T, actual profile) {
	t.Helper()
	files := []string{"corpus.json", "reference/Program.cs", "reference/Reference.csproj", "reference/packages.lock.json"}
	if [4]int{len(actual.Inputs), len(actual.Reads), len(actual.Writes), len(actual.Members)} != [4]int{len(files), 75, 11, 5} {
		t.Fatal("incomplete profile inventory")
	}
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if actual.Inputs[file] != fmt.Sprintf("%x", sha256.Sum256(data)) {
			t.Fatalf("reference input drift: %s", file)
		}
	}
}

func assertEnumReadObservations(t *testing.T, rows, corpus []readCase) {
	t.Helper()
	seen := map[string]bool{}
	for index, row := range rows {
		input := corpus[index]
		key := row.Type + "/" + row.ID
		if [3]string{row.ID, row.Type, row.Input} != [3]string{input.ID, input.Type, input.Input} {
			t.Fatalf("changed or duplicate read %s", key)
		}
		if seen[key] || row.Nullable != input.Nullable {
			t.Fatalf("changed or duplicate read %s", key)
		}
		seen[key] = true
		assertEnumReadOutcome(t, key, row)
	}
}

func assertEnumReadOutcome(t *testing.T, key string, row readCase) {
	t.Helper()
	if [2]bool{row.Error == nil, row.Write != nil} != [2]bool{row.Accepted, row.Accepted} {
		t.Fatalf("invalid read outcome %s", key)
	}
	if row.Accepted {
		wantNull := row.Nullable && row.Input == "null"
		if (row.Value == nil) != wantNull {
			t.Fatalf("invalid read outcome %s", key)
		}
	}
	if row.Write == nil {
		return
	}
	if [2]bool{row.Write.Error == nil, row.Write.Output != nil} != [2]bool{row.Write.Accepted, row.Write.Accepted} {
		t.Fatalf("invalid reserialization outcome %s", key)
	}
}

func assertEnumWriteObservations(t *testing.T, rows, corpus []writeCase) {
	t.Helper()
	seen := map[string]bool{}
	for index, row := range rows {
		input := corpus[index]
		key := row.Type + "/" + row.ID
		if seen[key] || [3]string{row.ID, row.Type, row.Value} != [3]string{input.ID, input.Type, input.Value} {
			t.Fatalf("invalid write observation %s", key)
		}
		if [2]bool{row.Error == nil, row.Output != nil} != [2]bool{row.Accepted, row.Accepted} {
			t.Fatalf("invalid write observation %s", key)
		}
		seen[key] = true
	}
}

func parsers(t *testing.T, fixture profile) map[string]*serialization.Int32Enum[int32] {
	t.Helper()
	result := map[string]*serialization.Int32Enum[int32]{}
	for _, name := range []string{"State", "Access"} {
		members := map[string]int32{}
		for _, m := range fixture.Members[name] {
			value, err := strconv.ParseInt(m.Value, 10, 32)
			if err != nil {
				t.Fatal(err)
			}
			members[m.Name] = int32(value)
		}
		parser, err := serialization.NewInt32Enum(members)
		if err != nil {
			t.Fatal(err)
		}
		result[name] = parser
	}
	return result
}

func TestInt32RuntimeMatchesActualArcReference(t *testing.T) {
	fixture := pinnedProfile(t)
	parsers := parsers(t, fixture)
	assertInt32Reads(t, fixture.Reads, parsers)
	assertInt32Writes(t, fixture.Writes, parsers)
}

func assertInt32Reads(t *testing.T, rows []readCase, parsers map[string]*serialization.Int32Enum[int32]) {
	t.Helper()
	cases := make([]int32ReferenceCase, 0, len(rows))
	for _, row := range rows {
		parser, supported := parsers[row.Type]
		if !supported {
			continue // Wide/Tiny/Unsigned are explicitly unimplemented controls.
		}
		cases = append(cases, int32ReferenceCase{row.Type + "/" + row.ID, func(t *testing.T) {
			assertInt32Read(t, parser, row)
		}})
	}
	runInt32ReferenceCases(t, cases)
	if len(cases) != 65 {
		t.Fatalf("Int32 read inventory=%d", len(cases))
	}
}

func assertInt32Read(t *testing.T, parser *serialization.Int32Enum[int32], row readCase) {
	t.Helper()
	if row.Nullable && row.Input == "null" {
		assertInt32NullableRead(t, row)
		return
	}
	assertInt32Parse(t, parser, row)
}

func assertInt32Parse(t *testing.T, parser *serialization.Int32Enum[int32], row readCase) {
	t.Helper()
	value, err := parser.ParseJSON([]byte(row.Input))
	if (err == nil) != row.Accepted {
		t.Fatalf("accepted=%v, want %v; error=%v", err == nil, row.Accepted, err)
	}
	if err != nil {
		if !errors.Is(err, serialization.ErrInvalidEnumValue) || value != 0 {
			t.Fatalf("failure value=%d error=%v", value, err)
		}
		return
	}
	if row.Value == nil || strconv.FormatInt(int64(value), 10) != *row.Value {
		t.Fatalf("value=%d want=%v", value, row.Value)
	}
	wire, err := serialization.Marshal(value)
	assertInt32Wire(t, wire, err, *row.Write)
}

func assertInt32NullableRead(t *testing.T, row readCase) {
	t.Helper()
	var nullable *int32
	err := serialization.Unmarshal([]byte(row.Input), &nullable)
	switch {
	case err != nil, nullable != nil, !row.Accepted:
		t.Fatalf("nullable=%v error=%v", nullable, err)
	}
}

func assertInt32Writes(t *testing.T, rows []writeCase, parsers map[string]*serialization.Int32Enum[int32]) {
	t.Helper()
	count := 0
	for _, row := range rows {
		if _, supported := parsers[row.Type]; !supported {
			continue
		}
		count++
		t.Run("write/"+row.Type+"/"+row.ID, func(t *testing.T) {
			assertInt32Write(t, row)
		})
	}
	if count != 8 {
		t.Fatalf("Int32 write inventory=%d", count)
	}
}

type int32ReferenceCase struct {
	label string
	run   func(*testing.T)
}

func runInt32ReferenceCases(t *testing.T, cases []int32ReferenceCase) {
	t.Helper()
	for _, c := range cases {
		t.Run(c.label, c.run)
	}
}

func assertInt32Write(t *testing.T, row writeCase) {
	t.Helper()
	value, err := strconv.ParseInt(row.Value, 10, 32)
	if err != nil {
		t.Fatal(err)
	}
	wire, err := serialization.Marshal(int32(value))
	assertInt32Wire(t, wire, err, outcome{Accepted: row.Accepted, Output: row.Output})
}

func assertInt32Wire(t *testing.T, wire []byte, err error, want outcome) {
	t.Helper()
	switch {
	case err != nil, !want.Accepted, string(wire) != *want.Output:
		t.Fatalf("wire=%s error=%v", wire, err)
	}
}

func TestNormalizedFactsPreserveOpenOutputAndOriginalParseNames(t *testing.T) {
	fixture := pinnedProfile(t)
	var normalized struct {
		OrdinaryGoEnumDomain, NumberInput, StringInput string
		OutputSchema                                   map[string]any
		Enums                                          []struct {
			Name    string
			Members []struct{ ParseName, ExportName, Value string }
		}
	}
	loadJSON(t, "normalized.json", &normalized)
	if [3]string{normalized.OrdinaryGoEnumDomain, normalized.NumberInput, normalized.StringInput} != [3]string{"open-underlying-integer", "declared-values-only", "original-names-or-name-combinations-or-any-int32-decimal"} {
		t.Fatal("enum domains were conflated")
	}
	if !reflect.DeepEqual(normalized.OutputSchema, map[string]any{"type": "integer", "minimum": float64(math.MinInt32), "maximum": float64(math.MaxInt32)}) {
		t.Fatal("output schema must admit unknown Int32 values, not an enum constant list")
	}
	if len(normalized.Enums) != 2 {
		t.Fatal("incomplete normalized inventory")
	}
	for _, enum := range normalized.Enums {
		assertNormalizedEnumMembers(t, enum.Name, enum.Members, fixture.Members[enum.Name])
	}
}

func assertNormalizedEnumMembers(t *testing.T, name string, rows []struct{ ParseName, ExportName, Value string }, want []member) {
	t.Helper()
	var members []member
	for _, m := range rows {
		members = append(members, member{m.ParseName, m.Value})
		if m.ParseName == "Read" && m.ExportName != "reader" {
			t.Fatal("fixture must exercise a TypeScript-only rename")
		}
	}
	if !reflect.DeepEqual(members, want) {
		t.Fatalf("original names/aliases/unsigned member ordering lost for %s", name)
	}
}
