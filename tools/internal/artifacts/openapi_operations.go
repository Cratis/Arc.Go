// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package artifacts

import (
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/cratis/arc.go/metadata"
)

func (r *openAPIRenderer) paths() (openAPIObject, error) {
	inventory, err := r.operationInventory()
	if err != nil {
		return nil, err
	}
	endpoints := slices.Clone(r.graph.Endpoints)
	slices.SortFunc(endpoints, func(a, b metadata.Endpoint) int { return strings.Compare(fmt.Sprint(a), fmt.Sprint(b)) })
	paths := openAPIObject{}
	operationIDs := map[string]bool{}
	for _, endpoint := range endpoints {
		if err := r.addEndpoint(paths, operationIDs, endpoint, inventory); err != nil {
			return nil, err
		}
	}
	return paths, nil
}

func (r *openAPIRenderer) addEndpoint(paths openAPIObject, operationIDs map[string]bool, endpoint metadata.Endpoint, inventory openAPIOperationInventory) error {
	operation, err := r.operation(endpoint, inventory)
	if err != nil {
		return fmt.Errorf("openapi: %s %s: %w", endpoint.Method, endpoint.Path, err)
	}
	id := operation["operationId"].(string)
	if operationIDs[id] {
		return fmt.Errorf("openapi: duplicate operation ID %s", id)
	}
	operationIDs[id] = true
	item := openAPIPathItem(paths, endpoint.Path)
	writeOpenAPIMethod(item, endpoint.Method, operation)
	if endpoint.Method != "GET" {
		return nil
	}
	head := endpoint
	head.Method = "HEAD"
	operation, err = r.operation(head, inventory)
	if err != nil {
		return err
	}
	item["head"] = operation
	return nil
}

func openAPIPathItem(paths openAPIObject, path string) openAPIObject {
	item, exists := paths[path].(openAPIObject)
	if !exists {
		item = openAPIObject{}
		paths[path] = item
	}
	return item
}

func writeOpenAPIMethod(item openAPIObject, method string, operation openAPIObject) {
	if method == "QUERY" {
		// QUERY is not a native OpenAPI 3.1 method. Keep the actual operation
		// at its original extension pointer; never substitute GET or POST.
		item["x-cratis-query"] = openAPIObject{"method": "QUERY", "operation": operation}
		return
	}
	item[strings.ToLower(method)] = operation
}

type openAPIOperation struct {
	input     *WireType
	payload   *WireType
	shape     openAPIQueryShape
	category  string
	framework string
	summary   string
}

func (inventory openAPIOperationInventory) resolve(endpoint metadata.Endpoint) (openAPIOperation, error) {
	if endpoint.Method == "POST" {
		return inventory.commandOperation(endpoint)
	}
	entry, exists := inventory.queries[endpoint.Identity]
	if !exists || !isOpenAPIQueryEndpoint(endpoint) {
		return openAPIOperation{}, fmt.Errorf("unsupported or unresolved query endpoint")
	}
	return openAPIOperation{
		category: "Query", framework: "Cratis.QueryResult", payload: &entry.query.Result,
		summary: entry.query.Declaration.DocumentationSummary, shape: entry.shape,
	}, nil
}

func isOpenAPIQueryEndpoint(endpoint metadata.Endpoint) bool {
	if endpoint.ValidateOnly {
		return false
	}
	switch endpoint.Method {
	case "GET", "HEAD", "QUERY":
		return true
	default:
		return false
	}
}

func (inventory openAPIOperationInventory) commandOperation(endpoint metadata.Endpoint) (openAPIOperation, error) {
	command, exists := inventory.commands[endpoint.Identity]
	if !exists {
		return openAPIOperation{}, fmt.Errorf("unresolved command")
	}
	spec := openAPIOperation{
		category: "Execute", framework: "Cratis.CommandResult", input: command.Input,
		payload: command.Response, summary: command.Declaration.DocumentationSummary,
	}
	if endpoint.ValidateOnly {
		spec.category, spec.framework, spec.payload = "Validate", "Cratis.CommandValidationResult", nil
	}
	return spec, nil
}

func (r *openAPIRenderer) operation(endpoint metadata.Endpoint, inventory openAPIOperationInventory) (openAPIObject, error) {
	spec, err := inventory.resolve(endpoint)
	if err != nil {
		return nil, err
	}
	name := "Operation." + openAPIName(endpoint.Identity) + "." + spec.category
	if err := r.addOperationComponent(name, spec); err != nil {
		return nil, err
	}
	operation := openAPIObject{
		"operationId": spec.category + "." + endpoint.Identity + "." + endpoint.Method,
		"security":    []any{},
		"responses":   r.responses(endpoint, openAPIRef(name)),
		"parameters":  []any{openAPIObject{"name": r.graph.Assertions.Server.HTTP.CorrelationHeader, "in": "header", "required": false, "description": "A valid UUID is reused; other text is replaced with a generated UUID.", "schema": openAPIObject{"type": "string"}}},
	}
	if spec.summary != "" {
		operation["summary"] = spec.summary
	}
	writeOpenAPIQueryRequest(operation, endpoint.Method, spec.shape)
	if err := r.writeOpenAPICommandRequest(operation, spec.input); err != nil {
		return nil, err
	}
	return operation, nil
}

func (r *openAPIRenderer) addOperationComponent(name string, spec openAPIOperation) error {
	schema, err := r.operationSchema(spec)
	if err != nil {
		return err
	}
	if previous, exists := r.components[name]; exists && !reflect.DeepEqual(previous, schema) {
		return fmt.Errorf("operation component collision %s", name)
	}
	r.components[name] = schema
	return nil
}

func (r *openAPIRenderer) operationSchema(spec openAPIOperation) (openAPIObject, error) {
	contract, exists := r.framework[spec.framework]
	if !exists {
		return nil, fmt.Errorf("missing framework contract %s", spec.framework)
	}
	schema, err := r.fields(contract.Fields, "Output", true)
	if err != nil || spec.payload == nil {
		return schema, err
	}
	if contract.Payload == "" {
		return nil, fmt.Errorf("missing framework payload contract")
	}
	value, err := r.wire(*spec.payload, "Output", false, false, 0)
	if err != nil {
		return nil, err
	}
	schema["properties"].(openAPIObject)[contract.Payload] = value
	if spec.category == "Execute" {
		// Command response is omitted on failure, including a nonnull payload.
		schema["if"] = openAPIObject{"properties": openAPIObject{"isSuccess": openAPIObject{"const": false}}, "required": []string{"isSuccess"}}
		schema["then"] = openAPIObject{"not": openAPIObject{"required": []string{contract.Payload}}}
	}
	return schema, nil
}

func writeOpenAPIQueryRequest(operation openAPIObject, method string, shape openAPIQueryShape) {
	switch method {
	case "GET", "HEAD":
		parameters := operation["parameters"].([]any)
		for _, argument := range shape.arguments {
			parameters = append(parameters, argument.get)
		}
		operation["parameters"] = append(parameters, openAPIQueryGETParameters(shape)...)
	case "QUERY":
		operation["requestBody"] = openAPIRequiredJSON(openAPIQueryRequest(shape))
		operation["description"] = "HTTP QUERY with the built-in JSON request reader. OpenAPI 3.1 consumers must explicitly understand x-cratis-query to invoke this operation; it is not a GET or POST alias."
	}
}

func (r *openAPIRenderer) writeOpenAPICommandRequest(operation openAPIObject, input *WireType) error {
	if input == nil {
		return nil
	}
	body, err := r.wire(*input, "Input", false, false, 0)
	if err != nil {
		return err
	}
	operation["requestBody"] = openAPIRequiredJSON(body)
	operation["parameters"] = append(operation["parameters"].([]any), openAPIObject{"name": "X-Allowed-Severity", "in": "header", "schema": openAPIObject{"type": "string"}, "description": "Controls the request validation severity floor; malformed values use the configured default."})
	return nil
}

func openAPIRequiredJSON(schema openAPIObject) openAPIObject {
	return openAPIObject{"required": true, "content": openAPIObject{"application/json": openAPIObject{"schema": schema}}}
}

func (r *openAPIRenderer) responses(endpoint metadata.Endpoint, schema openAPIObject) openAPIObject {
	responses := openAPIObject{}
	descriptions := map[string]string{"200": "Success", "400": "Invalid request or validation failure", "403": "Pipeline authorization denied", "413": "Request exceeds the configured size limit", "500": "Internal error; emergency publication failures may have an empty body", "503": "Application is not admitting requests; empty body"}
	if endpoint.Method == "POST" || endpoint.Method == "QUERY" {
		descriptions["415"] = "Unsupported request representation"
	}
	for status, description := range descriptions {
		responses[status] = r.response(endpoint.Method, status, description, schema)
	}
	return responses
}

func (r *openAPIRenderer) response(method, status, description string, schema openAPIObject) openAPIObject {
	headers := openAPIObject{r.graph.Assertions.Server.HTTP.CorrelationHeader: openAPIObject{"schema": openAPIObject{"type": "string", "format": "uuid"}}}
	response := openAPIObject{"description": description, "headers": headers}
	if method == "QUERY" && status != "503" {
		headers["Cache-Control"] = openAPIObject{"schema": openAPIObject{"type": "string", "const": "no-store"}}
	}
	if status != "503" && method != "HEAD" {
		response["content"] = openAPIObject{"application/json": openAPIObject{"schema": schema}}
	}
	if status == "500" || status == "503" {
		response["x-cratis-empty-body-possible"] = true
	}
	return response
}
