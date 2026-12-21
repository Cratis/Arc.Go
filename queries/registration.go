// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package queries

import (
	"context"
	"reflect"
	"slices"

	"github.com/cratis/arc.go/identity"
	"github.com/cratis/arc.go/metadata"
	"github.com/cratis/arc.go/observable"
	"github.com/cratis/arc.go/serialization"
	di "github.com/cratis/fundamentals.go/dependencyinjection"
)

// Registrar is shared by handwritten and generated query adapters.
type Registrar interface {
	RegisterReadModel(ModelRegistration) error
	RegisterQuery(Registration) error
}

// Registration holds an immutable typed invocation and metadata snapshot.
type Registration struct {
	descriptor                                    metadata.Query
	descriptorSet                                 bool
	argumentType, returnType, dataType, modelType reflect.Type
	emissionType                                  reflect.Type
	toSource                                      func(any) (observationSource, error)
	enumerable                                    bool
	parameters                                    []Parameter
	bind                                          func(Request, bool, identity.Principal) (any, error)
	callerIdentity                                []callerIdentityField
	invoke                                        func(context.Context, *Invocation, any) (any, error)
	validators                                    []validatorEntry
	withoutModel                                  bool
	dependencies                                  []di.Key
	renderer                                      *rendererEntry
	page                                          bool
	identity                                      *collectionIdentity
	collection                                    *collectionShape
}

// Descriptor returns isolated declaration metadata.
func (r Registration) Descriptor() metadata.Query { return copyDescriptor(r.descriptor) }

// Parameters returns copied caller-input metadata, excluding dependencies.
func (r Registration) Parameters() []Parameter { return slices.Clone(r.parameters) }

// ArgumentType returns the exact argument model type.
func (r Registration) ArgumentType() reflect.Type { return r.argumentType }

// ReturnType returns the performer's raw output type.
func (r Registration) ReturnType() reflect.Type { return r.returnType }

// EmissionType returns the source element type, or the raw unary output type.
func (r Registration) EmissionType() reflect.Type { return r.emissionType }

// DataType returns the rendered/unwrapped client data type.
func (r Registration) DataType() reflect.Type { return r.dataType }

// ReadModelType returns the exact owning nonpointer struct.
func (r Registration) ReadModelType() reflect.Type { return r.modelType }

// Register associates a typed performer with one owning read-model query identity.
// Namespace methods are adapted with direct calls; no method discovery or reflect.Call occurs.
func Register[M, A, O any](r Registrar, name string, p Performer[A, O], options ...Option[A]) error {
	return register[M](r, name, p, reflect.TypeFor[O](), nil, options...)
}

// RegisterObservable registers a lifecycle-bearing source, tracking its emission
// type independently of the declared source and rendered client data types.
func RegisterObservable[M, A, O any](r Registrar, name string, p Performer[A, observable.Source[O]], options ...Option[A]) error {
	return register[M](r, name, p, reflect.TypeFor[O](), adaptSource[O], options...)
}

func register[M, A, O any](r Registrar, name string, p Performer[A, O], emission reflect.Type, source func(any) (observationSource, error), options ...Option[A]) error {
	if nilValue(r) {
		return ErrInvalidRegistration
	}
	fail := func(err error) error { return &RegistrationError{Identity: name, Kind: err} }
	m := reflect.TypeFor[M]()
	model, err := inspectQueryModel(m)
	if err != nil {
		return fail(err)
	}
	if p.call == nil {
		return fail(ErrMissingPerformer)
	}
	output := reflect.TypeFor[O]()
	if output.Kind() == reflect.Chan || output.Kind() == reflect.Func {
		return fail(ErrUnsupportedObservable)
	}
	c, err := compileQueryOptions(model, name, source != nil, options)
	if err != nil {
		return fail(err)
	}
	bindings, parameters, callers, err := compileArguments(c.arguments)
	if err != nil {
		return fail(err)
	}
	data, page, err := queryResponseData(m, emission, c.renderer)
	if err != nil {
		return fail(err)
	}
	registration := Registration{emissionType: emission, toSource: source, enumerable: c.enumerable, descriptor: copyDescriptor(c.descriptor), descriptorSet: c.descriptorSet, argumentType: reflect.TypeFor[A](), returnType: output, dataType: data, modelType: m, parameters: parameters, validators: c.validators, withoutModel: c.withoutModel, dependencies: slices.Clone(c.dependencies), renderer: c.renderer, page: page, identity: c.identity}
	registration.callerIdentity = callers
	registration.bind = func(request Request, localized bool, principal identity.Principal) (any, error) {
		return bindArguments(request, bindings, callers, principal, localized)
	}
	registration.invoke = func(ctx context.Context, inv *Invocation, a any) (any, error) { return p.call(ctx, inv, a.(A)) }
	return r.RegisterQuery(registration)
}

func inspectQueryModel(m reflect.Type) (metadata.Model, error) {
	if m.Kind() != reflect.Struct || m.Name() == "" {
		return metadata.Model{}, ErrInvalidRegistration
	}
	model, err := metadata.InspectModel(m, "")
	if err != nil {
		return metadata.Model{}, err
	}
	if model.Kind != "" && model.Kind != metadata.ReadModel {
		return metadata.Model{}, ErrInvalidRegistration
	}
	if err := serialization.ValidateType(m); err != nil {
		return metadata.Model{}, err
	}
	return model, nil
}

func compileQueryOptions[A any](model metadata.Model, name string, hasSource bool, options []Option[A]) (*queryOptions[A], error) {
	c := &queryOptions[A]{descriptor: metadata.Query{ReadModel: model.Type, Name: name, ReadModelPath: model.Path, ReadModelAuthorization: copyAuthorization(model.Authorization), ReadModelIdentityMember: model.IdentityMember, ExcludeFromDiscovery: model.ExcludeFromDiscovery}, seen: map[string]bool{}}
	// Complete descriptor precedes individual overrides regardless of option order.
	if err := applyDescriptorOptions(c, options); err != nil {
		return nil, err
	}
	for _, o := range options {
		if isQueryDescriptorOption(o) {
			continue
		}
		if err := o.applyQuery(c); err != nil {
			return nil, err
		}
	}
	if !hasSource && requiresObservableSource(c) {
		return nil, ErrUnsupportedObservable
	}
	c.descriptor.Observable = hasSource
	return c, nil
}

func applyDescriptorOptions[A any](c *queryOptions[A], options []Option[A]) error {
	for _, o := range options {
		if o == nil {
			return ErrInvalidRegistration
		}
		if !isQueryDescriptorOption(o) {
			continue
		}
		if err := o.applyQuery(c); err != nil {
			return err
		}
	}
	return nil
}

func isQueryDescriptorOption[A any](o Option[A]) bool {
	q, ok := o.(queryOption[A])
	return ok && q.name == "descriptor"
}

func requiresObservableSource[A any](c *queryOptions[A]) bool {
	return c.descriptor.Observable || c.enumerable
}

func queryResponseData(model, emission reflect.Type, renderer *rendererEntry) (reflect.Type, bool, error) {
	data, page, err := unwrapQueryEmission(emission)
	if err != nil {
		return nil, false, err
	}
	if renderer != nil {
		if renderer.queryType != emission || page {
			return nil, false, ErrResponseType
		}
		data = renderer.dataType
	}
	// Reusable renderer ownership is validated at Build when registrations are complete.
	if renderer == nil && !page {
		return data, page, nil
	}
	if !validModelShape(model, data) {
		return nil, false, ErrResponseType
	}
	return data, page, nil
}

func unwrapQueryEmission(emission reflect.Type) (reflect.Type, bool, error) {
	data := emission
	if emission.Kind() == reflect.Pointer && emission.Implements(reflect.TypeFor[observedCollection]()) {
		return nil, false, ErrResponseType
	}
	if observed, ok := reflect.Zero(emission).Interface().(observedCollection); ok {
		data = observed.collectionType()
	}
	page := false
	if emission.Kind() == reflect.Pointer && emission.Implements(reflect.TypeFor[pageValue]()) {
		return nil, false, ErrResponseType
	}
	if pageOutput, ok := reflect.Zero(emission).Interface().(pageValue); ok {
		data = pageOutput.pageDataType()
		page = true
	}
	return data, page, nil
}
