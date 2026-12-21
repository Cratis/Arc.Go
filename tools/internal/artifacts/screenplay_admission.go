// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package artifacts

import (
	"fmt"
	"reflect"

	"github.com/cratis/arc.go/metadata"
)

// index rejects ambiguity instead of merging or renaming declarations. The first
// profile deliberately requires globally distinct simple model/command names;
// namespace-aware domain placement needs shared Graph descriptors, not another
// source analyzer inside this emitter.
func (state *screenplayState) index(graph *Graph) error {
	if err := validateScreenplayPackages(graph.Packages); err != nil {
		return err
	}
	if err := state.indexScreenplayTypes(graph.Types); err != nil {
		return err
	}
	commands, err := state.indexScreenplayCommands(graph.Commands)
	if err != nil {
		return err
	}
	queries, err := indexScreenplayQueries(graph.Queries)
	if err != nil {
		return err
	}
	return validateScreenplayCatalog(graph.Catalog, commands, queries)
}

func validateScreenplayPackages(descriptors []PackageDescriptor) error {
	packages := map[string]bool{}
	for _, pkg := range descriptors {
		if pkg.GoPath == "" || packages[pkg.GoPath] {
			return fmt.Errorf("screenplay: empty or duplicate package declaration %q", pkg.GoPath)
		}
		packages[pkg.GoPath] = true
	}
	return nil
}

func (state *screenplayState) indexScreenplayTypes(descriptors []TypeDescriptor) error {
	names := map[string]string{}
	for _, primitive := range []string{"String", "Bool", "Uuid", "Int", "Decimal", "Date", "DateTime", "Enum"} {
		names[primitive] = "Screenplay primitive"
	}
	for _, node := range descriptors {
		if node.Key == "" || !screenplayName(node.Name.Name, false) {
			return fmt.Errorf("screenplay: invalid type declaration %q (%q)", node.Key, node.Name.Name)
		}
		if _, exists := state.types[node.Key]; exists {
			return fmt.Errorf("screenplay: duplicate type descriptor %q", node.Key)
		}
		if previous, exists := names[node.Name.Name]; exists {
			return fmt.Errorf("screenplay: conflicting type name %q: %s and %s; namespace placement is not inferred", node.Name.Name, previous, node.Key)
		}
		if !isScreenplayModel(node) {
			return fmt.Errorf("screenplay: %s: unsupported %q/opaque/derived type; requires a dedicated Screenplay descriptor", node.Key, node.Kind)
		}
		names[node.Name.Name] = node.Key
		state.types[node.Key] = node
	}
	return nil
}

func isScreenplayModel(node TypeDescriptor) bool {
	return node.Kind == "model" && node.Import == nil && !hasScreenplayDerivation(node) && node.Schemas == nil
}

func hasScreenplayDerivation(node TypeDescriptor) bool {
	return node.Base != "" || node.Interface != "" || node.DerivedID != "" || len(node.Derivatives) != 0 || node.Discriminator != nil
}

func (state *screenplayState) indexScreenplayCommands(descriptors []CommandDescriptor) (map[string]metadata.Command, error) {
	commands := map[string]metadata.Command{}
	commandNames := map[string]string{}
	for _, command := range descriptors {
		identity := command.Declaration.Type.Identity()
		if !screenplayName(command.Declaration.Type.Name, false) {
			return nil, fmt.Errorf("screenplay: invalid command name %q", identity)
		}
		if _, exists := commands[identity]; exists {
			return nil, fmt.Errorf("screenplay: duplicate command declaration %q", identity)
		}
		if previous, exists := commandNames[command.Declaration.Type.Name]; exists {
			return nil, fmt.Errorf("screenplay: conflicting command name %q: %s and %s", command.Declaration.Type.Name, previous, identity)
		}
		node, exists := state.types[command.TypeKey]
		if !exists || !matchesScreenplayCommandInput(node, command) {
			return nil, fmt.Errorf("screenplay: %s: missing or conflicting command input type %q", identity, command.TypeKey)
		}
		commands[identity] = command.Declaration
		commandNames[command.Declaration.Type.Name] = identity
	}
	return commands, nil
}

func matchesScreenplayCommandInput(node TypeDescriptor, command CommandDescriptor) bool {
	return node.Name == command.Declaration.Type && reflect.DeepEqual(node.Fields, command.Fields)
}

func indexScreenplayQueries(descriptors []QueryDescriptor) (map[string]metadata.Query, error) {
	queries := map[string]metadata.Query{}
	for _, query := range descriptors {
		identity := query.Declaration.Identity()
		if !screenplayName(query.Declaration.Name, false) {
			return nil, fmt.Errorf("screenplay: invalid query name %q", identity)
		}
		if _, exists := queries[identity]; exists {
			return nil, fmt.Errorf("screenplay: duplicate query declaration %q", identity)
		}
		queries[identity] = query.Declaration
	}
	return queries, nil
}

func validateScreenplayCatalog(catalog metadata.Catalog, commands map[string]metadata.Command, queries map[string]metadata.Query) error {
	// A catalog entry without a descriptor is an omitted capability, not an
	// empty successful export. Compare both directions and reject duplicates.
	if len(catalog.Commands) != len(commands) || len(catalog.Queries) != len(queries) {
		return fmt.Errorf("screenplay: catalog and descriptors differ; command/query declarations would be omitted")
	}
	if err := validateScreenplayCatalogCommands(catalog.Commands, commands); err != nil {
		return err
	}
	return validateScreenplayCatalogQueries(catalog.Queries, queries)
}

func validateScreenplayCatalogCommands(declarations []metadata.Command, commands map[string]metadata.Command) error {
	for _, command := range declarations {
		identity := command.Type.Identity()
		if descriptor, exists := commands[identity]; !exists || !reflect.DeepEqual(descriptor, command) {
			return fmt.Errorf("screenplay: missing, duplicate or conflicting catalog command %q", identity)
		}
		delete(commands, identity)
	}
	return nil
}

func validateScreenplayCatalogQueries(declarations []metadata.Query, queries map[string]metadata.Query) error {
	for _, query := range declarations {
		identity := query.Identity()
		descriptor, exists := queries[identity]
		// Wire analysis enriches the descriptor's identity field after catalog
		// construction. This one enrichment is not a conflicting declaration.
		descriptor.ReadModelIdentityMember = query.ReadModelIdentityMember
		if !exists || !reflect.DeepEqual(descriptor, query) {
			return fmt.Errorf("screenplay: missing, duplicate or conflicting catalog query %q", identity)
		}
		delete(queries, identity)
	}
	return nil
}
