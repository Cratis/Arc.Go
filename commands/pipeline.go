// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package commands

import (
	"context"
	"errors"
	"log/slog"
	"reflect"
	"slices"
	"time"

	"github.com/cratis/arc.go/authorization"
	"github.com/cratis/arc.go/correlation"
	"github.com/cratis/arc.go/execution"
	"github.com/cratis/arc.go/identity"
	boundary "github.com/cratis/arc.go/internal/pipeline"
	"github.com/cratis/arc.go/observability"
	"github.com/cratis/arc.go/serialization"
	"github.com/cratis/arc.go/tenancy"
	"github.com/cratis/arc.go/validation"
	di "github.com/cratis/fundamentals.go/dependencyinjection"
)

// PipelineOptions configures borrowed shared collaborators. Nil authorization
// compiles declarations (never bypasses them); nil validation enables model/tag rules.
// OpenResources and ScopeFactory are mutually exclusive. Cleanup is cooperative.
type PipelineOptions struct {
	// Diagnostics is borrowed, bounded backend recording; nil disables it.
	Diagnostics            *observability.Recorder
	OpenResources          execution.OpenResources
	ScopeFactory           di.ScopeFactory
	DependencyCatalog      di.Catalog
	Authorization          *authorization.Evaluator
	Validation             *validation.Graph
	Membership             tenancy.Membership
	RequireTenant          bool
	Clock                  func() time.Time
	CleanupTimeout         time.Duration
	Operations             OperationOptions
	ExposeExceptionDetails bool
	Logger                 *slog.Logger
}

// ExecuteOptions supplies zero or one caller allowance; command floors still apply.
type ExecuteOptions struct{ AllowedSeverity *validation.Severity }

// Pipeline is the public substitution boundary for backend command execution.
type Pipeline interface {
	Lookup(string) (Registration, bool)
	LookupCommand(any) (Registration, error)
	Execute(context.Context, any, ...ExecuteOptions) (Result[any], error)
	Validate(context.Context, any, ...ExecuteOptions) (Result[NoResponse], error)
	ExecuteScoped(context.Context, *execution.Scope, any, ...ExecuteOptions) (Result[any], error)
	ValidateScoped(context.Context, *execution.Scope, any, ...ExecuteOptions) (Result[NoResponse], error)
}
type pipeline struct {
	options      PipelineOptions
	byType       map[reflect.Type]Registration
	byName       map[string]Registration
	providers    []extension[ContextValuesProvider]
	keys         []extension[KeyResolver]
	filters      []extension[Filter]
	authFilters  []extension[AuthorizationFilter]
	responses    []extension[ResponseValueHandler]
	participants []extension[ExecutionScope]
	terminal     []extension[DeferredCommitParticipant]
	admissions   []ReturnAdmission
	models       map[reflect.Type]readModelProvider
	operations   map[reflect.Type]operationAdapter
	// decisionProviders is the frozen set certified by AddDecisionProvider.
	decisionProviders map[*DecisionProvider]struct{}
}

func (p *pipeline) Lookup(name string) (Registration, bool) { r, ok := p.byName[name]; return r, ok }
func (p *pipeline) LookupCommand(command any) (Registration, error) {
	if nilValue(command) {
		return Registration{}, ErrInvalidRegistration
	}
	r, ok := p.byType[reflect.TypeOf(command)]
	if !ok {
		return Registration{}, ErrMissingHandler
	}
	return r, nil
}
func (p *pipeline) Execute(ctx context.Context, command any, options ...ExecuteOptions) (Result[any], error) {
	return p.run(ctx, commandRun{command: command, options: options})
}
func (p *pipeline) Validate(ctx context.Context, command any, options ...ExecuteOptions) (Result[NoResponse], error) {
	result, err := p.run(ctx, commandRun{command: command, validationOnly: true, options: options})
	return NewResult(result.Details(), serialization.Optional[NoResponse]{}), err
}
func (p *pipeline) ExecuteScoped(ctx context.Context, scope *execution.Scope, command any, options ...ExecuteOptions) (result Result[any], err error) {
	ctx, attempt := beginDiagnostics(ctx, p, command, false)
	defer func() { finishDiagnostics(attempt, ctx, result, err) }()
	if bound := operationBoundaryFor(ctx, p); bound != nil {
		child, _ := p.LookupCommand(command)
		if bound.frame.registration.operations || child.operations {
			return bound.run(ctx, scope, command, false, options)
		}
	}
	if scope == nil {
		return FromError[any](contextID(ctx), execution.ErrInvalidScope), execution.ErrInvalidScope
	}
	if ctx == nil {
		attempt = nil // The rejecting run boundary owns a nil-context attempt.
	}
	return p.run(ctx, commandRun{borrowed: scope, command: command, options: options})
}
func (p *pipeline) ValidateScoped(ctx context.Context, scope *execution.Scope, command any, options ...ExecuteOptions) (result Result[NoResponse], err error) {
	ctx, attempt := beginDiagnostics(ctx, p, command, true)
	defer func() { finishDiagnostics(attempt, ctx, result, err) }()
	if bound := operationBoundaryFor(ctx, p); bound != nil {
		child, _ := p.LookupCommand(command)
		if bound.frame.registration.operations || child.operations {
			result, err := bound.run(ctx, scope, command, true, options)
			return NewResult(result.Details(), serialization.Optional[NoResponse]{}), err
		}
	}
	if scope == nil {
		return FromError[NoResponse](contextID(ctx), execution.ErrInvalidScope), execution.ErrInvalidScope
	}
	if ctx == nil {
		attempt = nil
	}
	untyped, err := p.run(ctx, commandRun{borrowed: scope, command: command, validationOnly: true, options: options})
	return NewResult(untyped.Details(), serialization.Optional[NoResponse]{}), err
}

// Execute checks a known response contract before application code. Unknown
// contracts are checked against the actual response after execution; a mismatch
// returns ErrResponseType and a failed envelope with no response.
func Execute[R any](ctx context.Context, p Pipeline, command any, options ...ExecuteOptions) (output Result[R], outputErr error) {
	if nilValue(p) {
		return FromError[R](contextID(ctx), ErrInvalidRegistration), ErrInvalidRegistration
	}
	ctx, attempt := beginDiagnostics(ctx, p, command, false)
	defer func() { finishDiagnostics(attempt, ctx, output, outputErr) }()
	if bound := operationRedirect(ctx, p, command); bound != nil {
		result, err := bound.run(ctx, bound.scope, command, false, options)
		return NewResult(result.Details(), serialization.Optional[R]{}), err
	}
	if err := checkResponseContract[R](p, command); err != nil {
		if bound, ok := p.(*boundPipeline); ok {
			bound.record(FromError[any](contextID(ctx), err), err)
		}
		return FromError[R](contextID(ctx), err), err
	}
	if ctx == nil {
		attempt = nil // No context token can cross dispatch; the callee owns rejection.
	}
	result, err := p.Execute(ctx, command, options...)
	return typedCommandResult[R](result, err)
}

// operationRedirect returns the active operation boundary when either the running
// or the child command participates in operations.
func operationRedirect(ctx context.Context, p Pipeline, command any) *boundPipeline {
	bound := operationBoundaryFor(ctx, p)
	if bound == nil {
		return nil
	}
	child, _ := bound.pipeline.LookupCommand(command)
	if bound.frame.registration.operations || child.operations {
		return bound
	}
	return nil
}

func checkResponseContract[R any](p Pipeline, command any) error {
	registration, err := p.LookupCommand(command)
	if err != nil {
		return err
	}
	if registration.responseKind == ResponseValue && !registration.responseType.AssignableTo(reflect.TypeFor[R]()) {
		return ErrResponseType
	}
	return nil
}

func typedCommandResult[R any](result Result[any], err error) (Result[R], error) {
	var response serialization.Optional[R]
	value, ok := result.Response()
	if !ok {
		return NewResult(result.Details(), response), err
	}
	typed, ok := value.(R)
	if !ok {
		err = errors.Join(err, ErrResponseType)
		return Merge(NewResult(result.Details(), response), FromError[NoResponse](result.Details().CorrelationID, ErrResponseType)), withCompletionError(err, result.Completion())
	}
	return NewResult(result.Details(), serialization.Some(typed)), err
}

func contextID(ctx context.Context) correlation.ID {
	if ctx == nil {
		return correlation.ID{}
	}
	return correlation.FromContext(ctx)
}

type frame struct {
	pipeline        *pipeline
	registration    Registration
	ctx             context.Context
	scope           *execution.Scope
	snapshot        CommandContext
	prepared        authorization.Prepared
	policy          validation.Policy
	result          Result[any]
	err             error
	owner           *executionState
	parent          *frame
	parentContext   CommandContext
	operations      *operationJournal
	operationPhase  OperationFailureSource
	operationCommit OperationCommitParticipant
	state           map[*stateIdentity]any // guarded by owner.mu
	ended           bool                   // guarded by owner.mu
	// Nested fragments are guarded by owner.mu, independently for each frame.
	nested    Result[NoResponse]
	nestedErr error
	nestedSet bool
}

// commandRun is one dispatch: a borrowed scope (nil opens an owned one), the
// command, validation-only mode, the parent frame for nested commands and options.
type commandRun struct {
	borrowed       *execution.Scope
	command        any
	validationOnly bool
	parent         *frame
	options        []ExecuteOptions
}

func (p *pipeline) run(ctx context.Context, in commandRun) (result Result[any], err error) {
	ctx, attempt := beginDiagnostics(ctx, p, in.command, in.validationOnly)
	defer func() { finishDiagnostics(attempt, ctx, result, err) }()
	registration, err := p.LookupCommand(in.command)
	if bound := p.reenteredBoundary(ctx, in.parent, registration); bound != nil {
		return bound.run(ctx, bound.scope, in.command, in.validationOnly, in.options)
	}
	ctx = boundary.ClearDiagnostics(ctx)
	policy, allowed, err := runPolicy(ctx, in, registration, err)
	if err != nil {
		return FromError[any](contextID(ctx), err), err
	}
	ctx, id, received, err := p.receive(ctx)
	if err != nil {
		return FromError[any](id, err), err
	}
	prepared, err := p.options.Authorization.Prepare(ctx, authorization.Target{Kind: authorization.Command, Identity: registration.descriptor.Type.Identity()})
	if err != nil {
		return FromError[any](id, err), err
	}
	principal, _ := identity.PrincipalFrom(ctx)
	tenant, _ := tenancy.TenantFrom(ctx)
	if err := p.requireTenant(tenant); err != nil {
		return Merge(FromError[any](id, err), Unauthorized(id, "tenant required")), err
	}
	f := &frame{pipeline: p, registration: registration, ctx: ctx, prepared: prepared, policy: policy, parent: in.parent,
		snapshot: CommandContext{descriptor: registration.Descriptor(), command: in.command, correlation: id, received: received.Round(0).UTC(), principal: principal, tenant: tenant, values: ContextValues{entries: make(map[string]any)}, allowed: allowed, validationOnly: in.validationOnly}, result: NewResult(Details{CorrelationID: id, Authorized: true}, serialization.Optional[any]{})}
	f.attach()
	defer f.detach()
	return p.runFrame(ctx, f, in.borrowed)
}

// reenteredBoundary returns the callback boundary a top-level dispatch must re-enter
// when either command participates in operations.
func (p *pipeline) reenteredBoundary(ctx context.Context, parent *frame, registration Registration) *boundPipeline {
	if parent != nil || ctx == nil {
		return nil
	}
	bound, ok := ctx.Value(callbackBoundaryKey{}).(*boundPipeline)
	if !ok || bound.pipeline != p {
		return nil
	}
	if bound.frame.registration.operations || registration.operations {
		return bound
	}
	return nil
}

func runPolicy(ctx context.Context, in commandRun, registration Registration, lookupErr error) (validation.Policy, *validation.Severity, error) {
	err := lookupErr
	if err == nil && invalidRunInput(ctx, in.options) {
		err = ErrInvalidRegistration
	}
	allowed := allowedSeverity(in.options)
	policy, policyErr := validation.NewPolicy(validation.SeverityOptions{Allowed: allowed, BlockOn: registration.descriptor.BlockOnValidationSeverity})
	return policy, allowed, errors.Join(err, policyErr)
}

func invalidRunInput(ctx context.Context, options []ExecuteOptions) bool {
	return ctx == nil || len(options) > 1
}

func allowedSeverity(options []ExecuteOptions) *validation.Severity {
	if len(options) != 1 || options[0].AllowedSeverity == nil {
		return nil
	}
	value := *options[0].AllowedSeverity
	return &value
}

// receive resolves correlation and receipt. A resolution failure reports the
// context's own correlation identifier.
func (p *pipeline) receive(ctx context.Context) (context.Context, correlation.ID, time.Time, error) {
	id, err := correlation.Resolve(ctx, "")
	if err != nil {
		return ctx, contextID(ctx), time.Time{}, err
	}
	ctx = correlation.WithID(ctx, id)
	clock := p.options.Clock
	if clock == nil {
		clock = time.Now
	}
	ctx, received, err := boundary.Receipt(ctx, clock)
	return ctx, id, received, err
}

func (p *pipeline) requireTenant(tenant tenancy.ID) error {
	if !p.options.RequireTenant {
		return nil
	}
	return tenancy.Require(tenant)
}

func (f *frame) attach() {
	parent := f.parent
	if parent == nil {
		f.owner = &executionState{top: f}
		return
	}
	f.owner = parent.owner
	f.parentContext = parent.snapshot
	if current, ok := ContextFrom(f.ctx); ok {
		f.parentContext = current
	}
	f.parentContext.values = f.parentContext.Values()
	f.owner.mu.Lock()
	f.owner.top = f
	f.owner.mu.Unlock()
}

func (f *frame) detach() {
	f.owner.mu.Lock()
	f.ended, f.state = true, nil
	if f.parent == nil {
		f.owner.closed, f.owner.values, f.owner.top = true, nil, nil
	} else {
		f.owner.top = f.parent
	}
	f.owner.mu.Unlock()
}

func (p *pipeline) runFrame(ctx context.Context, f *frame, borrowed *execution.Scope) (Result[any], error) {
	scope, owned, err := p.frameScope(ctx, borrowed)
	if err != nil {
		f.fail(err, false)
		return f.final(), f.err
	}
	err = scope.Use(ctx, func(_ context.Context, view *execution.Scope) error {
		f.scope = view
		f.execute()
		return nil
	})
	f.fail(err, false)
	f.mergeNested()
	if owned {
		f.fail(closeOwnedScope(ctx, scope, p.options.CleanupTimeout), false)
	}
	return f.final(), withCompletionError(f.err, f.completionReport())
}

// frameScope opens an owned scope, or checks a borrowed scope's owner admission.
func (p *pipeline) frameScope(ctx context.Context, borrowed *execution.Scope) (*execution.Scope, bool, error) {
	if borrowed == nil {
		scope, err := execution.OpenScope(ctx, p.options.OpenResources)
		return scope, true, err
	}
	return borrowed, false, p.checkScopeOwner(ctx, borrowed)
}

func (p *pipeline) checkScopeOwner(ctx context.Context, scope *execution.Scope) error {
	if p.options.ScopeFactory == nil {
		return nil
	}
	owner, ok := p.options.ScopeFactory.(di.ScopeOwner)
	if !ok {
		return execution.ErrScopeOwner
	}
	return scope.CheckOwner(ctx, owner)
}

func closeOwnedScope(ctx context.Context, scope *execution.Scope, budget time.Duration) error {
	cleanup, cancel, err := boundary.CleanupContext(ctx, budget)
	if err != nil {
		return err
	}
	err = scope.Close(cleanup)
	cancel() // Explicit: an abnormal Close exit leaves cleanup live until its deadline.
	return err
}

func (f *frame) final() Result[any] {
	response := serialization.Optional[any]{}
	if f.snapshot.hasResponse {
		response = serialization.Some(f.snapshot.response)
	}
	details := f.result.Details()
	details.Completion = f.completionReport()
	if f.operations != nil {
		details.operations = &operationObservations{summary: f.operations.summary, outcomes: f.operations.outcomes}
	}
	return NewResult(details, response)
}
func (f *frame) merge(fragment Result[NoResponse], filter bool) {
	d := fragment.Details()
	if slices.ContainsFunc(d.ValidationResults, invalidSeverity) {
		f.fail(validation.ErrInvalidSeverity, false)
		return
	}
	if filter {
		d.ValidationResults = f.policy.Filter(d.ValidationResults)
	}
	if !f.pipeline.options.ExposeExceptionDetails {
		redactExceptions(&d)
	}
	f.result = Merge(f.result, NewResult(d, serialization.Optional[NoResponse]{}))
	f.captureOperationFailure()
}

func invalidSeverity(finding validation.Result) bool {
	return finding.Severity < validation.Unknown || finding.Severity > validation.Error
}

// redactExceptions replaces exception messages in place and drops the stack trace.
func redactExceptions(d *Details) {
	if len(d.ExceptionMessages) == 0 {
		return
	}
	for i := range d.ExceptionMessages {
		d.ExceptionMessages[i] = boundary.InternalErrorMessage
	}
	d.ExceptionStackTrace = ""
}

func (f *frame) fail(err error, filter bool) {
	if err == nil {
		return
	}
	// Classify unconditionally: it calls application-defined error methods.
	failure := boundary.Classify(err)
	if filter && nonblockingFindings(failure, f.policy) {
		// Nonblocking findings are not a failure, even when delivered as an error.
		return
	}
	f.err = errors.Join(f.err, err)
	f.merge(f.failureFragment(err), filter)
	if f.result.IsSuccess() {
		// An unclassified/empty failure must never produce success with an error.
		f.fail(ErrInvalidPreparation, false)
	}
	if logger := f.pipeline.options.Logger; logger != nil {
		logger.ErrorContext(f.ctx, "Command callback failed", "command", f.registration.descriptor.Type.Identity(), "correlationId", f.snapshot.correlation, "error", err)
	}
}

func nonblockingFindings(failure boundary.Failure, policy validation.Policy) bool {
	return len(failure.Findings) > 0 && len(failure.Exceptions) == 0 && len(policy.Filter(failure.Findings)) == 0
}

func (f *frame) failureFragment(err error) Result[NoResponse] {
	fragment := FromError[NoResponse](f.snapshot.correlation, err)
	if !f.pipeline.options.ExposeExceptionDetails {
		return fragment
	}
	d := fragment.Details()
	d.ExceptionMessages = nil
	for _, exception := range boundary.Classify(err).Exceptions {
		if errors.Is(exception, authorization.ErrDenied) {
			continue
		}
		d.ExceptionMessages = append(d.ExceptionMessages, exception.Error())
		d.ExceptionStackTrace += panicStack(exception)
	}
	return NewResult(d, serialization.Optional[NoResponse]{})
}

func panicStack(exception error) string {
	var panicErr *execution.PanicError
	if errors.As(exception, &panicErr) {
		return string(panicErr.Stack)
	}
	return ""
}

func (f *frame) call(call func(context.Context, *Invocation) error) error {
	return f.callWith(f.ctx, call)
}
func (f *frame) callWith(ctx context.Context, call func(context.Context, *Invocation) error) error {
	return f.scope.Use(ctx, func(ctx context.Context, view *execution.Scope) (err error) {
		snapshot := f.snapshot
		snapshot.values = snapshot.Values()
		inv := &Invocation{active: true, snapshot: snapshot, scope: view}
		inv.owner = &Execution{state: f.owner, frame: f, invocation: inv}
		inv.bound = &boundPipeline{pipeline: f.pipeline, frame: f, invocation: inv, scope: view}
		f.owner.mu.Lock()
		attemptsBefore := f.owner.operationAttempts
		f.owner.mu.Unlock()
		defer func() {
			err = errors.Join(err, inv.bound.expire())
			f.owner.mu.Lock()
			newAttempts := f.owner.operationAttempts != attemptsBefore
			f.owner.mu.Unlock()
			if newAttempts {
				err = errors.Join(err, ErrInvalidOperation)
			}
			inv.mu.Lock()
			inv.active = false
			f.snapshot.values = inv.snapshot.Values()
			inv.mu.Unlock()
		}()
		ctx = context.WithValue(ctx, commandContextKey{}, snapshot)
		ctx = context.WithValue(ctx, callbackBoundaryKey{}, inv.bound)
		return boundary.Call(ctx, func(ctx context.Context) error { return call(ctx, inv) })
	})
}
func activate[T any](f *frame, entry extension[T]) (value T, err error) {
	err = f.call(func(ctx context.Context, inv *Invocation) error {
		var err error
		value, err = entry.factory(ctx, inv.Scope())
		return err
	})
	if err == nil && nilValue(value) {
		err = ErrInvalidRegistration
	}
	return value, err
}

// participantSet holds the execution scopes and terminal participant that began,
// so completion runs exactly for what was entered.
type participantSet struct {
	entered  []ExecutionScope
	terminal DeferredCommitParticipant
}

func (f *frame) execute() {
	if f.registration.operations && !operationScopesCompatible(f.pipeline.participants, f.pipeline.terminal) {
		f.fail(ErrInvalidOperation, false)
		return
	}
	f.contextValues()
	if !f.result.IsSuccess() {
		return
	}
	parts := &participantSet{}
	if !f.registration.operations {
		f.beginParticipants(parts)
	}
	defer f.completeParticipants(parts)
	if !f.admit() || f.snapshot.validationOnly {
		return
	}
	if f.beginOperationParticipants(parts) {
		f.handle()
	}
}

// beginOperationParticipants begins participants after admission for operation
// commands, reporting whether Handle may run.
func (f *frame) beginOperationParticipants(parts *participantSet) bool {
	if !f.registration.operations {
		return true
	}
	f.beginParticipants(parts)
	return f.result.IsSuccess()
}

func (f *frame) beginParticipants(parts *participantSet) {
	if f.snapshot.validationOnly || f.parent != nil {
		return
	}
	f.beginTerminal(parts)
	f.beginScopes(parts)
}

func (f *frame) beginTerminal(parts *participantSet) {
	if len(f.pipeline.terminal) == 0 {
		return
	}
	candidate, err := activate(f, f.pipeline.terminal[0])
	f.fail(err, false)
	if err != nil {
		return
	}
	parts.terminal = candidate
	if f.registration.operations {
		f.operationCommit = candidate.(OperationCommitParticipant)
	}
	f.fail(f.call(parts.terminal.Begin), false)
}

func (f *frame) beginScopes(parts *participantSet) {
	for _, entry := range f.pipeline.participants {
		if !f.result.IsSuccess() {
			return
		}
		participant, err := activate(f, entry)
		f.fail(err, false)
		if err != nil {
			return
		}
		parts.entered = append(parts.entered, participant)
		f.fail(f.call(participant.Begin), false)
		if !f.result.IsSuccess() {
			return
		}
	}
}

// completeParticipants completes entered scopes in reverse order, then the terminal
// participant. Only the top-level frame of a non-validation execution completes.
func (f *frame) completeParticipants(parts *participantSet) {
	if f.parent != nil {
		return
	}
	f.mergeNested()
	if f.snapshot.validationOnly {
		return
	}
	// Completion observes cancellation before getting its live cleanup context.
	f.operationPhase = FailureScopeCompletion
	f.fail(f.ctx.Err(), false)
	f.captureOperationFailure()
	defer f.recoverOperations()
	cleanup, cancel, err := boundary.CleanupContext(f.ctx, f.pipeline.options.CleanupTimeout)
	if err != nil {
		f.fail(err, false)
		return
	}
	defer cancel()
	for i := len(parts.entered) - 1; i >= 0; i-- {
		f.completeScope(cleanup, parts.entered[i])
	}
	if !nilValue(parts.terminal) {
		f.fail(f.ctx.Err(), false)
		f.completeTerminal(cleanup, parts.terminal)
		f.mergeNested()
		f.captureOperationFailure()
	}
}

func (f *frame) completeScope(cleanup context.Context, participant ExecutionScope) {
	var fragment Result[NoResponse]
	err := f.callWith(cleanup, func(ctx context.Context, inv *Invocation) error {
		var err error
		fragment, err = participant.Complete(ctx, inv, f.final())
		return err
	})
	if err == nil {
		f.merge(fragment, false)
	}
	f.fail(err, false)
	f.mergeNested()
	f.captureOperationFailure()
}

// admit runs membership, authorization, filters and validation, reporting whether
// the frame is still successful.
func (f *frame) admit() bool {
	if !f.result.IsSuccess() {
		return false
	}
	return f.checkMembership() && f.authorize() && f.runAuthorizationFilters() && f.runFilters() && f.validated()
}

func (f *frame) checkMembership() bool {
	if f.pipeline.options.Membership == nil {
		return true
	}
	allowed := false
	err := f.call(func(ctx context.Context, _ *Invocation) error {
		var err error
		allowed, err = f.pipeline.options.Membership.Authorize(ctx, f.snapshot.principal, f.snapshot.tenant)
		return err
	})
	if !allowed || err != nil {
		f.merge(Unauthorized(f.snapshot.correlation, "tenant membership required"), false)
	}
	f.fail(err, false)
	return f.result.IsSuccess()
}

func (f *frame) authorize() bool {
	var decision authorization.Decision
	err := f.call(func(ctx context.Context, inv *Invocation) error {
		var err error
		decision, err = f.prepared.EvaluateScoped(ctx, inv.Scope(), f.snapshot.command)
		return err
	})
	if !decision.IsAllowed() || err != nil {
		f.merge(Unauthorized(f.snapshot.correlation, decision.Reason()), false)
	}
	f.fail(err, false)
	return f.result.IsSuccess()
}

func (f *frame) runAuthorizationFilters() bool {
	for _, entry := range f.pipeline.authFilters {
		filter, err := activate(f, entry)
		f.fail(err, false)
		if err != nil {
			return false
		}
		f.runFilter(filter)
		if !f.result.IsSuccess() {
			return false
		}
	}
	return true
}

func (f *frame) runFilters() bool {
	for _, entry := range f.pipeline.filters {
		filter, err := activate(f, entry)
		f.fail(err, true)
		if err != nil || !f.result.IsSuccess() {
			return false
		}
		f.runFilter(filter)
		if !f.result.IsSuccess() {
			return false
		}
	}
	return true
}

func (f *frame) validated() bool {
	f.validate()
	return f.result.IsSuccess()
}

func (f *frame) handle() {
	prepared, ok := f.prepareHandler()
	if !ok || !f.readyToHandle(prepared) {
		return
	}
	var output any
	err := f.call(func(ctx context.Context, inv *Invocation) error {
		var err error
		output, err = prepared.handle(ctx, inv)
		return err
	})
	f.fail(err, false)
	if err != nil {
		return
	}
	f.process(output)
}

// prepareHandler reports whether Handle may run after preparation and its control fragment.
func (f *frame) prepareHandler() (preparedCall, bool) {
	var prepared preparedCall
	err := f.call(func(ctx context.Context, inv *Invocation) error {
		var err error
		prepared, err = f.registration.adapter.prepare(ctx, inv, f.snapshot.command)
		return err
	})
	f.fail(err, true)
	if err != nil {
		if f.result.IsSuccess() {
			f.fail(ErrInvalidPreparation, false)
		}
		return prepared, false
	}
	if prepared.hasControl {
		f.merge(prepared.control, true)
	}
	return prepared, !prepared.stop && f.result.IsSuccess()
}

// readyToHandle refuses foreign, nil and expired decision reads before Handle's
// effects, then rechecks authorization and scope liveness.
func (f *frame) readyToHandle(prepared preparedCall) bool {
	f.fail(f.verifyProvided(prepared.payload, prepared.payloadEvidence), false)
	if !f.result.IsSuccess() {
		return false
	}
	err := f.prepared.Check(f.ctx)
	if err == nil {
		err = f.scope.CheckContext(f.ctx)
	}
	f.fail(err, false)
	return err == nil
}
func (f *frame) runFilter(filter Filter) {
	var fragment Result[NoResponse]
	err := f.call(func(ctx context.Context, inv *Invocation) error {
		var err error
		fragment, err = filter.OnExecution(ctx, inv)
		return err
	})
	if err == nil {
		f.merge(fragment, true)
	}
	f.fail(err, true)
}
func (f *frame) contextValues() {
	if !f.provideContextValues() {
		return
	}
	if _, exists := f.snapshot.values.Get(ResolvedKey); exists {
		return
	}
	if f.resolveKeyFromResolvers() {
		return
	}
	f.resolveCommandKey()
}

// provideContextValues merges provider values, reporting false after a failure.
func (f *frame) provideContextValues() bool {
	for _, entry := range f.pipeline.providers {
		values, err := f.provideValues(entry)
		if err != nil {
			return false
		}
		for name, value := range values.entries {
			f.snapshot.values.entries[name] = value
		}
	}
	return true
}

func (f *frame) provideValues(entry extension[ContextValuesProvider]) (ContextValues, error) {
	provider, err := activate(f, entry)
	f.fail(err, false)
	if err != nil {
		return ContextValues{}, err
	}
	var values ContextValues
	err = f.call(func(ctx context.Context, inv *Invocation) error {
		var err error
		values, err = provider.Provide(ctx, inv)
		return err
	})
	f.fail(err, false)
	return values, err
}

// resolveKeyFromResolvers reports true when a resolver failed or supplied the key.
func (f *frame) resolveKeyFromResolvers() bool {
	for _, entry := range f.pipeline.keys {
		key, exists, err := f.resolveKey(entry)
		if err != nil {
			return true
		}
		if usableKey(key, exists) {
			f.snapshot.values.entries["resolvedkey"] = key
			return true
		}
	}
	return false
}

func (f *frame) resolveKey(entry extension[KeyResolver]) (string, bool, error) {
	resolver, err := activate(f, entry)
	f.fail(err, false)
	if err != nil {
		return "", false, err
	}
	var key string
	var exists bool
	err = f.call(func(ctx context.Context, inv *Invocation) error {
		var err error
		key, exists, err = resolver.Resolve(ctx, inv)
		return err
	})
	f.fail(err, false)
	return key, exists, err
}

func (f *frame) resolveCommandKey() {
	var key string
	var exists bool
	err := f.call(func(context.Context, *Invocation) error {
		var err error
		key, exists, err = f.commandKey()
		return err
	})
	f.fail(err, false)
	if err == nil && usableKey(key, exists) {
		f.snapshot.values.entries["resolvedkey"] = key
	}
}

// commandKey prefers a non-empty KeyProvider key, then the registration's key function.
func (f *frame) commandKey() (string, bool, error) {
	if provider, ok := f.snapshot.command.(KeyProvider); ok {
		if key := provider.GetKey(); key != "" {
			return key, true, nil
		}
	}
	if f.registration.key == nil {
		return "", false, nil
	}
	return f.registration.key(f.snapshot.command)
}

func usableKey(key string, exists bool) bool { return exists && key != "" }
