// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package queries

import (
	"context"
	"errors"
	"log/slog"
	"reflect"
	"slices"
	"sync"
	"time"

	"github.com/cratis/arc.go/authorization"
	"github.com/cratis/arc.go/concepts"
	"github.com/cratis/arc.go/correlation"
	"github.com/cratis/arc.go/execution"
	"github.com/cratis/arc.go/identity"
	"github.com/cratis/arc.go/internal/localization"
	"github.com/cratis/arc.go/internal/logging"
	boundary "github.com/cratis/arc.go/internal/pipeline"
	"github.com/cratis/arc.go/metadata"
	"github.com/cratis/arc.go/observability"
	"github.com/cratis/arc.go/serialization"
	"github.com/cratis/arc.go/tenancy"
	"github.com/cratis/arc.go/validation"
	di "github.com/cratis/fundamentals.go/dependencyinjection"
)

// PipelineOptions configures borrowed collaborators. OpenResources and ScopeFactory
// are mutually exclusive. Nil authorization compiles declarations with an empty
// policy registry, never bypassing security. CleanupTimeout zero means 30 seconds.
// Resources must open cheaply/lazily; direct shared extensions must be concurrent-safe.
type PipelineOptions struct {
	// Diagnostics is borrowed, bounded backend recording; nil disables it.
	Diagnostics *observability.Recorder
	// EnableQueryHealth enables aggregate native-owner snapshots; disabled by default.
	EnableQueryHealth bool
	OpenResources     execution.OpenResources
	ScopeFactory      di.ScopeFactory
	DependencyCatalog di.Catalog
	Authorization     *authorization.Evaluator
	Validation        *validation.Graph
	Membership        tenancy.Membership
	RequireTenant     bool
	Clock             func() time.Time
	CleanupTimeout    time.Duration
	// ReservedRequestKeys are additional request keys the host reads, such as the configured
	// tenant query parameter. A caller-identity parameter may not use them, in any casing.
	ReservedRequestKeys []string
	// MaximumWait bounds observable waits; zero means five minutes.
	MaximumWait time.Duration
	// MaxObservations includes active and unjoined observations; zero means 1024.
	MaxObservations int
	// ObservationCleanupTimeout overrides CleanupTimeout for stream joining.
	// Zero retains CleanupTimeout; root hosting supplies its five-second close grace.
	ObservationCleanupTimeout time.Duration
	ExposeExceptionDetails    bool
	Logger                    *slog.Logger
}

// Pipeline is the public snapshot substitution boundary. Perform opens independent
// resources; PerformScoped borrows compatible scope admission, never closing it.
// Implementations are concurrent-safe when application callbacks are.
type Pipeline interface {
	Lookup(FullyQualifiedQueryName) (Registration, bool)
	Perform(context.Context, FullyQualifiedQueryName, Request) (Result[any], error)
	PerformScoped(context.Context, *execution.Scope, FullyQualifiedQueryName, Request) (Result[any], error)
}
type queryPipeline struct {
	options              PipelineOptions
	queries              map[FullyQualifiedQueryName]Registration
	filters              []filterEntry
	interceptors         []interceptorEntry
	guards               []guardEntry
	observationMu        sync.Mutex
	observations         map[*Observation]struct{}
	observationsStopping bool
	healthLabels         *observability.Recorder
}

// Build freezes complete registrations and validates declarations, output ownership,
// renderer keys and dependency manifests without activation. Failure leaves r editable.
func (r *Registry) Build(o PipelineOptions) (Pipeline, error) {
	if r == nil {
		return nil, ErrInvalidRegistration
	}
	if r.frozen {
		return nil, ErrFrozen
	}
	if !validPipelineOptions(o) {
		return nil, ErrInvalidRegistration
	}
	o = withPipelineDefaults(o)
	if err := o.Validation.CheckDependencies(o.DependencyCatalog); err != nil {
		return nil, err
	}
	o.Logger = logging.Sanitize(o.Logger)
	p := &queryPipeline{options: o, queries: map[FullyQualifiedQueryName]Registration{}, filters: slices.Clone(r.filters), interceptors: slices.Clone(r.interceptors), guards: slices.Clone(r.guards), observations: map[*Observation]struct{}{}}
	catalog := r.Catalog()
	if _, err := metadata.Resolve(catalog, metadata.DefaultOptions()); err != nil {
		return nil, err
	}
	if err := p.compile(r); err != nil {
		return nil, err
	}
	if err := p.resolveAuthorization(catalog); err != nil {
		return nil, err
	}
	p.registerQueryLabels()
	r.frozen = true
	return p, nil
}

func validPipelineOptions(o PipelineOptions) bool {
	return !negativePipelineLimits(o) && !conflictingResourceSources(o) && !nilPipelineCollaborators(o)
}

func negativePipelineLimits(o PipelineOptions) bool {
	return min(o.CleanupTimeout, o.MaximumWait, o.ObservationCleanupTimeout) < 0 || o.MaxObservations < 0
}

func conflictingResourceSources(o PipelineOptions) bool {
	return o.OpenResources != nil && o.ScopeFactory != nil
}

func nilPipelineCollaborators(o PipelineOptions) bool {
	return nilInterface(o.ScopeFactory) || nilInterface(o.DependencyCatalog) || nilInterface(o.Membership)
}

// nilInterface reports a non-nil interface holding a nil implementation.
func nilInterface(value any) bool { return value != nil && nilValue(value) }

func withPipelineDefaults(o PipelineOptions) PipelineOptions {
	if o.MaximumWait == 0 {
		o.MaximumWait = 5 * time.Minute
	}
	if o.MaxObservations == 0 {
		o.MaxObservations = 1024
	}
	if o.Clock == nil {
		o.Clock = time.Now
	}
	if o.ScopeFactory == nil {
		return o
	}
	o.OpenResources = execution.ResourcesFrom(o.ScopeFactory)
	if catalog, ok := o.ScopeFactory.(di.Catalog); ok && o.DependencyCatalog == nil {
		o.DependencyCatalog = catalog
	}
	return o
}

// dependencyKeys checks declared dependency manifests against the borrowed catalog.
type dependencyKeys struct{ catalog di.Catalog }

func (d dependencyKeys) validate(keys []di.Key) error {
	if len(keys) > 0 && d.catalog == nil {
		return ErrInvalidRegistration
	}
	for _, key := range keys {
		if key.Type() == nil || !d.catalog.Contains(key) {
			return &RegistrationError{Identity: key.String(), Kind: ErrInvalidRegistration}
		}
	}
	return nil
}

func (d dependencyKeys) validateEach(manifests ...[]di.Key) error {
	for _, keys := range manifests {
		if err := d.validate(keys); err != nil {
			return err
		}
	}
	return nil
}

// compile freezes registrations, then checks extension dependency manifests.
func (p *queryPipeline) compile(r *Registry) error {
	keys := dependencyKeys{catalog: p.options.DependencyCatalog}
	if err := p.compileRegistrations(r, keys); err != nil {
		return err
	}
	return p.validateExtensionKeys(r, keys)
}

func (p *queryPipeline) compileRegistrations(r *Registry, keys dependencyKeys) error {
	for _, q := range r.registrations {
		q, err := p.compileRegistration(r, q, keys)
		if err != nil {
			return err
		}
		name := FullyQualifiedQueryName(q.descriptor.Identity())
		if _, exists := p.queries[name]; exists {
			return ErrDuplicate
		}
		p.queries[name] = q
	}
	return nil
}

func (p *queryPipeline) compileRegistration(r *Registry, q Registration, keys dependencyKeys) (Registration, error) {
	q = withRegisteredRenderer(r, r.materialize(q))
	if err := q.checkHostKeys(p.options.ReservedRequestKeys); err != nil {
		return q, err
	}
	if !validModelShape(q.modelType, q.dataType) {
		return q, &RegistrationError{q.descriptor.Identity(), ErrResponseType}
	}
	if err := serialization.ValidateType(q.dataType); err != nil {
		return q, err
	}
	var err error
	q.collection, err = compileCollection(q.dataType, q.identity)
	if err != nil {
		return q, &RegistrationError{q.descriptor.Identity(), err}
	}
	return q, keys.validateEach(registrationKeys(q)...)
}

func withRegisteredRenderer(r *Registry, q Registration) Registration {
	if q.renderer != nil || q.page {
		return q
	}
	if entry, ok := r.renderers[q.emissionType]; ok {
		copy := entry
		q.renderer = &copy
		q.dataType = entry.dataType
	}
	return q
}

// registrationKeys lists manifests in validation order: query, validators, renderer.
func registrationKeys(q Registration) [][]di.Key {
	manifests := [][]di.Key{q.dependencies}
	for _, v := range q.validators {
		manifests = append(manifests, v.keys)
	}
	if q.renderer != nil {
		manifests = append(manifests, q.renderer.keys)
	}
	return manifests
}

// validateExtensionKeys checks renderers against the live registry map, then the
// filters, interceptors and guards the pipeline cloned.
func (p *queryPipeline) validateExtensionKeys(r *Registry, keys dependencyKeys) error {
	for _, entry := range r.renderers {
		if err := keys.validate(entry.keys); err != nil {
			return err
		}
	}
	var manifests [][]di.Key
	for _, entry := range p.filters {
		manifests = append(manifests, entry.keys)
	}
	for _, entry := range p.interceptors {
		manifests = append(manifests, entry.keys)
	}
	for _, entry := range p.guards {
		manifests = append(manifests, entry.keys)
	}
	return keys.validateEach(manifests...)
}

// resolveAuthorization compiles an empty policy registry when none is borrowed,
// never bypassing declarations.
func (p *queryPipeline) resolveAuthorization(catalog metadata.Catalog) error {
	if p.options.Authorization == nil {
		var registry authorization.Registry
		e, err := registry.Build(catalog, authorization.Options{})
		if err != nil {
			return err
		}
		p.options.Authorization = e
	} else if err := p.options.Authorization.CheckCatalog(catalog); err != nil {
		return err
	}
	return p.options.Authorization.CheckDependencies(catalog, p.options.DependencyCatalog)
}

func (p *queryPipeline) registerQueryLabels() {
	if p.options.Diagnostics != nil {
		p.options.Diagnostics.Register(p.queryNames())
	}
	if p.options.EnableQueryHealth {
		p.healthLabels, _ = observability.NewRecorder(observability.Options{})
		p.healthLabels.Register(p.queryNames())
	}
}

func (p *queryPipeline) queryNames() []string {
	names := make([]string, 0, len(p.queries))
	for name := range p.queries {
		names = append(names, string(name))
	}
	return names
}
func (p *queryPipeline) Lookup(name FullyQualifiedQueryName) (Registration, bool) {
	q, ok := p.queries[name]
	q.descriptor = copyDescriptor(q.descriptor)
	return q, ok
}

// Perform checks typed result compatibility before invoking application callbacks.
// Absence remains valid; incompatible known data contracts fail before admission.
func Perform[R any](ctx context.Context, p Pipeline, name FullyQualifiedQueryName, request Request) (output Result[R], outputErr error) {
	id := contextCorrelation(ctx)
	expose := exposesExceptionDetails(p)
	failure := func(err error) (Result[R], error) {
		return finalize(FromError[R](id, err), expose), err
	}
	if nilValue(p) {
		return failure(ErrInvalidRegistration)
	}
	ctx, attempt := beginDiagnostics(ctx, p, name, observability.SnapshotTransport, observability.Completed)
	defer func() { finishDiagnostics(attempt, ctx, output, outputErr) }()
	q, ok := p.Lookup(name)
	if !ok {
		return failure(ErrUnknownQuery)
	}
	if !dataAssignableTo(q, reflect.TypeFor[R]()) {
		return failure(ErrResponseType)
	}
	if ctx == nil {
		attempt = nil // Preserve callee rejection; nil cannot forward a dispatch token.
	}
	result, err := p.Perform(ctx, name, request)
	return typedResult[R](result, err, expose)
}

func contextCorrelation(ctx context.Context) correlation.ID {
	if ctx == nil {
		return correlation.ID{}
	}
	return correlation.FromContext(ctx)
}

func exposesExceptionDetails(p Pipeline) bool {
	concrete, ok := p.(*queryPipeline)
	return ok && concrete != nil && concrete.options.ExposeExceptionDetails
}

func dataAssignableTo(q Registration, target reflect.Type) bool {
	return q.DataType() != nil && q.DataType().AssignableTo(target)
}

func typedResult[R any](result Result[any], err error, expose bool) (Result[R], error) {
	d := result.Details()
	data, present := result.Data()
	if !present {
		return NewResult(d, serialization.Optional[R]{}), err
	}
	if data == nil {
		return NewResult(d, serialization.Some(*new(R))), err
	}
	value, ok := data.(R)
	if !ok {
		return finalize(Merge(NewResult(d, serialization.Optional[R]{}), FromError[any](d.CorrelationID, ErrResponseType)), expose), errors.Join(err, ErrResponseType)
	}
	return NewResult(d, serialization.Some(value)), err
}

func (p *queryPipeline) Perform(ctx context.Context, name FullyQualifiedQueryName, r Request) (result Result[any], err error) {
	ctx, attempt := beginDiagnostics(ctx, p, name, observability.SnapshotTransport, observability.Completed)
	defer func() { finishDiagnostics(attempt, ctx, result, err) }()
	ctx = boundary.ClearDiagnostics(ctx)
	if q, ok := p.Lookup(name); ok && q.toSource != nil {
		return p.observableSnapshot(ctx, name, r)
	}
	return p.perform(ctx, scopeSource{}, name, r)
}
func (p *queryPipeline) PerformScoped(ctx context.Context, s *execution.Scope, name FullyQualifiedQueryName, r Request) (result Result[any], err error) {
	ctx, attempt := beginDiagnostics(ctx, p, name, observability.SnapshotTransport, observability.Completed)
	defer func() { finishDiagnostics(attempt, ctx, result, err) }()
	ctx = boundary.ClearDiagnostics(ctx)
	if q, ok := p.Lookup(name); ok && q.toSource != nil {
		return finalize(FromError[any](correlation.FromContext(ctx), ErrUnsupportedObservable), p.options.ExposeExceptionDetails), ErrUnsupportedObservable
	}
	return p.perform(ctx, scopeSource{scope: s, borrowed: true}, name, r)
}

// scopeSource selects an owned scope (opened and closed per perform) or a
// borrowed one whose admission is checked but which is never closed.
type scopeSource struct {
	scope    *execution.Scope
	borrowed bool
}

// performRun carries the receipt state that a failure merges into the result.
// ctx follows every enrichment so failure logging sees the latest context.
type performRun struct {
	pipeline *queryPipeline
	ctx      context.Context
	name     FullyQualifiedQueryName
	id       correlation.ID
	result   Result[any]
}

func (p *queryPipeline) perform(ctx context.Context, source scopeSource, name FullyQualifiedQueryName, request Request) (Result[any], error) {
	run := &performRun{pipeline: p, ctx: ctx, name: name, result: NewResult[any](Details{Ready: true, Authorized: true}, serialization.Optional[any]{})}
	q, receipt, err := run.receive()
	if err != nil {
		return run.finish(err)
	}
	return run.finish(run.execute(q, receipt, source, request))
}

func (r *performRun) finish(err error) (Result[any], error) {
	p := r.pipeline
	if err != nil {
		r.result = Merge(r.result, p.failureFragment(r.id, err))
		if p.options.Logger != nil {
			p.options.Logger.ErrorContext(r.ctx, "query failed", "query", string(r.name), "error", err)
		}
	}
	return finalize(r.result, p.options.ExposeExceptionDetails), err
}

func (p *queryPipeline) failureFragment(id correlation.ID, err error) Result[any] {
	fragment := FromError[any](id, err)
	if !p.options.ExposeExceptionDetails {
		return fragment
	}
	d := fragment.Details()
	d.ExceptionMessages = exceptionMessages(err)
	var panicErr *execution.PanicError
	if errors.As(err, &panicErr) {
		d.ExceptionStackTrace = string(panicErr.Stack)
	}
	return NewResult(d, serialization.Optional[any]{})
}

func exceptionMessages(err error) []string {
	var messages []string
	for _, exception := range boundary.Classify(err).Exceptions {
		messages = append(messages, exception.Error())
	}
	return messages
}

// receive establishes receipt without changing principal/tenant presence or borrowed authority.
func (r *performRun) receive() (Registration, time.Time, error) {
	if r.ctx == nil {
		return Registration{}, time.Time{}, execution.ErrInvalidArgument
	}
	if err := r.ctx.Err(); err != nil {
		return Registration{}, time.Time{}, err
	}
	q, ok := r.pipeline.Lookup(r.name)
	if !ok {
		return Registration{}, time.Time{}, ErrUnknownQuery
	}
	if err := r.ensureCorrelation(); err != nil {
		return Registration{}, time.Time{}, err
	}
	ctx, receipt, err := boundary.Receipt(r.ctx, r.pipeline.options.Clock)
	r.ctx = ctx
	if err != nil {
		return Registration{}, time.Time{}, err
	}
	d := r.result.Details()
	d.CorrelationID = r.id
	r.result = NewResult(d, serialization.Optional[any]{})
	return q, receipt, nil
}

func (r *performRun) ensureCorrelation() error {
	r.id = correlation.FromContext(r.ctx)
	if !r.id.IsZero() {
		return nil
	}
	var err error
	r.id, err = concepts.NewUUID()
	if err != nil {
		return err
	}
	r.ctx = correlation.WithID(r.ctx, r.id)
	return nil
}

func (r *performRun) execute(q Registration, receipt time.Time, source scopeSource, request Request) error {
	p := r.pipeline
	// Refuse before reading request input, then strip spoofed caller-identity keys.
	if !q.CallerIdentityAvailable(r.ctx) {
		r.result = Merge(r.result, Unauthorized[any](r.id, "caller identity required"))
		return nil
	}
	request = q.stripCallerIdentity(request)
	localized := localization.DescriptorsEnabled(r.ctx)
	if findings := request.parameters.Paging.validate(localized); len(findings) > 0 {
		r.result = Merge(r.result, WithValidationResults[any](r.id, findings...))
		return nil
	}
	principal, _ := identity.PrincipalFrom(r.ctx)
	var arguments any
	if err := boundary.Call(r.ctx, func(context.Context) error {
		var err error
		arguments, err = q.bind(request, localized, principal)
		return err
	}); err != nil {
		return err
	}
	prepared, err := p.options.Authorization.Prepare(r.ctx, authorization.Target{Kind: authorization.Query, Identity: string(r.name)})
	if err != nil {
		return err
	}
	tenant, _ := tenancy.TenantFrom(r.ctx)
	if err := r.requireTenant(tenant); err != nil {
		return err
	}
	scope, err := p.acquireScope(r.ctx, source)
	if err != nil {
		return err
	}
	c := QueryContext{name: r.name, correlationID: r.id, receivedAt: receipt.Round(0).UTC(), principal: principal, tenant: tenant, arguments: request.arguments, parameters: request.parameters}
	r.ctx = context.WithValue(r.ctx, queryContextKey{}, c)
	err = scope.Use(r.ctx, func(ctx context.Context, view *execution.Scope) error {
		var err error
		r.result, err = p.core(ctx, view, prepared, q, arguments, c, r.result)
		return err
	})
	if !source.borrowed {
		err = errors.Join(err, closeOwnedScope(r.ctx, scope, p.options.CleanupTimeout))
	}
	return err
}

func (r *performRun) requireTenant(tenant tenancy.ID) error {
	if !r.pipeline.options.RequireTenant {
		return nil
	}
	err := tenancy.Require(tenant)
	if err != nil {
		r.result = Merge(r.result, Unauthorized[any](r.id, "tenant required"))
	}
	return err
}

func (p *queryPipeline) acquireScope(ctx context.Context, source scopeSource) (*execution.Scope, error) {
	if !source.borrowed {
		return execution.OpenScope(ctx, p.options.OpenResources)
	}
	if source.scope == nil {
		return nil, execution.ErrInvalidScope
	}
	return source.scope, p.checkScopeOwner(ctx, source.scope)
}

func (p *queryPipeline) checkScopeOwner(ctx context.Context, scope *execution.Scope) error {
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

func (p *queryPipeline) core(ctx context.Context, s *execution.Scope, prepared authorization.Prepared, q Registration, a any, c QueryContext, result Result[any]) (Result[any], error) {
	result, err := p.admitQuery(ctx, s, prepared, q, a, c, result)
	if err != nil || !verdictSuccess(result) {
		return result, err
	}
	data, err := q.invokeScoped(ctx, s, a, c)
	if err != nil {
		return result, err
	}
	return p.renderEmission(ctx, s, prepared, q, data, c, result)
}

// admission is the per-request input that filters and validators inspect.
type admission struct {
	scope     *execution.Scope
	query     Registration
	arguments any
	context   QueryContext
}

// admitQuery runs input filters and validation once, without activating a source.
func (p *queryPipeline) admitQuery(ctx context.Context, s *execution.Scope, prepared authorization.Prepared, q Registration, a any, c QueryContext, result Result[any]) (Result[any], error) {
	if allowed, err := p.memberOfTenant(ctx, c); !allowed {
		return Merge(result, Unauthorized[any](c.correlationID, "tenant membership required")), err
	}
	if reason, allowed, err := authorizeScoped(ctx, s, prepared, a); !allowed {
		return Merge(result, Unauthorized[any](c.correlationID, reason)), err
	}
	in := admission{scope: s, query: q, arguments: a, context: c}
	result, stop, err := p.runFilters(ctx, in, result)
	if stop {
		return result, err
	}
	if result, stop, err = p.validateModel(ctx, in, result); stop {
		return result, err
	}
	if result, stop, err = runValidators(ctx, in, result); stop {
		return result, err
	}
	if err := prepared.Check(ctx); err != nil {
		return result, err
	}
	// Reevaluate declarations immediately before invocation; verdicts are never cached.
	if reason, allowed, err := authorizeScoped(ctx, s, prepared, a); !allowed {
		return Merge(result, Unauthorized[any](c.correlationID, reason)), err
	}
	return result, nil
}

// memberOfTenant reports false for an error even when membership also answered true.
func (p *queryPipeline) memberOfTenant(ctx context.Context, c QueryContext) (bool, error) {
	if p.options.Membership == nil {
		return true, nil
	}
	var allowed bool
	err := boundary.Call(ctx, func(ctx context.Context) error {
		var err error
		allowed, err = p.options.Membership.Authorize(ctx, c.principal, c.tenant)
		return err
	})
	return allowed && err == nil, err
}

// authorizeScoped reports false for an evaluation error even when the decision allows.
func authorizeScoped(ctx context.Context, s *execution.Scope, prepared authorization.Prepared, a any) (string, bool, error) {
	decision, err := prepared.EvaluateScoped(ctx, s, a)
	return decision.Reason(), err == nil && decision.IsAllowed(), err
}

// orderedFilters places authorization filters before the others, keeping registration order.
func (p *queryPipeline) orderedFilters() []filterEntry {
	ordered := make([]filterEntry, 0, len(p.filters))
	for _, auth := range []bool{true, false} {
		for _, entry := range p.filters {
			if entry.authorization == auth {
				ordered = append(ordered, entry)
			}
		}
	}
	return ordered
}

func (p *queryPipeline) runFilters(ctx context.Context, in admission, result Result[any]) (Result[any], bool, error) {
	for _, entry := range p.orderedFilters() {
		next, stop, err := runFilter(ctx, in, entry, result)
		if stop {
			return next, true, err
		}
		result = next
	}
	return result, false, nil
}

// runFilter reports stop when admission must end with the returned result.
func runFilter(ctx context.Context, in admission, entry filterEntry, result Result[any]) (Result[any], bool, error) {
	filter, err := createFilter(ctx, in.scope, entry)
	if err != nil {
		return result, true, err
	}
	fragment, err := performFilter(ctx, in, filter)
	if invalid := invalidFilterFragment(fragment); invalid != nil {
		return result, true, errors.Join(err, invalid)
	}
	result = Merge(result, fragment)
	return result, err != nil || !verdictSuccess(result), err
}

func createFilter(ctx context.Context, s *execution.Scope, entry filterEntry) (Filter, error) {
	var filter Filter
	err := s.Use(ctx, func(ctx context.Context, view *execution.Scope) error {
		return boundary.Call(ctx, func(ctx context.Context) error { var err error; filter, err = entry.factory(ctx, view); return err })
	})
	if err != nil {
		return nil, err
	}
	if nilValue(filter) {
		return nil, ErrInvalidRegistration
	}
	return filter, nil
}

func performFilter(ctx context.Context, in admission, filter Filter) (Result[any], error) {
	var fragment Result[any]
	err := in.scope.Use(ctx, func(ctx context.Context, view *execution.Scope) error {
		return boundary.Call(ctx, func(ctx context.Context) error {
			var err error
			fragment, err = filter.OnPerform(ctx, &Invocation{queryContext: in.context, scope: view, subscriptionScope: subscriptionScopeFrom(ctx)})
			return err
		})
	})
	return fragment, err
}

// invalidFilterFragment rejects filter output that carries data, a change set or
// a severity outside the validation range.
func invalidFilterFragment(fragment Result[any]) error {
	if _, present := fragment.Data(); present || fragment.Details().ChangeSet != nil {
		return ErrResponseType
	}
	if slices.ContainsFunc(fragment.Details().ValidationResults, invalidSeverity) {
		return &validation.InvocationError{Cause: validation.ErrInvalidSeverity}
	}
	return nil
}

func invalidSeverity(finding validation.Result) bool {
	return finding.Severity < validation.Unknown || finding.Severity > validation.Error
}

func (p *queryPipeline) validateModel(ctx context.Context, in admission, result Result[any]) (Result[any], bool, error) {
	if in.query.withoutModel {
		return result, false, nil
	}
	findings, err := p.options.Validation.Validate(ctx, in.scope, in.arguments)
	result = Merge(result, WithValidationResults[any](in.context.correlationID, findings...))
	return result, err != nil || !verdictSuccess(result), err
}

func runValidators(ctx context.Context, in admission, result Result[any]) (Result[any], bool, error) {
	for _, validator := range in.query.validators {
		var findings []validation.Result
		err := in.scope.Use(ctx, func(ctx context.Context, view *execution.Scope) error {
			return boundary.Call(ctx, func(ctx context.Context) error {
				var err error
				findings, err = validator.invoke(ctx, view, in.arguments)
				return err
			})
		})
		result = Merge(result, WithValidationResults[any](in.context.correlationID, findings...))
		if err != nil || !verdictSuccess(result) {
			return result, true, err
		}
	}
	return result, false, nil
}

func (q Registration) invokeScoped(ctx context.Context, s *execution.Scope, a any, c QueryContext) (any, error) {
	var data any
	err := s.Use(ctx, func(ctx context.Context, view *execution.Scope) error {
		return boundary.Call(ctx, func(ctx context.Context) error {
			var err error
			data, err = q.invoke(ctx, &Invocation{queryContext: c, scope: view}, a)
			return err
		})
	})
	return data, err
}

// renderEmission is shared by unary and observable deliveries. Admission and
// invocation remain separate so input filters are never rerun per emission.
func (p *queryPipeline) renderEmission(ctx context.Context, s *execution.Scope, prepared authorization.Prepared, q Registration, data any, c QueryContext, result Result[any]) (Result[any], error) {
	data, total, err := q.emissionData(ctx, s, data, c)
	if err != nil {
		return result, err
	}
	if data, err = q.detachEmission(ctx, data); err != nil {
		return result, err
	}
	c.totalItems = total
	ctx = context.WithValue(ctx, queryContextKey{}, c)
	if data, err = p.interceptEmission(ctx, s, q, data); err != nil {
		return result, err
	}
	if err := prepared.Check(ctx); err != nil {
		return result, err
	}
	if err := s.CheckContext(ctx); err != nil {
		return result, err
	}
	return NewResult(emissionDetails(result.Details(), q, c, total), serialization.Some(data)), nil
}

// emissionData turns provider output into the rendered emission and its total.
// A nil provider output is ready-null, not a renderer invocation.
func (q Registration) emissionData(ctx context.Context, s *execution.Scope, data any, c QueryContext) (any, int64, error) {
	switch {
	case nilValue(data):
		return nil, 0, nil
	case q.page:
		items, total := data.(pageValue).pageData()
		return items, total, nil
	case q.renderer != nil:
		return q.renderData(ctx, s, data, c)
	}
	if observed, ok := data.(observedCollection); ok {
		return observed.collectionItems(), 0, nil
	}
	return data, 0, nil
}

func (q Registration) renderData(ctx context.Context, s *execution.Scope, data any, c QueryContext) (any, int64, error) {
	var total int64
	err := s.Use(ctx, func(ctx context.Context, view *execution.Scope) error {
		var err error
		data, total, err = q.renderer.invoke(ctx, view, data, c)
		return err
	})
	return data, total, err
}

func (q Registration) detachEmission(ctx context.Context, data any) (any, error) {
	if q.toSource == nil {
		return data, nil
	}
	err := boundary.Call(ctx, func(context.Context) error { var err error; data, err = detachValue(data); return err })
	return data, err
}

func (p *queryPipeline) interceptEmission(ctx context.Context, s *execution.Scope, q Registration, data any) (any, error) {
	if nilValue(data) {
		return data, nil
	}
	err := s.Use(ctx, func(ctx context.Context, view *execution.Scope) error {
		var err error
		data, err = intercept(ctx, view, data, q.dataType, p.interceptors)
		return err
	})
	return data, err
}

func emissionDetails(d Details, q Registration, c QueryContext, total int64) Details {
	rendersPage := q.page || q.renderer != nil
	if rendersPage && c.parameters.Paging.IsPaged {
		d.Paging = PagingInfo{Page: int32(c.parameters.Paging.Page), Size: int32(c.parameters.Paging.Size), TotalItems: total}
	}
	return d
}
func verdictSuccess(r Result[any]) bool { return r.IsAuthorized() && r.IsValid() && !r.HasExceptions() }

type parameterFailure struct{ findings []validation.Result }

func (*parameterFailure) Error() string                            { return "invalid query parameters" }
func (e *parameterFailure) ValidationResults() []validation.Result { return e.findings }
