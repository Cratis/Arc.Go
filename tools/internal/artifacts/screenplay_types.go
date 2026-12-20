// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package artifacts

import (
	"fmt"
	"strings"
)

func (state *screenplayState) typeRef(value WireType, optional bool, depth int) (string, error) {
	if depth > 2 {
		return "", fmt.Errorf("unsupported nested wire type; Screenplay has one collection and optional suffix")
	}
	if !isScreenplayBuiltinWire(value.Contract) {
		return "", fmt.Errorf("concept, custom schema or byte codec requires a dedicated Screenplay descriptor")
	}
	name, err := state.typeRefName(value, depth)
	if err != nil {
		return "", err
	}
	optional = optional || value.Nullable || value.Kind == "optional"
	if optional && !strings.HasSuffix(name, "?") {
		name += "?"
	}
	return name, nil
}

func isScreenplayBuiltinWire(contract *WireContract) bool {
	if contract == nil {
		return true
	}
	return contract.Concept == "" && contract.Schemas == nil && !contract.ByteArray
}

func (state *screenplayState) typeRefName(value WireType, depth int) (string, error) {
	switch value.Kind {
	case "string":
		return "String", nil
	case "boolean":
		return "Bool", nil
	case "Guid":
		return "Uuid", nil
	case "Date":
		return screenplayDateName(value.Contract)
	case "number":
		return screenplayNumberName(value.Contract)
	case "model":
		return state.modelTypeName(value.Target)
	case "optional", "array":
		return state.elementTypeName(value, depth)
	default:
		return "", fmt.Errorf("unsupported wire kind %q; a dedicated Screenplay descriptor is required", value.Kind)
	}
}

func screenplayDateName(contract *WireContract) (string, error) {
	if contract == nil || contract.Declared != "time.Time" {
		return "", fmt.Errorf("date type requires the original temporal descriptor; Date and DateTime cannot be inferred from a TypeScript hint")
	}
	return "DateTime", nil
}

func screenplayNumberName(contract *WireContract) (string, error) {
	if contract == nil || contract.Scalar == nil {
		return "", fmt.Errorf("number requires Scalar.GoKind; Int and Decimal cannot be inferred from a TypeScript hint")
	}
	switch contract.Scalar.GoKind {
	case "int", "int8", "int16", "int32", "int64", "uint", "uint8", "uint16", "uint32", "uint64":
		return "Int", nil
	case "float32", "float64":
		return "Decimal", nil
	default:
		return "", fmt.Errorf("unsupported numeric Go kind %q", contract.Scalar.GoKind)
	}
}

func (state *screenplayState) modelTypeName(target string) (string, error) {
	node, exists := state.types[target]
	if !exists {
		return "", fmt.Errorf("missing model descriptor %q", target)
	}
	return node.Name.Name, nil
}

func (state *screenplayState) elementTypeName(value WireType, depth int) (string, error) {
	if value.Element == nil {
		return "", fmt.Errorf("%s requires an element descriptor", value.Kind)
	}
	name, err := state.typeRef(*value.Element, false, depth+1)
	if err != nil || value.Kind != "array" {
		return name, err
	}
	if strings.ContainsAny(name, "[]?") {
		return "", fmt.Errorf("nested collections or nullable elements have no Screenplay 4.48.1 type reference")
	}
	return name + "[]", nil
}

func screenplayName(name string, property bool) bool {
	if name == "" || !screenplayNameStart(name[0], property) {
		return false
	}
	for i := 1; i < len(name); i++ {
		if !screenplayNameStart(name[i], false) && !screenplayDigit(name[i]) {
			return false
		}
	}
	return true
}

func screenplayNameStart(c byte, property bool) bool {
	lower := c >= 'a' && c <= 'z'
	if c == '_' || lower {
		return true
	}
	upper := c >= 'A' && c <= 'Z'
	return !property && upper
}

func screenplayDigit(c byte) bool {
	return c >= '0' && c <= '9'
}
