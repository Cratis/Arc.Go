// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package artifacts

import (
	"fmt"
	"strconv"
)

// validateTypeScriptContract admits a selected closure of the shared normalized
// graph. It neither erases API nodes nor repeats type/field/route discovery.
func (w *wireAnalyzer) validateTypeScriptContract() error {
	walk := typeScriptContractWalk{nodes: w.nodes, reached: map[string]bool{}}
	for _, wire := range w.tsRoots {
		if err := walk.visit(wire); err != nil {
			return err
		}
	}
	var nodes []TypeDescriptor
	for i := range w.graph.Types {
		included := walk.reached[w.graph.Types[i].Key]
		w.graph.Types[i].TSIncluded = &included
		if included {
			nodes = append(nodes, w.graph.Types[i])
		}
	}
	return rejectConstructorCycles(nodes)
}

type typeScriptContractWalk struct {
	nodes   map[string]*TypeDescriptor
	reached map[string]bool
}

func (walk typeScriptContractWalk) visit(wire WireType) error {
	if err := validateTypeScriptWireType(wire); err != nil {
		return err
	}
	if wire.Element != nil {
		if err := walk.visit(*wire.Element); err != nil {
			return err
		}
	}
	if wire.Target == "" || walk.reached[wire.Target] {
		return nil
	}
	node := walk.nodes[wire.Target]
	if node == nil {
		return fmt.Errorf("unknown TypeScript wire target %s", wire.Target)
	}
	walk.reached[wire.Target] = true
	return walk.visitNode(node)
}

func (walk typeScriptContractWalk) visitNode(node *TypeDescriptor) error {
	if err := validateTypeScriptEnum(node); err != nil {
		return err
	}
	if node.Base != "" {
		if err := walk.visit(WireType{Kind: "model", Target: node.Base}); err != nil {
			return err
		}
	}
	return walk.visitFields(node.Fields)
}

func (walk typeScriptContractWalk) visitFields(fields []FieldDescriptor) error {
	for _, field := range fields {
		switch field.Name {
		case "constructor", "__proto__", "prototype":
			return fmt.Errorf("reserved frontend wire field %q", field.Name)
		}
		if err := walk.visit(field.Type); err != nil {
			return err
		}
	}
	return nil
}

func validateTypeScriptWireType(wire WireType) error {
	switch wire.Kind {
	case "array":
		if wire.Contract != nil && wire.Contract.ByteArray {
			return fmt.Errorf("binary arrays require an explicit wire contract (not inferred UUID)")
		}
	case "optional":
		return fmt.Errorf("wire type %s: serialization.Optional requires a presence-compatible surface; strict C# proxy mode does not erase explicit null", wire.Contract.Declared)
	case "declared":
		return fmt.Errorf("wire type %s: schema assertions do not establish TypeScript hydration capability", wire.Target)
	case "record":
		if !canHydrateTypeScriptRecordElement(wire.Element) {
			return fmt.Errorf("rich dictionary values cannot hydrate through Object metadata; an explicit codec/mapping is required")
		}
	}
	return nil
}

func canHydrateTypeScriptRecordElement(element *WireType) bool {
	if element == nil {
		return false
	}
	switch element.Kind {
	case "string", "number", "boolean", "enum":
		return true
	default:
		return false
	}
}

func validateTypeScriptEnum(node *TypeDescriptor) error {
	if node.Kind != "enum" {
		return nil
	}
	for _, member := range node.Members {
		value, err := strconv.ParseInt(member.Value, 10, 64)
		if err != nil || !isSafeTypeScriptEnumValue(value, node.Flags) {
			return fmt.Errorf("enum value %s exceeds safe number/bitwise limits", member.Name)
		}
	}
	return nil
}

func isSafeTypeScriptEnumValue(value int64, flags bool) bool {
	if flags {
		return value >= -2147483648 && value <= 2147483647
	}
	return value >= -9007199254740991 && value <= 9007199254740991
}
