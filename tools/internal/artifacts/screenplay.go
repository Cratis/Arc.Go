// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package artifacts

import (
	"fmt"
	"slices"
	"sort"
	"strings"
)

// screenplayMetadata is a partial, descriptive .play document, never an
// executable application model. Diagnostics also appear as document comments so
// copying the bytes cannot silently discard the export's limits.
//
// The grammar is Cratis.Screenplay 4.48.1 (e5b5698f9dbcf61c39e4cc3f43fcf092c9e0b5fc),
// the version consumed by Arc 7c1e780. See testdata/screenplay/contract.md.
// arc-gen publishes it as a file through -screenplay-out; there is no HTTP
// route or embedded viewer.
type screenplayMetadata struct {
	Document    []byte
	Diagnostics []string
}

// exportScreenplayMetadata reads, but never retains or changes, graph. It owns
// its returned bytes and diagnostics. Callers must not mutate graph concurrently.
// Unsupported shapes and conflicting declarations fail without document bytes;
// missing behavioral analysis is explicitly reported, not guessed from HTTP or
// TypeScript metadata. There is no source loading, file access or publication.
func exportScreenplayMetadata(graph *Graph) (screenplayMetadata, error) {
	if err := validateScreenplayGraph(graph); err != nil {
		return screenplayMetadata{}, err
	}
	state := screenplayState{types: map[string]TypeDescriptor{}, diagnostics: map[string]bool{}}
	state.noteExportLimits()
	if err := state.index(graph); err != nil {
		return screenplayMetadata{}, err
	}
	fmt.Fprintf(&state.body, "domain %s\n", graph.Profile.Name)
	if err := state.writeTypes(graph.Types); err != nil {
		return screenplayMetadata{}, err
	}
	state.body.WriteString("\nmodule Application\n    feature Metadata\n")
	if err := state.writeCommands(graph.Commands); err != nil {
		return screenplayMetadata{}, err
	}
	if err := state.writeQueries(graph.Queries); err != nil {
		return screenplayMetadata{}, err
	}
	return state.document(), nil
}

func validateScreenplayGraph(graph *Graph) error {
	if graph == nil {
		return fmt.Errorf("screenplay: graph is nil")
	}
	if graph.FormatVersion != GraphVersion && graph.FormatVersion != ContractGraphVersion {
		return fmt.Errorf("screenplay: unsupported graph version %d", graph.FormatVersion)
	}
	if len(graph.Diagnostics) != 0 {
		return fmt.Errorf("screenplay: resolve graph diagnostics before export")
	}
	if len(graph.Commands)+len(graph.Queries) == 0 {
		return fmt.Errorf("screenplay: no command or query descriptors to export")
	}
	if !screenplayName(graph.Profile.Name, false) {
		return fmt.Errorf("screenplay: domain %q must be an ASCII identifier; names are not silently rewritten", graph.Profile.Name)
	}
	return nil
}

func (state *screenplayState) noteExportLimits() {
	state.note("SPG001: partial metadata only; Graph has no event inventory (identity, generation, classification), command event production, projection/reducer mappings, reactions, constraints, specifications or screens; absence is unknown, not proof that these capabilities are absent")
	state.note("SPG002: Application/Metadata and per-artifact slices are presentation grouping only; Graph has no domain module, feature or slice descriptors")
	state.note("SPG003: handler implementations, decision reads, concurrency, validation and effective authorization policies are not modeled; this document is not an executable or security contract")
	state.note("SPG004: HTTP routes, binding, codecs, numeric bounds and missing/null/zero distinctions are not a Screenplay wire contract; property names are the Graph wire names")
}

func (state *screenplayState) document() screenplayMetadata {
	diagnostics := make([]string, 0, len(state.diagnostics))
	for message := range state.diagnostics {
		diagnostics = append(diagnostics, message)
	}
	sort.Strings(diagnostics)
	var document strings.Builder
	document.WriteString("// Arc.Go partial metadata export; Screenplay 4.48.1. Not an executable application model.\n")
	for _, message := range diagnostics {
		fmt.Fprintf(&document, "// %s\n", message)
	}
	document.WriteByte('\n')
	document.WriteString(state.body.String())
	return screenplayMetadata{Document: []byte(document.String()), Diagnostics: diagnostics}
}

type screenplayState struct {
	body        strings.Builder
	lastModel   string
	types       map[string]TypeDescriptor
	diagnostics map[string]bool
}

func (state *screenplayState) note(format string, args ...any) {
	state.diagnostics[fmt.Sprintf(format, args...)] = true
}

func (state *screenplayState) writeTypes(types []TypeDescriptor) error {
	nodes := slices.Clone(types)
	sort.Slice(nodes, func(i, j int) bool { return nodes[i].Name.Name < nodes[j].Name.Name })
	for _, node := range nodes {
		if err := state.writeType(node); err != nil {
			return err
		}
	}
	return nil
}

func (state *screenplayState) writeType(node TypeDescriptor) error {
	// Screenplay 4.48.1 rejects bare type declarations (TypeWithoutProperties).
	// Do not invent a property for an empty model or a no-input command.
	if len(node.Fields) == 0 {
		return fmt.Errorf("screenplay: %s: model requires at least one property in Screenplay 4.48.1", node.Key)
	}
	fmt.Fprintf(&state.body, "\ntype %s\n", node.Name.Name)
	return state.fields(node.Fields, "    ", node.Key, false)
}

func (state *screenplayState) writeCommands(descriptors []CommandDescriptor) error {
	commands := slices.Clone(descriptors)
	sort.Slice(commands, func(i, j int) bool {
		return commands[i].Declaration.Type.Identity() < commands[j].Declaration.Type.Identity()
	})
	for _, command := range commands {
		if err := state.writeCommand(command); err != nil {
			return err
		}
	}
	return nil
}

func (state *screenplayState) writeCommand(command CommandDescriptor) error {
	identity := command.Declaration.Type.Identity()
	if command.Excluded {
		return fmt.Errorf("screenplay: %s: excluded command has no complete input descriptor", identity)
	}
	if !screenplayModelInput(command) {
		return fmt.Errorf("screenplay: %s: command requires a normalized model input descriptor", identity)
	}
	if command.ResponseKind != "none" {
		state.note("SPG100: command %q response kind %q is not event-production evidence; response and behavior omitted", identity, command.ResponseKind)
	}
	if command.Declaration.Authorization != nil || len(command.Roles) != 0 {
		state.note("SPG101: command %q authorization declaration omitted; no policy implementation descriptor", identity)
	}
	name := command.Declaration.Type.Name
	fmt.Fprintf(&state.body, "\n        slice StateChange Command%s\n            command %s\n", name, name)
	return state.fields(command.Fields, "                ", identity, false)
}

func screenplayModelInput(command CommandDescriptor) bool {
	input := command.Input
	return input != nil && input.Kind == "model" && input.Target == command.TypeKey
}

func (state *screenplayState) writeQueries(descriptors []QueryDescriptor) error {
	queries := slices.Clone(descriptors)
	// A query identity includes its name after the read-model namespace. Sorting
	// that whole string can interleave A.Listing.A, A.Listing.Other.All and
	// A.Listing.Z. Order model groups first, then queries within each group.
	sort.Slice(queries, func(i, j int) bool {
		left, right := queries[i], queries[j]
		if left.Declaration.ReadModel != right.Declaration.ReadModel {
			return left.Declaration.ReadModel.Identity() < right.Declaration.ReadModel.Identity()
		}
		if left.TypeKey != right.TypeKey {
			return left.TypeKey < right.TypeKey
		}
		return left.Declaration.Identity() < right.Declaration.Identity()
	})
	for _, query := range queries {
		if err := state.writeQuery(query); err != nil {
			return err
		}
	}
	return nil
}

func (state *screenplayState) writeQuery(query QueryDescriptor) error {
	identity := query.Declaration.Identity()
	node, err := state.queryModel(query, identity)
	if err != nil {
		return err
	}
	if err := state.writeQueryModel(query.TypeKey, node); err != nil {
		return err
	}
	returnType, err := state.typeRef(query.Result, false, 0)
	if err != nil {
		return fmt.Errorf("screenplay: %s result: %w", identity, err)
	}
	if query.Delivery == "observable" {
		returnType = "observable " + returnType
	}
	fmt.Fprintf(&state.body, "\n            query %s => %s\n", query.Declaration.Name, returnType)
	if err := state.fields(query.Parameters, "                filter ", identity, true); err != nil {
		return err
	}
	state.noteQueryOmissions(query, identity)
	return nil
}

func (state *screenplayState) queryModel(query QueryDescriptor, identity string) (TypeDescriptor, error) {
	if query.Excluded {
		return TypeDescriptor{}, fmt.Errorf("screenplay: %s: excluded query has no complete result descriptor", identity)
	}
	if !screenplayQueryDelivery(query) {
		return TypeDescriptor{}, fmt.Errorf("screenplay: %s: unsupported or conflicting query delivery %q", identity, query.Delivery)
	}
	result := screenplayQueryValue(query.Result)
	if result.Kind != "model" || result.Target != query.TypeKey {
		return TypeDescriptor{}, fmt.Errorf("screenplay: %s: query result must reference its declared read model", identity)
	}
	node, exists := state.types[query.TypeKey]
	if !exists || node.Name != query.Declaration.ReadModel {
		return TypeDescriptor{}, fmt.Errorf("screenplay: %s: missing or conflicting read-model descriptor %q", identity, query.TypeKey)
	}
	return node, nil
}

func screenplayQueryDelivery(query QueryDescriptor) bool {
	observable := query.Delivery == "observable"
	return (observable || query.Delivery == "snapshot") && query.Declaration.Observable == observable
}

func screenplayQueryValue(result WireType) WireType {
	if result.Kind == "array" && result.Element != nil {
		return *result.Element
	}
	return result
}

func (state *screenplayState) writeQueryModel(key string, node TypeDescriptor) error {
	if state.lastModel == key {
		return nil
	}
	fmt.Fprintf(&state.body, "\n        slice StateView ReadModel%s\n            readmodel %s\n", node.Name.Name, node.Name.Name)
	if err := state.fields(node.Fields, "                ", node.Key, false); err != nil {
		return err
	}
	state.lastModel = key
	return nil
}

func (state *screenplayState) noteQueryOmissions(query QueryDescriptor, identity string) {
	if len(query.Parameters) != 0 {
		state.note("SPG102: query %q arguments exported as filters; Graph does not declare a Screenplay 'by' key", identity)
	}
	if query.Paged || len(query.SortFields) != 0 {
		state.note("SPG103: query %q paging and sorting are serving concerns omitted from the document", identity)
	}
	authorized := query.Declaration.Authorization != nil || query.Declaration.ReadModelAuthorization != nil
	if authorized || len(query.Roles) != 0 {
		state.note("SPG101: query %q authorization declaration omitted; no policy implementation descriptor", identity)
	}
}

func (state *screenplayState) fields(fields []FieldDescriptor, indent, owner string, parameter bool) error {
	ordered := slices.Clone(fields)
	sort.Slice(ordered, func(i, j int) bool { return ordered[i].Name < ordered[j].Name })
	previous := ""
	for _, field := range ordered {
		if !screenplayName(field.Name, true) || field.Name == previous {
			return fmt.Errorf("screenplay: %s: invalid or duplicate property %q", owner, field.Name)
		}
		previous = field.Name
		typeName, err := state.typeRef(field.Type, field.Optional, 0)
		if err != nil {
			return fmt.Errorf("screenplay: %s.%s: %w", owner, field.Name, err)
		}
		fmt.Fprintf(&state.body, "%s%s %s\n", indent, screenplayFieldName(field.Name, parameter), typeName)
		state.noteFieldOmissions(owner, field)
	}
	return nil
}

func screenplayFieldName(name string, parameter bool) string {
	// PropertyLineParser accepts @ for all property names, not query parameters.
	// Escaping all properties also avoids directive collisions across bodies.
	if !parameter {
		return "@" + name
	}
	return name
}

func (state *screenplayState) noteFieldOmissions(owner string, field FieldDescriptor) {
	binding := field.HasDefault || field.Required
	if len(field.Rules) != 0 || binding {
		state.note("SPG104: %q property %q validation/default/required binding semantics omitted", owner, field.Name)
	}
}
