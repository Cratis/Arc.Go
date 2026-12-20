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

type openAPIOperationInventory struct {
	commands map[string]CommandDescriptor
	queries  map[string]openAPIQueryOperation
}

type openAPIQueryOperation struct {
	query QueryDescriptor
	shape openAPIQueryShape
}

func (r *openAPIRenderer) operationInventory() (openAPIOperationInventory, error) {
	catalogCommands := map[string]metadata.Command{}
	catalogQueries := map[string]metadata.Query{}
	for _, declaration := range r.graph.Catalog.Commands {
		catalogCommands[declaration.Type.Identity()] = declaration
	}
	for _, declaration := range r.graph.Catalog.Queries {
		catalogQueries[declaration.Identity()] = declaration
	}
	commandRules := openAPIInventoryRules[CommandDescriptor, metadata.Command, CommandDescriptor]{
		kind: "command",
		declaration: func(command CommandDescriptor) (string, metadata.Command) {
			return command.Declaration.Type.Identity(), command.Declaration
		},
		admit: func(command CommandDescriptor, identity string) (CommandDescriptor, error) {
			return command, admitOpenAPICommand(command, identity)
		},
	}
	commands, err := commandRules.match(r.graph.Commands, catalogCommands)
	if err != nil {
		return openAPIOperationInventory{}, err
	}
	queryRules := openAPIInventoryRules[QueryDescriptor, metadata.Query, openAPIQueryOperation]{
		kind: "query",
		declaration: func(query QueryDescriptor) (string, metadata.Query) {
			return query.Declaration.Identity(), query.Declaration
		},
		admit: r.openAPIQueryEntry,
	}
	queries, err := queryRules.match(r.graph.Queries, catalogQueries)
	if err != nil {
		return openAPIOperationInventory{}, err
	}
	if len(commands) != len(catalogCommands) || len(queries) != len(catalogQueries) {
		return openAPIOperationInventory{}, fmt.Errorf("openapi: descriptor and catalog inventories differ")
	}
	return openAPIOperationInventory{commands: commands, queries: queries}, nil
}

type openAPIInventoryRules[D, C, E any] struct {
	kind        string
	declaration func(D) (string, C)
	admit       func(D, string) (E, error)
}

func (rules openAPIInventoryRules[D, C, E]) match(descriptors []D, catalog map[string]C) (map[string]E, error) {
	ordered := slices.Clone(descriptors)
	slices.SortFunc(ordered, func(a, b D) int {
		left, _ := rules.declaration(a)
		right, _ := rules.declaration(b)
		return strings.Compare(left, right)
	})
	entries := map[string]E{}
	for _, descriptor := range ordered {
		identity, declaration := rules.declaration(descriptor)
		_, exists := entries[identity]
		if exists || !reflect.DeepEqual(declaration, catalog[identity]) {
			return nil, fmt.Errorf("openapi: duplicate or inconsistent %s %s", rules.kind, identity)
		}
		entry, err := rules.admit(descriptor, identity)
		if err != nil {
			return nil, err
		}
		entries[identity] = entry
	}
	return entries, nil
}

func admitOpenAPICommand(command CommandDescriptor, identity string) error {
	if !isOpenAPIPublicCommand(command) {
		return fmt.Errorf("openapi: %s: exclusion, authorization and validation customization are outside checkpoint profile", identity)
	}
	validInput := command.Input != nil && command.Input.Target == command.TypeKey
	if !validInput || !consistentOpenAPICommandResponse(command) {
		return fmt.Errorf("openapi: %s: inconsistent command input/response contract", identity)
	}
	return nil
}

func isOpenAPIPublicCommand(command CommandDescriptor) bool {
	declaration := command.Declaration
	authorized := declaration.Authorization != nil || len(command.Roles) > 0
	customValidation := declaration.BlockOnValidationSeverity != nil || command.PortableRules
	return !declaration.ExcludeFromDiscovery && !authorized && !customValidation
}

func consistentOpenAPICommandResponse(command CommandDescriptor) bool {
	switch command.ResponseKind {
	case "none":
		return command.Response == nil
	case "value":
		return command.Response != nil
	default:
		return false
	}
}

func (r *openAPIRenderer) openAPIQueryEntry(query QueryDescriptor, identity string) (openAPIQueryOperation, error) {
	if err := admitOpenAPIQuery(query, identity); err != nil {
		return openAPIQueryOperation{}, err
	}
	arguments, err := r.openAPIQueryArguments(query.Parameters)
	if err != nil {
		return openAPIQueryOperation{}, fmt.Errorf("openapi: %s: %w", identity, err)
	}
	sortFields := slices.Clone(query.SortFields)
	slices.Sort(sortFields)
	shape := openAPIQueryShape{arguments: arguments, paged: query.Paged, sortFields: sortFields}
	return openAPIQueryOperation{query: query, shape: shape}, nil
}

func admitOpenAPIQuery(query QueryDescriptor, identity string) error {
	if !isOpenAPIPublicQuery(query) {
		return fmt.Errorf("openapi: %s: exclusion, authorization and validation customization are outside checkpoint profile", identity)
	}
	snapshot := query.Delivery == "snapshot" && !query.Declaration.Observable
	if !snapshot || query.DataPresence != "omit-nil-data" {
		return fmt.Errorf("openapi: %s: only snapshot queries are admitted; streams need a separate protocol description", identity)
	}
	return admitOpenAPIQueryPaging(query, identity)
}

func admitOpenAPIQueryPaging(query QueryDescriptor, identity string) error {
	if query.Paged && query.Result.Kind != "array" {
		return fmt.Errorf("openapi: %s: a pageable query requires a collection result", identity)
	}
	if !query.Paged && len(query.SortFields) > 0 {
		return fmt.Errorf("openapi: %s: sorting without a pageable result is outside the published profile", identity)
	}
	return nil
}

func isOpenAPIPublicQuery(query QueryDescriptor) bool {
	declaration := query.Declaration
	authorized := declaration.Authorization != nil || declaration.ReadModelAuthorization != nil || len(query.Roles) > 0
	return !declaration.ExcludeFromDiscovery && !authorized && !query.PortableRules
}
