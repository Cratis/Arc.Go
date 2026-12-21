// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package artifacts

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

const openAPIDialect = "https://json-schema.org/draft/2020-12/schema"

// openAPIGeneratedMember carries the arc-gen ownership marker. JSON has no
// comments, so the marker that Go and TypeScript files keep on their first line
// is a top-level specification extension here.
const openAPIGeneratedMember = "x-cratis-generated"

// openAPIGeneratedMarker is Header without its comment syntax.
var openAPIGeneratedMarker = strings.TrimSuffix(strings.TrimPrefix(Header, "// "), "\n")

// openAPIDocument is a copy-owned compact OpenAPI 3.1.1 document rendered from a
// finalized Graph. It never holds graph slices, caller schemas, compiler
// objects or a kin view. The zero value is invalid. arc-gen publishes it as a
// file only; it is never served over HTTP.
type openAPIDocument struct{ data []byte }

func (d openAPIDocument) bytes() []byte { return bytes.Clone(d.data) }

type openAPIObject map[string]any

type openAPIRenderer struct {
	graph      *Graph
	names      map[string]string
	framework  map[string]FrameworkContract
	components openAPIObject
}

// renderOpenAPI borrows a finalized graph for this synchronous call. Errors
// return no document, including when one later artifact is unsupported. This
// deliberately small profile refuses opaque schemas, specialized codecs,
// authorization, non-scalar or presence-preserving query arguments, framework
// routes and streams rather than guessing at their contracts.
func renderOpenAPI(graph *Graph) (openAPIDocument, error) {
	if err := admitOpenAPIGraph(graph); err != nil {
		return openAPIDocument{}, err
	}
	r := &openAPIRenderer{graph: graph, names: map[string]string{}, framework: map[string]FrameworkContract{}, components: openAPIObject{}}
	nodes := slices.Clone(graph.Types)
	slices.SortFunc(nodes, func(a, b TypeDescriptor) int { return strings.Compare(a.Key, b.Key) })
	if err := r.indexModels(nodes); err != nil {
		return openAPIDocument{}, err
	}
	if err := r.indexFramework(); err != nil {
		return openAPIDocument{}, err
	}
	if err := r.renderSchemas(nodes); err != nil {
		return openAPIDocument{}, err
	}
	return r.renderDocument()
}

func (r *openAPIRenderer) indexModels(nodes []TypeDescriptor) error {
	identities := map[string]bool{}
	for _, node := range nodes {
		if err := r.indexModel(node, identities); err != nil {
			return err
		}
	}
	return nil
}

func (r *openAPIRenderer) indexModel(node TypeDescriptor, identities map[string]bool) error {
	identity := node.Name.Identity()
	invalid := node.Key == "" || node.Name.Name == "" || r.names[node.Key] != "" || identities[identity]
	if invalid {
		return fmt.Errorf("openapi: duplicate or empty type identity %q (%s)", identity, node.Key)
	}
	identities[identity] = true
	r.names[node.Key] = "Model." + openAPIName(identity)
	return nil
}

func (r *openAPIRenderer) indexFramework() error {
	for _, contract := range r.graph.Framework {
		if _, exists := r.framework[contract.Key]; exists || contract.Key == "" {
			return fmt.Errorf("openapi: duplicate or empty framework identity %q", contract.Key)
		}
		r.framework[contract.Key] = contract
	}
	return nil
}

func (r *openAPIRenderer) renderSchemas(nodes []TypeDescriptor) error {
	for _, node := range nodes {
		if err := r.renderModelSchemas(node); err != nil {
			return err
		}
	}
	return r.renderFrameworkSchemas()
}

func (r *openAPIRenderer) renderModelSchemas(node TypeDescriptor) error {
	for _, direction := range []string{"Input", "Output"} {
		schema, err := r.model(node, direction)
		if err != nil {
			return fmt.Errorf("openapi: %s.%s: %w", node.Key, direction, err)
		}
		r.components[r.names[node.Key]+"."+direction] = schema
	}
	return nil
}

func (r *openAPIRenderer) renderFrameworkSchemas() error {
	for _, key := range []string{"Cratis.ValidationResult", "Cratis.PagingInfo"} {
		if err := r.renderFrameworkSchema(key); err != nil {
			return err
		}
	}
	return nil
}

func (r *openAPIRenderer) renderFrameworkSchema(key string) error {
	contract, exists := r.framework[key]
	if !exists {
		return fmt.Errorf("openapi: missing framework contract %s", key)
	}
	schema, err := r.fields(contract.Fields, "Output", true)
	if err != nil {
		return fmt.Errorf("openapi: %s: %w", key, err)
	}
	r.components[key] = schema
	return nil
}

func (r *openAPIRenderer) renderDocument() (openAPIDocument, error) {
	paths, err := r.paths()
	if err != nil {
		return openAPIDocument{}, err
	}
	servers, err := renderOpenAPIServers(r.graph)
	if err != nil {
		return openAPIDocument{}, err
	}
	document := openAPIObject{
		"openapi": "3.1.1", "jsonSchemaDialect": openAPIDialect,
		"info":    openAPIObject{"title": r.graph.Profile.OpenAPI.Title, "version": r.graph.Profile.OpenAPI.Version},
		"servers": servers, "paths": paths, "components": openAPIObject{"schemas": r.components},
		openAPIGeneratedMember: openAPIGeneratedMarker,
		"x-cratis-profile":     openAPIObject{"provenance": "application-profile-assertion", "coverage": "application-operations", "securityVerified": false, "schemaVerified": false, "query": "Cratis-aware consumer required"},
	}
	data, err := json.Marshal(document)
	if err != nil {
		return openAPIDocument{}, fmt.Errorf("openapi: encode: %w", err)
	}
	return openAPIDocument{data: data}, nil
}

func renderOpenAPIServers(graph *Graph) ([]openAPIObject, error) {
	servers := make([]openAPIObject, len(graph.Profile.OpenAPI.Servers))
	for i, server := range graph.Profile.OpenAPI.Servers {
		// This checkpoint admits only the source-backed relative deployment root.
		// General URI admission belongs to the reviewed validator integration.
		if server != "/" {
			return nil, fmt.Errorf("openapi: server URL outside checkpoint profile: %q", server)
		}
		servers[i] = openAPIObject{"url": server}
	}
	if len(servers) == 0 {
		servers = []openAPIObject{{"url": "/"}}
	}
	return servers, nil
}

// Encode every non-ASCII component byte and underscore to keep names injective.
func openAPIName(identity string) string {
	var name strings.Builder
	for i := 0; i < len(identity); i++ {
		c := identity[i]
		if isUnescapedOpenAPINameByte(c) {
			name.WriteByte(c)
		} else {
			fmt.Fprintf(&name, "_%02X", c)
		}
	}
	return name.String()
}

func isUnescapedOpenAPINameByte(c byte) bool {
	return isASCIILetter(c) || c >= '0' && c <= '9' || c == '.' || c == '-'
}

func isASCIILetter(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

func openAPIRef(name string) openAPIObject {
	return openAPIObject{"$ref": "#/components/schemas/" + name}
}

func openAPINull(schema openAPIObject, nullable bool) openAPIObject {
	if nullable {
		return openAPIObject{"anyOf": []any{schema, openAPIObject{"type": "null"}}}
	}
	return schema
}
