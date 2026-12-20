// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package chronicle

import (
	"context"
	"errors"
	"reflect"
	"sync"

	"github.com/cratis/arc.go/commands"
	"github.com/cratis/arc.go/integrations/chronicle/internal/appendorigin"
)

type transaction struct {
	mu           sync.Mutex
	enrolling    sync.Mutex // serializes decision enrollment; see EnrollDecision
	busy, closed bool
	bound        bool
	observed     bool
	unsubscribe  func()
	origin       any
	immediate    commands.CompletionReport
	coordinates  Coordinates
	actor        Actor
	participant  Participant
	owner        CompletionOwner
	poisoned     error
	result       CommitResult
	failure      error
	scopes       map[string]LabeledScope
	aggregates   map[any]any
}

// Metadata carries copied audit facts only; no transaction or completion capability.
type Metadata struct {
	Actor  Actor
	Causes []Cause
	// Expected constrains reactor-origin commands to the mapped store/namespace.
	Expected *Coordinates
}
type metadataKey struct{}

func WithMetadata(ctx context.Context, value Metadata) context.Context {
	value.Causes = cloneCauses(value.Causes)
	if value.Expected != nil {
		copy := *value.Expected
		value.Expected = &copy
	}
	return context.WithValue(ctx, metadataKey{}, value)
}
func MetadataFrom(ctx context.Context) Metadata {
	value, _ := ctx.Value(metadataKey{}).(Metadata)
	value.Causes = cloneCauses(value.Causes)
	if value.Expected != nil {
		copy := *value.Expected
		value.Expected = &copy
	}
	return value
}
func (frame *commandFrame) context(ctx context.Context) context.Context {
	return WithMetadata(ctx, Metadata{Actor: frame.actor, Causes: frame.causes})
}

type terminalScope struct{ integration *Integration }

func (s terminalScope) Begin(ctx context.Context, inv *commands.Invocation) error {
	return s.integration.begin(ctx, inv)
}
func (s terminalScope) Complete(ctx context.Context, inv *commands.Invocation, result commands.Result[any]) (commands.CompletionReport, error) {
	return s.integration.complete(ctx, inv, result)
}

// ObserveCommit reports read-only persistence facts before operations are entered.
func (s terminalScope) ObserveCommit(ctx context.Context, inv *commands.Invocation) (commands.CompletionReport, error) {
	return s.integration.observeCommit(ctx, inv)
}

func (i *Integration) begin(ctx context.Context, inv *commands.Invocation) error {
	tx := &transaction{scopes: map[string]LabeledScope{}, aggregates: map[any]any{}}
	if provider, ok := i.options.Appends.(appendorigin.Provider); ok {
		tx.origin = provider.NewAppendOrigin()
	}
	if err := commands.SetRootState(ctx, inv, i.root, tx); err != nil {
		return err
	}
	frame, err := i.frameFor(ctx, inv)
	if err != nil {
		return err
	}
	if !frame.observation {
		return nil
	}
	// The authorized filter of an operation-capable root already ran. Observe
	// before Provide, Handle, response consumers or any operation is entered.
	return i.observe(ctx, inv, tx, frame)
}

// observeCommit snapshots facts under the lock. It never connects, commits, rolls
// back, retries or activates application services. Completed facts are retained.
// Pending deferred work is NotCommitted and is never merged into immediate facts.
func (i *Integration) observeCommit(ctx context.Context, inv *commands.Invocation) (commands.CompletionReport, error) {
	unknown := commands.CompletionReport{Disposition: commands.OutcomeUnknown}
	tx, err := i.transaction(ctx, inv)
	if err != nil {
		return unknown, err
	}
	tx.mu.Lock()
	defer tx.mu.Unlock()
	if tx.closed {
		return tx.result.Report, nil
	}
	if tx.busy {
		return unknown, ErrConcurrent
	}
	// Without an attributed immediate-append observation Arc cannot distinguish
	// no work from an unobserved commit, so operations fail closed.
	if !i.hasAppendObservation(tx) {
		return unknown, ErrUnsupported
	}
	if tx.immediate.Disposition != commands.NoPersistedWork {
		return tx.immediate, nil
	}
	if tx.owner != nil {
		return commands.CompletionReport{Disposition: commands.NotCommitted}, nil
	}
	return commands.CompletionReport{Disposition: commands.NoPersistedWork}, nil
}

func (i *Integration) hasAppendObservation(tx *transaction) bool {
	return !isNil(i.options.Appends) && tx.observed && tx.unsubscribe != nil
}

func (i *Integration) transaction(ctx context.Context, inv *commands.Invocation) (*transaction, error) {
	if inv == nil || inv.CommandContext().IsValidationOnly() {
		return nil, commands.ErrExecutionMismatch
	}
	tx, found, err := commands.RootState(ctx, inv, i.root)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, commands.ErrNoContext
	}
	return tx, nil
}
func (tx *transaction) enter() error {
	tx.mu.Lock()
	defer tx.mu.Unlock()
	if tx.closed {
		return ErrClosed
	}
	if tx.busy {
		return ErrConcurrent
	}
	tx.busy = true
	return nil
}
func (tx *transaction) leave() { tx.mu.Lock(); tx.busy = false; tx.mu.Unlock() }
func (tx *transaction) poison(err error) {
	if err != nil {
		tx.mu.Lock()
		tx.poisoned = errors.Join(tx.poisoned, err)
		tx.mu.Unlock()
	}
}
func (i *Integration) stage(ctx context.Context, inv *commands.Invocation, batch Batch) (err error) {
	tx, err := i.transaction(ctx, inv)
	if err != nil {
		return err
	}
	if err = tx.enter(); err != nil {
		tx.poison(err)
		return err
	}
	defer tx.leave()
	defer func() { tx.poison(err) }()
	frame, err := i.frameFor(ctx, inv)
	if err != nil {
		return err
	}
	if tx.boundToDifferentFrame(frame) {
		return ErrMismatch
	}
	return i.stageBatch(ctx, inv, tx, frame, batch)
}

func (tx *transaction) boundToDifferentFrame(frame *commandFrame) bool {
	return tx.bound && (tx.coordinates != frame.coordinates || tx.actor != frame.actor)
}

func (i *Integration) stageBatch(ctx context.Context, inv *commands.Invocation, tx *transaction, frame *commandFrame, batch Batch) error {
	// Preflight the complete enrollment before connection, scope reads or staging.
	if err := i.preflightEntries(batch.Entries); err != nil {
		return err
	}
	if stop, err := i.resolveExplicitScopes(ctx, frame, batch.Scopes); stop {
		return err
	}
	if len(batch.Entries) == 0 && len(batch.Scopes) == 0 {
		return nil
	}
	return i.stageWithScopes(ctx, inv, tx, frame, batch)
}

func (i *Integration) preflightEntries(entries []Entry) error {
	for _, entry := range entries {
		if err := i.preflight(EventValue{entry: entry, explicit: true}); err != nil {
			return err
		}
	}
	return nil
}

func (i *Integration) resolveExplicitScopes(ctx context.Context, frame *commandFrame, scopes []LabeledScope) (bool, error) {
	for index, scope := range scopes {
		if err := validateScope(scope); err != nil {
			return true, err
		}
		if scope.Expectation.Kind != Resolve {
			continue
		}
		if isNil(i.options.Concurrency) {
			return true, ErrUnsupported
		}
		resolved, err := i.options.Concurrency.ResolveScope(frame.context(ctx), ScopeRequest{Coordinates: frame.coordinates, Filter: scope.Filter})
		if err != nil {
			return true, err
		}
		resolved.Label = scope.Label
		scopes[index] = resolved
	}
	return false, nil
}

func (i *Integration) stageWithScopes(ctx context.Context, inv *commands.Invocation, tx *transaction, frame *commandFrame, batch Batch) error {
	scopes, stop, err := i.addDefaultScopes(ctx, frame, batch)
	if stop {
		return err
	}
	scopes, unique, stop, err := tx.pendingScopes(scopes)
	if stop {
		return err
	}
	batch.Scopes = scopes
	if err = i.bind(ctx, tx, frame); err != nil {
		return err
	}
	if err = inv.Execution().Check(ctx); err != nil {
		return err
	}
	if err = tx.participant.Stage(frame.context(ctx), batch); err != nil {
		return err
	}
	for label, scope := range unique {
		tx.scopes[label] = scope
	}
	return nil
}

func (i *Integration) addDefaultScopes(ctx context.Context, frame *commandFrame, batch Batch) ([]LabeledScope, bool, error) {
	if !frame.usesDefaultScopes() {
		return batch.Scopes, false, nil
	}
	if isNil(i.options.Concurrency) {
		return nil, true, ErrUnsupported
	}
	for _, entry := range batch.Entries {
		if hasScopeLabel(batch.Scopes, string(entry.Source)) {
			continue
		}
		scope, err := i.defaultScope(ctx, frame, entry)
		if err != nil {
			return nil, true, err
		}
		batch.Scopes = append(batch.Scopes, scope)
	}
	return batch.Scopes, false, nil
}

func (frame *commandFrame) usesDefaultScopes() bool {
	return frame.options.ConcurrencySourceType || frame.options.ConcurrencyStreamType || frame.options.ConcurrencyStreamID
}

func hasScopeLabel(scopes []LabeledScope, label string) bool {
	for _, scope := range scopes {
		if scope.Label == label {
			return true
		}
	}
	return false
}

func (i *Integration) defaultScope(ctx context.Context, frame *commandFrame, entry Entry) (LabeledScope, error) {
	filter := frame.defaultScopeFilter(entry)
	cacheKey := string(entry.Source) + "\x00" + filter.Route.SourceType + "\x00" + filter.Route.StreamType + "\x00" + filter.Route.StreamID
	scope, found := frame.scopes[cacheKey]
	if !found {
		var err error
		scope, err = i.options.Concurrency.ResolveScope(frame.context(ctx), ScopeRequest{Coordinates: frame.coordinates, Filter: filter})
		if err != nil {
			return scope, err
		}
		frame.scopes[cacheKey] = scope
	}
	return scope, nil
}

func (frame *commandFrame) defaultScopeFilter(entry Entry) Filter {
	filter := Filter{Source: entry.Source}
	if frame.options.ConcurrencySourceType {
		filter.Route.SourceType = entry.Route.SourceType
	}
	if frame.options.ConcurrencyStreamType {
		filter.Route.StreamType = entry.Route.StreamType
	}
	if frame.options.ConcurrencyStreamID {
		filter.Route.StreamID = entry.Route.StreamID
	}
	return filter
}

func (tx *transaction) pendingScopes(batchScopes []LabeledScope) ([]LabeledScope, map[string]LabeledScope, bool, error) {
	// Keep only scope diagnostics, never event payloads. Repeated identical checks
	// are enrolled once; incompatible source boundaries fail before any append.
	unique := map[string]LabeledScope{}
	var scopes []LabeledScope
	for _, scope := range batchScopes {
		if err := validateScope(scope); err != nil {
			return nil, nil, true, err
		}
		if prior, found := tx.priorScope(unique, scope.Label); found {
			if !reflect.DeepEqual(prior, scope) {
				return nil, nil, true, ErrMismatch
			}
			continue
		}
		unique[scope.Label] = scope
		scopes = append(scopes, scope)
	}
	return scopes, unique, false, nil
}

func (tx *transaction) priorScope(unique map[string]LabeledScope, label string) (LabeledScope, bool) {
	if prior, found := tx.scopes[label]; found {
		return prior, true
	}
	prior, found := unique[label]
	return prior, found
}

func (i *Integration) complete(ctx context.Context, inv *commands.Invocation, result commands.Result[any]) (commands.CompletionReport, error) {
	tx, err := i.transaction(ctx, inv)
	if err != nil {
		return commands.CompletionReport{}, err
	}
	return i.finish(ctx, inv, tx, result.IsSuccess())
}
func (i *Integration) finish(ctx context.Context, inv *commands.Invocation, tx *transaction, success bool) (commands.CompletionReport, error) {
	tx.mu.Lock()
	if tx.closed {
		report, err := tx.result.Report, errors.Join(tx.failure, tx.poisoned)
		tx.mu.Unlock()
		return report, err
	}
	if tx.busy {
		tx.mu.Unlock()
		return commands.CompletionReport{Disposition: commands.OutcomeUnknown}, ErrConcurrent
	}
	tx.closed = true
	tx.result.Report.Disposition = commands.OutcomeUnknown
	stop := tx.unsubscribe
	tx.unsubscribe = nil
	tx.mu.Unlock()
	if stop != nil {
		stop()
	}
	tx.mu.Lock()
	poison, immediate := tx.poisoned, tx.immediate
	tx.mu.Unlock()
	result, err := i.finishOwner(ctx, inv, tx, success, poison)
	failure := errors.Join(poison, err)
	if success && poison == nil {
		failure = result.Failure(inv.CommandContext().Command(), err)
	}
	result.Report = mergeObserved(result.Report, immediate)
	failure = reportNoWorkFailure(ctx, inv, result.Report, failure)
	i.logUncertainOutcome(ctx, inv, tx, result.Report)
	tx.mu.Lock()
	tx.result, tx.failure = result, failure
	tx.mu.Unlock()
	return result.Report, failure
}

func (i *Integration) finishOwner(ctx context.Context, inv *commands.Invocation, tx *transaction, success bool, poison error) (CommitResult, error) {
	result := CommitResult{}
	var err error
	if !success || poison != nil {
		if tx.owner != nil {
			result.Report.Disposition = commands.NotCommitted
			err = tx.owner.Rollback()
		}
	} else if tx.owner != nil {
		frame, frameErr := i.frameFor(ctx, inv)
		if frameErr != nil {
			result.Report.Disposition = commands.NotCommitted
			err = errors.Join(frameErr, tx.owner.Rollback())
		} else {
			// The factory/SDK owns the only production event buffer and single commit.
			result, err = tx.owner.Commit(frame.context(ctx))
		}
	}
	return result, err
}

func reportNoWorkFailure(ctx context.Context, inv *commands.Invocation, report commands.CompletionReport, failure error) error {
	if failure != nil && report.Disposition == commands.NoPersistedWork {
		// Explicit no-work evidence prevents Arc from treating an errored terminal
		// callback with no observation as an uncertain persistence attempt.
		return errors.Join(failure, commands.ReportCommit(ctx, inv, report))
	}
	return failure
}

func (i *Integration) logUncertainOutcome(ctx context.Context, inv *commands.Invocation, tx *transaction, report commands.CompletionReport) {
	logger := i.options.Logger
	if logger == nil {
		return
	}
	if report.Disposition == commands.OutcomeUnknown || report.Disposition == commands.MixedCommit {
		logger.ErrorContext(ctx, "Chronicle outcome unknown; reconcile before resubmission", "correlationId", inv.CommandContext().CorrelationID(), "store", tx.coordinates.Store, "namespace", tx.coordinates.Namespace, "sequence", tx.coordinates.Sequence)
	}
}
