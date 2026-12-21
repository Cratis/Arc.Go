// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package chronicle

import (
	"context"
	"encoding"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"

	"github.com/cratis/arc.go/commands"
	"github.com/cratis/arc.go/concepts"
	"github.com/cratis/arc.go/identity"
)

// EventSourceIDProvider overrides field-based source resolution.
type EventSourceIDProvider interface{ GetEventSourceID() EventSourceID }

// EventSourceIDValue marks a domain concept as a semantic source ID, not a raw UUID.
type EventSourceIDValue interface{ AsEventSourceID() EventSourceID }

// NewEventSourceID generates a UUID-form string once; arbitrary existing strings remain valid.
func NewEventSourceID() (EventSourceID, error) {
	id, err := concepts.NewUUID()
	return EventSourceID(id.String()), err
}

func (i *Integration) semantic(value any) (EventSourceID, bool) {
	if isNil(value) {
		return "", false
	}
	if id, ok := value.(EventSourceID); ok {
		return id, true
	}
	if id, ok := value.(*EventSourceID); ok {
		return *id, true
	}
	if id, ok := value.(EventSourceIDValue); ok {
		return id.AsEventSourceID(), true
	}
	if i.options.SemanticSource != nil {
		return i.options.SemanticSource(value)
	}
	return "", false
}
func (i *Integration) resolveSource(ctx context.Context, value any, options CommandOptions) (id EventSourceID, err error) {
	defer func() {
		if recover() != nil {
			id = ""
			err = nil
			if i.options.Logger != nil {
				i.options.Logger.DebugContext(ctx, "Source resolution failed; using Unspecified")
			}
		}
	}()
	if provider, ok := value.(EventSourceIDProvider); ok {
		return provider.GetEventSourceID(), nil
	}
	if options.Source != nil {
		return options.Source(value), nil
	}
	v, ok, err := sourceStruct(value)
	if !ok {
		return "", err
	}
	if field, found := i.sourceField(v); found {
		return i.sourceFromField(field), nil
	}
	return NewEventSourceID()
}

func sourceStruct(value any) (reflect.Value, bool, error) {
	v := reflect.ValueOf(value)
	for v.Kind() == reflect.Pointer {
		if v.IsNil() {
			return reflect.Value{}, false, nil
		}
		v = v.Elem()
	}
	if v.Kind() != reflect.Struct {
		return reflect.Value{}, false, ErrInvalid
	}
	return v, true, nil
}

func (i *Integration) sourceField(v reflect.Value) (reflect.Value, bool) {
	semanticType := reflect.TypeFor[EventSourceIDValue]()
	for index := 0; index < v.NumField(); index++ {
		field := v.Type().Field(index)
		if !field.IsExported() {
			continue
		}
		fv := v.Field(index)
		if i.declaresSource(field, fv, semanticType) {
			return fv, true
		}
	}
	return reflect.Value{}, false
}

func (i *Integration) declaresSource(field reflect.StructField, fv reflect.Value, semanticType reflect.Type) bool {
	switch field.Type {
	case reflect.TypeFor[EventSourceID](), reflect.TypeFor[*EventSourceID]():
		return true
	}
	if field.Type.Implements(semanticType) || strings.Contains(","+field.Tag.Get("arc")+",", ",key,") {
		return true
	}
	// Provider exact-type recognition may be tested with a zero value, but never
	// calls a domain concept method on that fabricated value.
	if i.options.SemanticSource != nil {
		_, declared := i.options.SemanticSource(fv.Interface())
		return declared
	}
	return false
}

func (i *Integration) sourceFromField(fv reflect.Value) EventSourceID {
	if isNil(fv.Interface()) {
		return ""
	}
	if id, ok := i.semantic(fv.Interface()); ok {
		return id
	}
	if text, ok := fv.Interface().(encoding.TextMarshaler); ok {
		body, err := text.MarshalText()
		if err != nil {
			return ""
		}
		return EventSourceID(body)
	}
	switch fv.Kind() {
	case reflect.String:
		return EventSourceID(fv.String())
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64, reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return EventSourceID(fmt.Sprint(fv.Interface()))
	}
	return ""
}

// Provide publishes an authoritative key even when source resolution is Unspecified.
func (i *Integration) Provide(ctx context.Context, inv *commands.Invocation) (commands.ContextValues, error) {
	command := inv.CommandContext()
	options := i.configurations[reflect.TypeOf(command.Command())]
	source, err := i.resolveSource(ctx, command.Command(), options)
	if err != nil {
		return commands.ContextValues{}, err
	}
	coordinates, ok, err := i.commandCoordinates(ctx, command, options.Sequence)
	if !ok {
		return commands.ContextValues{}, err
	}
	actor := i.commandActor(command.Principal())
	causes, ok, err := inheritedCauses(ctx, inv)
	if !ok {
		return commands.ContextValues{}, err
	}
	properties, ok := i.commandProperties(command, coordinates.Sequence)
	if !ok {
		return commands.ContextValues{}, ErrInvalid
	}
	causes = append(causes, Cause{Occurred: command.ReceivedAt(), Type: "Command", Properties: properties})
	frame := &commandFrame{coordinates: coordinates, source: source, options: options, actor: actor, causes: causes, scopes: map[string]LabeledScope{}}
	if err := commands.SetFrameState(ctx, inv, currentIntegration, i); err != nil {
		return commands.ContextValues{}, err
	}
	if err := commands.SetFrameState(ctx, inv, i.frame, frame); err != nil {
		return commands.ContextValues{}, err
	}
	return commands.NewContextValues(map[string]any{commands.ResolvedKey: string(source), "chronicle.causes": cloneCauses(causes)})
}

func (i *Integration) commandCoordinates(ctx context.Context, command commands.CommandContext, sequence SequenceID) (Coordinates, bool, error) {
	coordinates, err := i.options.StoreResolver(ctx, command)
	if err != nil {
		return Coordinates{}, false, err
	}
	if coordinates, err = withRehearsal(ctx, coordinates); err != nil {
		return Coordinates{}, false, err
	}
	if sequence != "" {
		coordinates.Sequence = sequence
	}
	if coordinates.Sequence == "" {
		coordinates.Sequence = "event-log"
	}
	if !validCoordinates(coordinates) {
		return Coordinates{}, false, ErrInvalid
	}
	if !matchesExpectedCoordinates(ctx, coordinates) {
		return Coordinates{}, false, ErrMismatch
	}
	return coordinates, true, nil
}

func matchesExpectedCoordinates(ctx context.Context, coordinates Coordinates) bool {
	expected := MetadataFrom(ctx).Expected
	if expected == nil {
		return true
	}
	return expected.Store == coordinates.Store && expected.Namespace == coordinates.Namespace
}

func (i *Integration) commandActor(principal identity.Principal) Actor {
	if !principal.IsAuthenticated() {
		return Actor{}
	}
	actor := Actor{Subject: principal.ID(), Name: principal.Name()}
	if i.options.Actor != nil {
		return i.options.Actor(principal)
	}
	return actor
}

func inheritedCauses(ctx context.Context, inv *commands.Invocation) ([]Cause, bool, error) {
	causes := MetadataFrom(ctx).Causes
	parent, present, err := inv.ParentCommandContext(ctx)
	if err != nil {
		return nil, false, err
	}
	if !present {
		return causes, true, nil
	}
	value, ok := parent.Values().Get("chronicle.causes")
	if !ok {
		return causes, true, nil
	}
	if chain, ok := value.([]Cause); ok {
		causes = cloneCauses(chain)
	}
	return causes, true, nil
}

func (i *Integration) commandProperties(command commands.CommandContext, sequence SequenceID) (map[string]string, bool) {
	properties := map[string]string{"commandType": command.Descriptor().Type.Name, "commandTypeFullName": command.Descriptor().Type.Identity(), "eventSequenceId": string(sequence)}
	budget := 8192
	for key, value := range properties {
		if truncated, changed := truncateCommandProperty(value); changed {
			value = truncated
			properties[key] = value
		}
		budget -= len(key) + len(value)
	}
	if budget < 0 {
		return nil, false
	}
	if i.options.Audit != nil {
		// Explicit opt-in only. No reflected nested objects or unknown sensitivity.
		addAuditProperties(properties, i.options.Audit(command), budget)
	}
	return properties, true
}

func addAuditProperties(properties, values map[string]string, budget int) {
	for _, key := range slices.Sorted(maps.Keys(values)) {
		value := values[key]
		if _, reserved := properties[key]; reserved || key == "" {
			continue
		}
		value, _ = truncateCommandProperty(value)
		if len(key)+len(value) > budget {
			continue
		}
		budget -= len(key) + len(value)
		properties[key] = value
	}
}

func truncateCommandProperty(value string) (string, bool) {
	runes := []rune(value)
	if len(runes) > 1024 {
		return string(runes[:1024]) + "…", true
	}
	return value, false
}
