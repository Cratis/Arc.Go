// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package commands

import (
	"errors"
	"reflect"
	"strings"
	"unicode"

	"github.com/cratis/arc.go/authorization"
	"github.com/cratis/arc.go/execution"
	"github.com/cratis/arc.go/internal/logging"
	"github.com/cratis/arc.go/metadata"
	di "github.com/cratis/fundamentals.go/dependencyinjection"
)

// RegistryOptions configures public identity defaults.
type RegistryOptions struct{ Namespace string }

// Registry is a single-owner builder. Zero uses the global namespace. Successful
// Build freezes it; failed Build leaves it editable. It never activates factories.
type Registry struct {
	namespace     string
	registrations []Registration
	frozen        bool
	names         map[string]bool
	providers     []extension[ContextValuesProvider]
	keys          []extension[KeyResolver]
	filters       []extension[Filter]
	authFilters   []extension[AuthorizationFilter]
	responses     []extension[ResponseValueHandler]
	responseTypes map[string]reflect.Type
	participants  []extension[ExecutionScope]
	terminal      []extension[DeferredCommitParticipant]
	admissions    []ReturnAdmission
	models        map[reflect.Type][]readModelProvider
	buildChecks   []func(BuildView) error
	operations    map[reflect.Type]operationAdapter
	// decisionProviders are certified identities; see AddDecisionProvider.
	decisionProviders []*DecisionProvider
}
type extension[T any] struct {
	name       string
	factory    Factory[T]
	keys       []di.Key
	operations bool
}

// NewRegistry validates namespace configuration without application callbacks.
func NewRegistry(options RegistryOptions) (*Registry, error) {
	if err := (metadata.Model{Type: metadata.TypeName{Namespace: options.Namespace, Name: "Command"}}).Validate(); err != nil {
		return nil, errors.Join(ErrInvalidRegistration, err)
	}
	return &Registry{namespace: options.Namespace}, nil
}
func (r *Registry) commandNamespace() string {
	if r == nil {
		return ""
	}
	return r.namespace
}

// RegisterCommand accepts only valid immutable registrations and exact ownership.
func (r *Registry) RegisterCommand(value Registration) error {
	if r == nil {
		return ErrInvalidRegistration
	}
	if value.commandType == nil || !value.adapter.valid {
		return ErrInvalidRegistration
	}
	if r.frozen {
		return ErrFrozen
	}
	for _, existing := range r.registrations {
		if existing.commandType == value.commandType || existing.descriptor.Type.Identity() == value.descriptor.Type.Identity() {
			return &RegistrationError{value.descriptor.Type.Identity(), ErrDuplicate}
		}
	}
	r.registrations = append(r.registrations, value)
	return nil
}

// Catalog returns copy-isolated declaration metadata in registration order.
func (r *Registry) Catalog() metadata.Catalog {
	catalog := metadata.Catalog{Version: metadata.Version}
	if r != nil {
		for _, entry := range r.registrations {
			catalog.Commands = append(catalog.Commands, entry.Descriptor())
		}
	}
	return catalog
}

// BuildView is an immutable snapshot of exact registered command types. Its zero
// value contains no commands; it is safe to retain and read concurrently.
type BuildView struct {
	commandTypes map[reflect.Type]bool
}

// ContainsCommandType reports exact registration membership. Pointer and value
// types are distinct; nil is never registered.
func (v BuildView) ContainsCommandType(typ reflect.Type) bool {
	return v.commandTypes[typ]
}

// ContainsCommandType reports exact registration membership without building or
// freezing the registry. Pointer and value types are distinct; nil receivers and
// nil types return false. Like registration, access requires a single owner.
func (r *Registry) ContainsCommandType(typ reflect.Type) bool {
	if r == nil || typ == nil {
		return false
	}
	for _, entry := range r.registrations {
		if entry.commandType == typ {
			return true
		}
	}
	return false
}

// AddBuildCheck registers an integration configuration check. Build calls checks
// in insertion order after declaration validation, before freezing or activating
// factories, and returns the first error unchanged. Failed builds remain editable
// and retry all checks on the next Build. Checks may be added before commands;
// they must not mutate the registry or activate application services. Nil checks
// or receivers return ErrInvalidRegistration; frozen registries return ErrFrozen.
func (r *Registry) AddBuildCheck(check func(BuildView) error) error {
	if r == nil || check == nil {
		return ErrInvalidRegistration
	}
	if r.frozen {
		return ErrFrozen
	}
	r.buildChecks = append(r.buildChecks, check)
	return nil
}

// Build validates catalogs and shapes, without resolving services, and freezes
// the registry only on success. Returned pipelines are concurrently callable.
func (r *Registry) Build(options PipelineOptions) (Pipeline, error) {
	if r == nil {
		return nil, ErrInvalidRegistration
	}
	if r.frozen {
		return nil, ErrFrozen
	}
	if err := r.checkOperationOptions(options.Operations); err != nil {
		return nil, err
	}
	if !validRuntimeOptions(options) {
		return nil, ErrInvalidRegistration
	}
	catalog := resolveDependencyCatalog(&options)
	if err := r.checkBuildDeclarations(&options, catalog); err != nil {
		return nil, err
	}
	if err := r.runBuildChecks(); err != nil {
		return nil, err
	}
	options.Logger = logging.Sanitize(options.Logger)
	p := r.buildPipeline(options)
	if options.Diagnostics != nil {
		p.registerDiagnostics()
	}
	r.frozen = true
	return p, nil
}

func (r *Registry) checkOperationOptions(options OperationOptions) error {
	if options.CompensationTimeout < 0 {
		return ErrInvalidRegistration
	}
	for _, registration := range r.registrations {
		if registration.operations && !operationScopesCompatible(r.participants, r.terminal) {
			return ErrInvalidOperation
		}
	}
	return nil
}

func validRuntimeOptions(options PipelineOptions) bool {
	if options.CleanupTimeout < 0 {
		return false
	}
	if options.OpenResources != nil && options.ScopeFactory != nil {
		return false
	}
	if options.ScopeFactory != nil && nilValue(options.ScopeFactory) {
		return false
	}
	return options.Membership == nil || !nilValue(options.Membership)
}

func resolveDependencyCatalog(options *PipelineOptions) di.Catalog {
	catalog := options.DependencyCatalog
	if options.ScopeFactory == nil {
		return catalog
	}
	options.OpenResources = execution.ResourcesFrom(options.ScopeFactory)
	if catalog == nil {
		catalog, _ = options.ScopeFactory.(di.Catalog)
	}
	return catalog
}

func (r *Registry) checkBuildDeclarations(options *PipelineOptions, catalog di.Catalog) error {
	if err := r.checkBuildDependencies(options, catalog); err != nil {
		return err
	}
	if err := r.configureAuthorization(options); err != nil {
		return err
	}
	if err := options.Authorization.CheckDependencies(r.Catalog(), catalog); err != nil {
		return err
	}
	// Reuse metadata's existing route/collision rules; no second route algorithm.
	_, err := metadata.Resolve(r.Catalog(), metadata.DefaultOptions())
	return err
}

func (r *Registry) checkBuildDependencies(options *PipelineOptions, catalog di.Catalog) error {
	if err := options.Validation.CheckDependencies(catalog); err != nil {
		return err
	}
	for _, registration := range r.registrations {
		if err := checkRegistrationDependencies(options, catalog, registration); err != nil {
			return err
		}
	}
	for _, keys := range r.extensionKeys() {
		if err := checkDependencyKeys(catalog, keys); err != nil {
			return err
		}
	}
	return nil
}

func checkRegistrationDependencies(options *PipelineOptions, catalog di.Catalog, registration Registration) error {
	if err := checkDependencyKeys(catalog, registration.dependencies); err != nil {
		return &RegistrationError{registration.descriptor.Type.Identity(), err}
	}
	if registration.withoutModel {
		return nil
	}
	return options.Validation.CheckType(registration.commandType)
}

func checkDependencyKeys(catalog di.Catalog, keys []di.Key) error {
	for _, key := range keys {
		if key.Type() == nil {
			return ErrInvalidRegistration
		}
		if nilValue(catalog) || !catalog.Contains(key) {
			return ErrInvalidRegistration
		}
	}
	return nil
}

func (r *Registry) configureAuthorization(options *PipelineOptions) error {
	if options.Authorization != nil {
		return options.Authorization.CheckCatalog(r.Catalog())
	}
	var auth authorization.Registry
	evaluator, err := auth.Build(r.Catalog(), authorization.Options{})
	if err != nil {
		return err
	}
	options.Authorization = evaluator
	return nil
}

func (r *Registry) runBuildChecks() error {
	view := BuildView{commandTypes: make(map[reflect.Type]bool, len(r.registrations))}
	for _, entry := range r.registrations {
		view.commandTypes[entry.commandType] = true
	}
	if err := r.checkDecisionSupport(); err != nil {
		return err
	}
	for _, check := range r.buildChecks {
		if err := check(view); err != nil {
			return err
		}
	}
	return nil
}

func (r *Registry) buildPipeline(options PipelineOptions) *pipeline {
	p := &pipeline{
		options:      options,
		byType:       make(map[reflect.Type]Registration),
		byName:       make(map[string]Registration),
		providers:    append([]extension[ContextValuesProvider](nil), r.providers...),
		keys:         append([]extension[KeyResolver](nil), r.keys...),
		filters:      append([]extension[Filter](nil), r.filters...),
		authFilters:  append([]extension[AuthorizationFilter](nil), r.authFilters...),
		responses:    append([]extension[ResponseValueHandler](nil), r.responses...),
		participants: append([]extension[ExecutionScope](nil), r.participants...),
	}
	p.terminal = append([]extension[DeferredCommitParticipant](nil), r.terminal...)
	p.admissions = append([]ReturnAdmission(nil), r.admissions...)
	p.decisionProviders = decisionProviderSet(r.decisionProviders)
	p.models = r.readModelProviders()
	p.operations = make(map[reflect.Type]operationAdapter, len(r.operations))
	for typ, adapter := range r.operations {
		p.operations[typ] = adapter
	}
	for _, entry := range r.registrations {
		entry = r.responseRegistration(entry)
		p.byType[entry.commandType], p.byName[entry.descriptor.Type.Identity()] = entry, entry
	}
	return p
}

func (p *pipeline) registerDiagnostics() {
	names := make([]string, 0, len(p.byName))
	for name := range p.byName {
		names = append(names, name)
	}
	p.options.Diagnostics.Register(names)
}

func (r *Registry) responseRegistration(entry Registration) Registration {
	r.applyResponseAdmissions(&entry)
	if entry.responseKind != ResponseUnknown || !r.responsesCannotMatch(entry.adapter.returnType) {
		return entry
	}
	if entry.adapter.returnType.Kind() != reflect.Interface {
		entry.responseKind, entry.responseType = ResponseValue, entry.adapter.returnType
	}
	return entry
}

func (r *Registry) applyResponseAdmissions(entry *Registration) {
	if entry.responseOverride || entry.responseKind != ResponseUnknown {
		return
	}
	for _, admission := range r.admissions {
		if admission.claims(entry.adapter.returnType) {
			entry.responseKind, entry.responseType = ResponseNone, nil
		}
	}
}

func (r *Registry) responsesCannotMatch(output reflect.Type) bool {
	if r.admissionsCanMatch(output) {
		return false
	}
	for _, handler := range r.responses {
		typ, typed := r.responseTypes[handler.name]
		if !typed || matchesConsumerType(typ, output) {
			return false
		}
	}
	return true
}

func (r *Registry) admissionsCanMatch(output reflect.Type) bool {
	for _, admission := range r.admissions {
		if len(admission.Types) == 0 || admission.claims(output) {
			return true
		}
	}
	return false
}

func addExtension[T any](r *Registry, kind, name string, factory Factory[T], keys []di.Key, entries *[]extension[T]) error {
	if r == nil {
		return ErrInvalidRegistration
	}
	if factory == nil || !validExtensionName(name) {
		return ErrInvalidRegistration
	}
	if r.frozen {
		return ErrFrozen
	}
	if r.names == nil {
		r.names = make(map[string]bool)
	}
	identity := kind + ":" + name
	if r.names[identity] {
		return ErrDuplicate
	}
	r.names[identity] = true
	*entries = append(*entries, extension[T]{name: name, factory: factory, keys: append([]di.Key(nil), keys...)})
	return nil
}
func validExtensionName(name string) bool {
	if name == "" || strings.TrimSpace(name) != name {
		return false
	}
	for _, c := range name {
		if unicode.IsControl(c) {
			return false
		}
	}
	return true
}
func (r *Registry) extensionKeys() [][]di.Key {
	var result [][]di.Key
	result = appendExtensionKeys(result, r.providers)
	result = appendExtensionKeys(result, r.keys)
	result = appendExtensionKeys(result, r.filters)
	result = appendExtensionKeys(result, r.authFilters)
	result = appendExtensionKeys(result, r.responses)
	result = appendExtensionKeys(result, r.participants)
	result = appendExtensionKeys(result, r.terminal)
	for _, e := range r.operations {
		result = append(result, e.keys)
	}
	return result
}

func appendExtensionKeys[T any](result [][]di.Key, entries []extension[T]) [][]di.Key {
	for _, e := range entries {
		result = append(result, e.keys)
	}
	return result
}
