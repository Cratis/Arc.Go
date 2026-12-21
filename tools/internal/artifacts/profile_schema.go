// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package artifacts

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"slices"
)

// validateSchemaAssertion is intentionally not a schema DSL or document validator.
// Unconstrained assertions and external references cannot establish a wire shape.
func validateSchemaAssertion(raw json.RawMessage) error {
	decoder := assertionSchemaDecoder(raw)
	var schema map[string]any
	if err := decoder.Decode(&schema); err != nil {
		return fmt.Errorf("explicit object schema required: %w", err)
	}
	if len(schema) == 0 {
		return fmt.Errorf("unconstrained schema is not a wire contract")
	}
	if _, exists := schema["nullable"]; exists {
		return fmt.Errorf("nullable is not a JSON Schema 3.1 null union")
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return fmt.Errorf("trailing schema assertion")
	}
	return validateSchemaShape(schema)
}

func assertionSchemaDecoder(raw json.RawMessage) *json.Decoder {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	return decoder
}

func validateSchemaShape(schema map[string]any) error {
	if hasCompositeSchemaRoot(schema) {
		return fmt.Errorf("composite root schema assertions require the renderer validation checkpoint")
	}
	if !validSchemaTypes(schema["type"]) {
		return fmt.Errorf("schema requires explicit type or type union; composite/reference-only assertions need later schema validation, no implicit any")
	}
	if schemaContainsReference(schema) {
		return fmt.Errorf("schema references require document-local resolution in the renderer checkpoint; unresolved references are not a wire assertion")
	}
	return nil
}

func hasCompositeSchemaRoot(schema map[string]any) bool {
	for _, key := range []string{"allOf", "anyOf", "oneOf", "not", "if", "then", "else"} {
		if _, exists := schema[key]; exists {
			return true
		}
	}
	return false
}

func schemaContainsReference(value any) bool {
	switch value := value.(type) {
	case map[string]any:
		return schemaObjectContainsReference(value)
	case []any:
		return slices.ContainsFunc(value, schemaContainsReference)
	default:
		return false
	}
}

func schemaObjectContainsReference(value map[string]any) bool {
	for key, child := range value {
		if key == "$ref" || schemaContainsReference(child) {
			return true
		}
	}
	return false
}

func validSchemaTypes(value any) bool {
	if values, ok := value.([]any); ok {
		return validSchemaTypeUnion(values)
	}
	return validSchemaType(value)
}

func validSchemaType(value any) bool {
	switch value {
	case "string", "number", "integer", "boolean", "object", "array", "null":
		return true
	default:
		return false
	}
}

func validSchemaTypeUnion(values []any) bool {
	if len(values) == 0 {
		return false
	}
	seen := map[any]bool{}
	for _, value := range values {
		if !validSchemaType(value) || seen[value] {
			return false
		}
		seen[value] = true
	}
	return true
}

func schemaAcceptsNull(raw json.RawMessage) bool {
	var schema map[string]any
	if err := assertionSchemaDecoder(raw).Decode(&schema); err != nil {
		return false
	}
	if value, exists := schema["const"]; exists && value != nil {
		return false
	}
	if values, ok := schema["enum"].([]any); ok && !slices.Contains(values, nil) {
		return false
	}
	return schemaTypeIncludesNull(schema["type"])
}

func schemaTypeIncludesNull(value any) bool {
	if values, ok := value.([]any); ok {
		return slices.Contains(values, "null")
	}
	return value == "null"
}
