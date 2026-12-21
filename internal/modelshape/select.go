// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package modelshape

import (
	"cmp"
	"fmt"
	"reflect"
	"strings"
)

// WireField is a compiler-independent field-selection result. T is the adapter's
// exact type identity; declaration order, wire names and promotion are shared.
type WireField[T comparable] struct {
	Index                       []int
	Name                        string
	Type                        T
	Tag                         reflect.StructTag
	Tagged, OmitEmpty, OmitZero bool
}

// Member supplies metadata only, never a runtime value or a method invocation.
type Member[T comparable] struct {
	Name                string
	Type                T
	Tag                 reflect.StructTag
	Exported, Anonymous bool
}

// Shape adapts reflection or go/types to the same visibility/dominance kernel.
// Members returns false for nonstructs. Dereference removes at most one pointer.
type Shape[T comparable] struct {
	Members     func(T) ([]Member[T], bool)
	Dereference func(T) T
}

// Select applies Arc wire-field rules without implementing a second selection
// algorithm in the compiler. Returned indices and member slices are owned.
func Select[T comparable](t T, shape Shape[T]) ([]WireField[T], error) {
	if _, ok := shape.Members(t); !ok {
		return nil, fmt.Errorf("expected struct type")
	}
	collector := fieldCollector[T]{shape: shape, ancestors: map[T]bool{}}
	if err := collector.collect(t, nil); err != nil {
		return nil, err
	}
	return selectDominantFields(collector.candidates)
}

type fieldCollector[T comparable] struct {
	shape      Shape[T]
	ancestors  map[T]bool
	candidates []WireField[T]
}

func (c *fieldCollector[T]) collect(t T, prefix []int) error {
	if c.ancestors[t] {
		return nil
	}
	if len(prefix) >= MaxDepth {
		return fmt.Errorf("model field depth exceeds %d", MaxDepth)
	}
	c.ancestors[t] = true
	defer delete(c.ancestors, t)
	members, _ := c.shape.Members(t)
	for i, member := range members {
		field, ok, err := c.collectMember(member, prefix, i)
		if err != nil {
			return err
		}
		if ok {
			c.candidates = append(c.candidates, field)
		}
	}
	return nil
}

func (c *fieldCollector[T]) collectMember(member Member[T], prefix []int, i int) (WireField[T], bool, error) {
	base := c.shape.Dereference(member.Type)
	_, structBase := c.shape.Members(base)
	embedded := member.Anonymous && structBase
	if !member.Exported && !embedded {
		return WireField[T]{}, false, nil
	}
	tag := strings.Split(member.Tag.Get("json"), ",")
	if tag[0] == "-" {
		return WireField[T]{}, false, nil
	}
	index := append(append([]int(nil), prefix...), i)
	if embedded && tag[0] == "" {
		return WireField[T]{}, false, c.collect(base, index)
	}
	field, err := wireField(member, index, tag)
	return field, err == nil, err
}

func wireField[T comparable](member Member[T], index []int, tag []string) (WireField[T], error) {
	name := tag[0]
	if name == "" {
		name = CamelCase(member.Name)
	}
	field := WireField[T]{Index: index, Name: name, Type: member.Type, Tag: member.Tag, Tagged: tag[0] != ""}
	for _, option := range tag[1:] {
		switch option {
		case "omitempty":
			field.OmitEmpty = true
		case "omitzero":
			field.OmitZero = true
		case "":
		default:
			return WireField[T]{}, fmt.Errorf("unsupported JSON option %q", option)
		}
	}
	return field, nil
}

func selectDominantFields[T comparable](candidates []WireField[T]) ([]WireField[T], error) {
	var result []WireField[T]
	seen := map[string]bool{}
	for _, candidate := range candidates {
		if seen[candidate.Name] {
			continue
		}
		seen[candidate.Name] = true
		field, ok, err := dominantField(candidate, candidates)
		if err != nil {
			return nil, err
		}
		if ok {
			result = append(result, field)
		}
	}
	return result, nil
}

func dominantField[T comparable](candidate WireField[T], candidates []WireField[T]) (WireField[T], bool, error) {
	best, count := highestRank(candidate, candidates)
	if count <= 1 {
		return best, true, nil
	}
	if len(best.Index) == 1 {
		return WireField[T]{}, false, fmt.Errorf("ambiguous JSON members %q and %q", best.Name, best.Name)
	}
	return WireField[T]{}, false, nil
}

func highestRank[T comparable](best WireField[T], candidates []WireField[T]) (WireField[T], int) {
	count := 0
	for _, other := range candidates {
		if other.Name != best.Name {
			continue
		}
		switch compareFieldRank(other, best) {
		case 1:
			best, count = other, 1
		case 0:
			count++
		}
	}
	return best, count
}

func compareFieldRank[T comparable](a, b WireField[T]) int {
	if byDepth := cmp.Compare(len(b.Index), len(a.Index)); byDepth != 0 {
		return byDepth
	}
	if a.Tagged == b.Tagged {
		return 0
	}
	if a.Tagged {
		return 1
	}
	return -1
}
