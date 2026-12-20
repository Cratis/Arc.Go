// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package chronicle

import (
	"context"
	"maps"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/cratis/arc.go/commands"
)

// Subject overrides compliance identity, never authentication.
type Subject string

// EventValue is an explicitly targeted event; zero is invalid.
type EventValue struct {
	entry    Entry
	explicit bool
	err      error
}

// EventBatch is an explicit ordered event collection. Zero means no event work.
type EventBatch struct {
	values    []EventValue
	scopes    []LabeledScope
	schedules []ScheduleValue
}

// ScheduleValue is an event to append later, built by Schedule.
type ScheduleValue struct {
	key      string
	due      time.Time
	entry    Entry
	explicit bool
	err      error
}

// Schedule declares an event for Chronicle to append when it is due, at the command's response-selected
// source. A command returns it in EventsWithSchedules beside the events to append now, and Arc commits
// them in one transaction: a refused event never leaves a schedule behind, and a crash never leaves a
// fact that never ends. Key names the schedule; scheduling the same key again replaces the pending one.
// The event is frozen when the command runs, and event types with personal or protected data are refused.
func Schedule(key string, due time.Time, event any, options ...EventOption) ScheduleValue {
	result := ScheduleValue{key: key, due: due, entry: Entry{Event: event}}
	for _, option := range options {
		if option == nil {
			result.err = ErrInvalid
			continue
		}
		option(&result.entry)
	}
	result.entry = cloneEntry(result.entry)
	return result
}

// ScheduleForSource is Schedule for an explicit event source, kept even when a response retargets bare events.
func ScheduleForSource(key string, due time.Time, id EventSourceID, event any, options ...EventOption) ScheduleValue {
	result := Schedule(key, due, event, options...)
	result.entry.Source, result.explicit = id, true
	return result
}

// EventsWithSchedules returns events to append now together with schedules to commit with them.
func EventsWithSchedules(events []EventValue, schedules ...ScheduleValue) EventBatch {
	return EventBatch{values: slices.Clone(events), schedules: slices.Clone(schedules)}
}

// EventOption configures copied metadata at wrapper construction.
type EventOption func(*Entry)

// Events declares bare events at the command's eventual response-selected source.
func Events(values ...any) EventBatch {
	batch := EventBatch{}
	for _, value := range values {
		if wrapped, ok := value.(EventValue); ok {
			batch.values = append(batch.values, wrapped)
		} else {
			batch.values = append(batch.values, EventValue{entry: Entry{Event: value}})
		}
	}
	return batch
}

// EventForSource retains its explicit destination even when a response retargets bare events.
func EventForSource(id EventSourceID, event any, options ...EventOption) EventValue {
	result := EventValue{entry: Entry{Source: id, Event: event}, explicit: true}
	for _, option := range options {
		if option == nil {
			result.err = ErrInvalid
			continue
		}
		option(&result.entry)
	}
	result.entry = cloneEntry(result.entry)
	return result
}

// EventsWithScopes copies membership and scope metadata. Tokens must be immutable.
func EventsWithScopes(entries []EventValue, scopes ...LabeledScope) EventBatch {
	return EventBatch{values: slices.Clone(entries), scopes: cloneScopes(scopes)}
}
func WithRoute(route Route) EventOption      { return func(e *Entry) { e.Route = route } }
func WithSubject(subject string) EventOption { return func(e *Entry) { e.Subject = &subject } }
func WithOccurred(at time.Time) EventOption  { return func(e *Entry) { e.Occurred = &at } }
func WithTags(tags ...string) EventOption {
	tags = slices.Clone(tags)
	return func(e *Entry) { e.Tags = slices.Clone(tags) }
}
func WithNamedTags(tags ...NamedTag) EventOption {
	tags = slices.Clone(tags)
	return func(e *Entry) { e.NamedTags = slices.Clone(tags) }
}
func WithCausation(causes ...Cause) EventOption {
	causes = cloneCauses(causes)
	return func(e *Entry) { e.Causation = cloneCauses(causes) }
}
func cloneCauses(values []Cause) []Cause {
	result := slices.Clone(values)
	for index := range result {
		result[index].Properties = maps.Clone(result[index].Properties)
	}
	return result
}
func cloneScopes(values []LabeledScope) []LabeledScope {
	result := slices.Clone(values)
	for index := range result {
		result[index].Filter.Events = slices.Clone(result[index].Filter.Events)
	}
	return result
}
func cloneEntry(e Entry) Entry {
	e.Tags = slices.Clone(e.Tags)
	e.NamedTags = slices.Clone(e.NamedTags)
	e.Causation = cloneCauses(e.Causation)
	if e.Subject != nil {
		value := *e.Subject
		e.Subject = &value
	}
	if e.Occurred != nil {
		value := *e.Occurred
		e.Occurred = &value
	}
	return e
}
func (i *Integration) preflightSchedule(value ScheduleValue) error {
	if value.err != nil {
		return value.err
	}
	if strings.TrimSpace(value.key) == "" || value.due.IsZero() {
		return ErrInvalid
	}
	return i.preflight(EventValue{entry: value.entry, explicit: value.explicit})
}
func (i *Integration) descriptor(value any) (EventDescriptor, bool) {
	typ := reflect.TypeOf(value)
	if typ != nil && typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
	}
	d, ok := i.events[typ]
	return d, ok
}
func (i *Integration) preflight(value EventValue) error {
	if value.err != nil {
		return value.err
	}
	e := value.entry
	if isNil(e.Event) {
		return commands.ErrNilReturn
	}
	d, ok := i.descriptor(e.Event)
	if !ok {
		return ErrNotRegistered
	}
	if !validEntryMetadata(e, value.explicit) {
		return ErrInvalid
	}
	return d.Validate(e.Event)
}

func validEntryMetadata(e Entry, explicit bool) bool {
	if explicit && strings.TrimSpace(string(e.Source)) == "" {
		return false
	}
	if e.Subject != nil && strings.TrimSpace(*e.Subject) == "" {
		return false
	}
	if !validOccurrence(e.Occurred) {
		return false
	}
	for _, tag := range e.NamedTags {
		if strings.TrimSpace(tag.Name) == "" {
			return false
		}
	}
	return true
}

func validOccurrence(occurred *time.Time) bool {
	return occurred == nil || (occurred.Year() >= 1 && occurred.Year() <= 9999)
}

func (i *Integration) admit(_ context.Context, _ *commands.Invocation, value any) (commands.ReturnClassification, error) {
	switch value := value.(type) {
	case AggregateCommitResult:
		return commands.ServerConsumedReturn, nil
	case EventValue:
		return commands.ServerConsumedReturn, i.preflight(value)
	case EventBatch:
		return commands.ServerConsumedReturn, i.admitBatch(value)
	default:
		return commands.ServerConsumedReturn, i.preflight(EventValue{entry: Entry{Event: value}})
	}
}

func (i *Integration) admitBatch(batch EventBatch) error {
	if err := i.preflightEventValues(batch.values); err != nil {
		return err
	}
	if err := validateScopes(batch.scopes); err != nil {
		return err
	}
	return i.admitSchedules(batch)
}

func (i *Integration) preflightEventValues(values []EventValue) error {
	for _, event := range values {
		if err := i.preflight(event); err != nil {
			return err
		}
	}
	return nil
}

func validateScopes(scopes []LabeledScope) error {
	for _, scope := range scopes {
		if err := validateScope(scope); err != nil {
			return err
		}
	}
	return nil
}

// admitSchedules refuses what cannot commit: a schedule with no event to commit it with, and a key twice.
func (i *Integration) admitSchedules(batch EventBatch) error {
	if len(batch.schedules) == 0 {
		return nil
	}
	if len(batch.values) == 0 {
		return ErrInvalid
	}
	seen := make(map[string]struct{}, len(batch.schedules))
	for _, schedule := range batch.schedules {
		if err := i.preflightSchedule(schedule); err != nil {
			return err
		}
		if _, duplicate := seen[schedule.key]; duplicate {
			return ErrInvalid
		}
		seen[schedule.key] = struct{}{}
	}
	return nil
}
func validateScope(scope LabeledScope) error {
	if !validScopeLabel(scope) || scope.Expectation.Kind > ProviderResolved {
		return ErrInvalid
	}
	if scope.Expectation.Kind == UpperBound && scope.Expectation.Position >= ^uint64(0)-2 {
		return ErrInvalid
	}
	if scope.Expectation.Kind == ProviderResolved && scope.Expectation.Token == nil {
		return ErrInvalid
	}
	return nil
}

func validScopeLabel(scope LabeledScope) bool {
	return strings.TrimSpace(scope.Label) != "" && (scope.Filter.Source == "" || string(scope.Filter.Source) == scope.Label)
}

func (i *Integration) CanHandle(_ commands.CommandContext, value any) bool {
	switch value.(type) {
	case EventValue, EventBatch, Subject, AggregateCommitResult:
		return true
	}
	_, ok := i.descriptor(value)
	return ok
}
func (i *Integration) UpdateContext(_ context.Context, inv *commands.Invocation, value any) error {
	if subject, ok := value.(Subject); ok {
		if strings.TrimSpace(string(subject)) == "" {
			return ErrInvalid
		}
		return inv.SetValue("chronicle.subject", string(subject))
	}
	return nil
}
func (i *Integration) Handle(ctx context.Context, inv *commands.Invocation, value any) (commands.Result[commands.NoResponse], error) {
	success := commands.Success(inv.CommandContext().CorrelationID())
	if result, ok := value.(AggregateCommitResult); ok {
		return commands.WithValidationResults(inv.CommandContext().CorrelationID(), result.Findings...), result.Failure(inv.CommandContext().Command(), nil)
	}
	if _, ok := value.(Subject); ok {
		return success, nil
	}
	frame, err := i.frameFor(ctx, inv)
	if err != nil {
		return success, err
	}
	target := i.responseEventSource(inv, frame)
	batch := responseEvents(value)
	enrollment := frame.enrollment(inv, target, batch)
	if err := i.stage(ctx, inv, enrollment); err != nil {
		return success, err
	}
	return success, nil
}

func (i *Integration) responseEventSource(inv *commands.Invocation, frame *commandFrame) EventSourceID {
	target := frame.source
	response, present := inv.CommandContext().Response()
	if !present {
		return target
	}
	if id, semantic := i.semantic(response); semantic {
		return id
	}
	return target
}

func responseEvents(value any) EventBatch {
	switch value := value.(type) {
	case EventValue:
		return EventBatch{values: []EventValue{value}}
	case EventBatch:
		return value
	default:
		return Events(value)
	}
}

func (frame *commandFrame) enrollment(inv *commands.Invocation, target EventSourceID, batch EventBatch) Batch {
	enrollment := Batch{Scopes: cloneScopes(batch.scopes)}
	for _, value := range batch.values {
		entry := frame.responseEntry(inv, target, value.entry, value.explicit)
		enrollment.Entries = append(enrollment.Entries, entry)
	}
	for _, schedule := range batch.schedules {
		entry := frame.responseEntry(inv, target, schedule.entry, schedule.explicit)
		enrollment.Schedules = append(enrollment.Schedules, ScheduledEntry{Key: schedule.key, Due: schedule.due, Entry: entry})
	}
	return enrollment
}

func (frame *commandFrame) responseEntry(inv *commands.Invocation, target EventSourceID, value Entry, explicit bool) Entry {
	entry := cloneEntry(value)
	if !explicit {
		entry.Source = target
	}
	if entry.Route == (Route{}) {
		entry.Route = frame.options.Route
	}
	entry.Subject = resolveSubject(entry.Subject, frame.options.Subject, inv.CommandContext())
	return entry
}

func resolveSubject(explicit *string, configured func(any) *string, command commands.CommandContext) *string {
	if explicit != nil {
		return explicit
	}
	// A returned subject replaces the command-provided subject in .NET.
	if subject, present := command.Values().Get("chronicle.subject"); present {
		value := subject.(string)
		return &value
	}
	if configured != nil {
		return configured(command.Command())
	}
	return nil
}
