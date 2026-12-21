// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package artifacts

import "fmt"

type openAPIWireRenderer struct {
	renderer  *openAPIRenderer
	direction string
	framework bool
	depth     int
}

func (w openAPIWireRenderer) render(wire WireType, nullable bool) (openAPIObject, error) {
	if err := w.validate(wire.Contract); err != nil {
		return nil, err
	}
	schema, err := w.renderKind(wire)
	if err != nil {
		return nil, err
	}
	if wire.Contract != nil && wire.Contract.Concept != "" {
		schema["x-cratis-concept"] = wire.Contract.Concept
	}
	return openAPINull(schema, nullable), nil
}

func (w openAPIWireRenderer) validate(contract *WireContract) error {
	if w.depth > 128 {
		return fmt.Errorf("wire nesting exceeds checkpoint budget")
	}
	if contract == nil && !w.framework {
		return fmt.Errorf("missing directional wire contract")
	}
	if contract != nil && !isOpenAPIBuiltinWire(contract) {
		return fmt.Errorf("declared codecs and byte-array binding are outside checkpoint profile")
	}
	return nil
}

func isOpenAPIBuiltinWire(contract *WireContract) bool {
	length := contract.ArrayInputLength
	return contract.Schemas == nil && !contract.ByteArray && (length == "" || length == "exact")
}

func (w openAPIWireRenderer) renderKind(wire WireType) (openAPIObject, error) {
	switch wire.Kind {
	case "model", "enum":
		return w.modelRef(wire.Target)
	case "string", "boolean", "number":
		return openAPIWireScalar(wire)
	case "array", "record", "optional":
		return w.container(wire)
	case "framework", "validationMessageArgument", "Guid":
		return w.frameworkKind(wire)
	default:
		return nil, fmt.Errorf("unsupported wire kind %q", wire.Kind)
	}
}

func (w openAPIWireRenderer) modelRef(target string) (openAPIObject, error) {
	name := w.renderer.names[target]
	if name == "" {
		return nil, fmt.Errorf("unresolved type %q", target)
	}
	return openAPIRef(name + "." + w.direction), nil
}

func (w openAPIWireRenderer) frameworkKind(wire WireType) (openAPIObject, error) {
	switch wire.Kind {
	case "framework":
		return w.frameworkRef(wire.Target)
	case "validationMessageArgument":
		if !w.frameworkOutput() {
			return nil, fmt.Errorf("validation message arguments are framework outputs only")
		}
		return openAPIObject{"type": []string{"string", "number", "boolean"}}, nil
	default: // Guid
		// Framework correlation IDs are canonical UUIDs; application UUID codec
		// input spellings require their own witness and are not admitted here.
		if !w.framework {
			return nil, fmt.Errorf("application UUID codec requires a separate witnessed profile")
		}
		return openAPIObject{"type": "string", "format": "uuid"}, nil
	}
}

func (w openAPIWireRenderer) frameworkOutput() bool {
	return w.framework && w.direction == "Output"
}

func (w openAPIWireRenderer) frameworkRef(target string) (openAPIObject, error) {
	knownRef := target == "Cratis.ValidationResult" || target == "Cratis.PagingInfo"
	if !w.frameworkOutput() || !knownRef {
		return nil, fmt.Errorf("unsupported framework reference %q", target)
	}
	return openAPIRef(target), nil
}

func openAPIWireScalar(wire WireType) (openAPIObject, error) {
	if wire.Contract == nil {
		if wire.Kind == "number" {
			return nil, fmt.Errorf("framework number requires exact scalar contract")
		}
		return openAPIObject{"type": wire.Kind}, nil
	}
	scalar := wire.Contract.Scalar
	schema, err := openAPIScalar(scalar)
	if err != nil {
		return nil, err
	}
	kind := scalar.Representation
	if kind == "integer" {
		kind = "number"
	}
	if wire.Kind != kind {
		return nil, fmt.Errorf("wire kind disagrees with scalar representation")
	}
	return schema, nil
}

func (w openAPIWireRenderer) container(wire WireType) (openAPIObject, error) {
	if wire.Element == nil {
		return nil, fmt.Errorf("%s has no element contract", wire.Kind)
	}
	w.depth++
	element, err := w.render(*wire.Element, w.elementNullable(wire))
	if err != nil {
		return nil, err
	}
	switch wire.Kind {
	case "array":
		return openAPIArray(wire.Contract, element)
	case "record":
		return openAPIObject{"type": "object", "additionalProperties": element}, nil
	default: // optional
		return element, nil
	}
}

func (w openAPIWireRenderer) elementNullable(wire WireType) bool {
	if wire.Kind == "optional" {
		// Property-level omission/null facts override the optional value's
		// nullability, just as they override pointer/ref nullability.
		return false
	}
	element := wire.Element
	if element.Contract == nil {
		return element.Nullable
	}
	if w.direction == "Input" {
		return element.Contract.InputNull
	}
	return element.Contract.OutputNull
}

func openAPIArray(contract *WireContract, element openAPIObject) (openAPIObject, error) {
	schema := openAPIObject{"type": "array", "items": element}
	if contract == nil || contract.FixedLength == nil {
		return schema, nil
	}
	length := *contract.FixedLength
	if length < 0 {
		return nil, fmt.Errorf("negative fixed array length")
	}
	schema["minItems"], schema["maxItems"] = length, length
	return schema, nil
}
