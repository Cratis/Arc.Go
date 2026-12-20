// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package artifacts

import (
	"encoding/json"
	"fmt"
	"math/big"
	"slices"
	"strings"
)

func (r *openAPIRenderer) model(node TypeDescriptor, direction string) (openAPIObject, error) {
	if !isOpenAPIBuiltinModel(node) {
		return nil, fmt.Errorf("opaque and derived models are outside checkpoint profile")
	}
	switch node.Kind {
	case "model":
		return r.fields(node.Fields, direction, false)
	case "enum":
		return openAPIEnum(node)
	default:
		return nil, fmt.Errorf("unsupported model kind %q", node.Kind)
	}
}

func isOpenAPIBuiltinModel(node TypeDescriptor) bool {
	builtin := node.Schemas == nil && node.Import == nil
	underived := node.Discriminator == nil && node.Base == "" && node.Interface == "" && node.DerivedID == "" && len(node.Derivatives) == 0
	return builtin && underived
}

func openAPIEnum(node TypeDescriptor) (openAPIObject, error) {
	if node.EnumDomain == "int32-parser" {
		return nil, fmt.Errorf("Int32 enum parser input semantics are outside checkpoint profile; OpenAPI publication is not supported")
	}
	openDomain := node.EnumDomain == "open-underlying-integer" && len(node.Members) > 0
	integer := node.Scalar != nil && node.Scalar.Representation == "integer"
	if !openDomain || !integer {
		return nil, fmt.Errorf("enum requires its open integer domain and declared members")
	}
	schema, err := openAPIScalar(node.Scalar)
	if err != nil {
		return nil, err
	}
	values, err := openAPIEnumMembers(node)
	if err != nil {
		return nil, err
	}
	schema["x-cratis-enum"] = openAPIObject{"members": values, "flags": node.Flags, "domain": node.EnumDomain}
	return schema, nil
}

func openAPIEnumMembers(node TypeDescriptor) ([]openAPIObject, error) {
	members := slices.Clone(node.Members)
	slices.SortFunc(members, func(a, b EnumMember) int { return strings.Compare(a.Name, b.Name) })
	values := make([]openAPIObject, len(members))
	minimum, _ := new(big.Int).SetString(node.Scalar.Minimum, 10)
	maximum, _ := new(big.Int).SetString(node.Scalar.Maximum, 10)
	for i, member := range members {
		duplicate := i > 0 && member.Name == members[i-1].Name
		if member.Name == "" || duplicate {
			return nil, fmt.Errorf("duplicate or empty enum member %q", member.Name)
		}
		value, err := openAPIInteger(member.Value)
		if err != nil {
			return nil, err
		}
		integer, _ := new(big.Int).SetString(member.Value, 10)
		if integer.Cmp(minimum) < 0 || integer.Cmp(maximum) > 0 {
			return nil, fmt.Errorf("enum member %s outside scalar domain", member.Name)
		}
		values[i] = openAPIObject{"name": member.Name, "value": value}
	}
	return values, nil
}

func openAPIInteger(value string) (json.Number, error) {
	integer, ok := new(big.Int).SetString(value, 10)
	if !ok || integer.String() != value {
		return "", fmt.Errorf("invalid canonical integer token %q", value)
	}
	return json.Number(value), nil
}

func openAPIScalar(scalar *ScalarContract) (openAPIObject, error) {
	if scalar == nil || !isOpenAPIBuiltinScalar(scalar) {
		return nil, fmt.Errorf("missing scalar or unsupported format/special-value codec")
	}
	switch scalar.Representation {
	case "string", "boolean":
		return openAPINonnumericScalar(scalar)
	case "integer":
		return openAPIIntegerScalar(scalar)
	default:
		return nil, fmt.Errorf("unsupported scalar representation %q", scalar.Representation)
	}
}

func isOpenAPIBuiltinScalar(scalar *ScalarContract) bool {
	return scalar.Format == "" && len(scalar.SpecialValues) == 0
}

func openAPINonnumericScalar(scalar *ScalarContract) (openAPIObject, error) {
	hasBounds := scalar.Minimum != "" || scalar.Maximum != ""
	hasWidth := scalar.Bits != 0 || scalar.Unsigned
	if hasBounds || hasWidth {
		return nil, fmt.Errorf("nonnumeric scalar has numeric constraints")
	}
	return openAPIObject{"type": scalar.Representation}, nil
}

func openAPIIntegerScalar(scalar *ScalarContract) (openAPIObject, error) {
	switch scalar.Bits {
	case 8, 16, 32, 64:
	default:
		return nil, fmt.Errorf("unsupported integer width %d", scalar.Bits)
	}
	minimum, err := openAPIInteger(scalar.Minimum)
	if err != nil {
		return nil, err
	}
	maximum, err := openAPIInteger(scalar.Maximum)
	if err != nil {
		return nil, err
	}
	lower, upper := openAPIIntegerBounds(scalar)
	if scalar.Minimum != lower.String() || scalar.Maximum != upper.String() {
		return nil, fmt.Errorf("integer bounds disagree with width/signedness")
	}
	return openAPIObject{"type": "integer", "minimum": minimum, "maximum": maximum}, nil
}

func openAPIIntegerBounds(scalar *ScalarContract) (*big.Int, *big.Int) {
	bits := scalar.Bits
	if !scalar.Unsigned {
		bits--
	}
	upper := new(big.Int).Lsh(big.NewInt(1), uint(bits))
	lower := new(big.Int)
	if !scalar.Unsigned {
		lower.Neg(upper)
	}
	return lower, upper.Sub(upper, big.NewInt(1))
}

func (r *openAPIRenderer) wire(wire WireType, direction string, nullable bool, framework bool, depth int) (openAPIObject, error) {
	w := openAPIWireRenderer{renderer: r, direction: direction, framework: framework, depth: depth}
	return w.render(wire, nullable)
}

func (r *openAPIRenderer) fields(fields []FieldDescriptor, direction string, framework bool) (openAPIObject, error) {
	ordered := slices.Clone(fields)
	slices.SortFunc(ordered, func(a, b FieldDescriptor) int { return strings.Compare(a.Name, b.Name) })
	properties := openAPIObject{}
	required := []string{}
	w := openAPIWireRenderer{renderer: r, direction: direction, framework: framework}
	for _, field := range ordered {
		schema, mandatory, err := w.field(field, properties)
		if err != nil {
			return nil, err
		}
		properties[field.Name] = schema
		if mandatory {
			required = append(required, field.Name)
		}
	}
	schema := openAPIObject{"type": "object", "properties": properties}
	if direction == "Output" {
		// The admitted builtin codec emits exactly the selected model fields;
		// opaque codecs and extension-producing derived models were refused.
		schema["additionalProperties"] = false
	}
	if len(required) > 0 {
		schema["required"] = required
	}
	return schema, nil
}

func (w openAPIWireRenderer) field(field FieldDescriptor, properties openAPIObject) (openAPIObject, bool, error) {
	uniqueName := field.Name != "" && properties[field.Name] == nil
	if !uniqueName || !isOpenAPIJSONField(field) {
		return nil, false, fmt.Errorf("field %q requires unique JSON name and directional presence, without query binding", field.Name)
	}
	nullable, mandatory := field.Presence.OutputNull, field.Presence.OutputRequired
	if w.direction == "Input" {
		nullable, mandatory = field.Presence.InputNull, field.Presence.InputRequired
	}
	schema, err := w.render(field.Type, nullable)
	if err != nil {
		return nil, false, fmt.Errorf("field %s: %w", field.Name, err)
	}
	if len(field.Rules) > 0 {
		return nil, false, fmt.Errorf("field %s: validation rules need a witnessed metadata projection", field.Name)
	}
	return schema, mandatory, nil
}

func isOpenAPIJSONField(field FieldDescriptor) bool {
	return field.Presence != nil && field.Binding == nil && !field.HasDefault && !field.Required
}
