// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package availability

import (
	"context"
	"log/slog"
	"slices"
	"strings"

	"github.com/cratis/arc.go/identity"
	"github.com/cratis/arc.go/metadata"
	"github.com/cratis/arc.go/rehearsals"
	"github.com/cratis/arc.go/tenancy"
)

// Definition is what the application declares about availability, apart from what its sources say.
type Definition struct {
	// Audiences are the audiences the application knows, by name, with a description.
	Audiences map[string]string
	// Blocks are reusable gates, used with [AvailableWith].
	Blocks map[string]Expression
	// Scopes gate every part whose namespace is or starts with the key.
	Scopes map[string]Expression
	// Parts gate a command or a query by the full name (namespace and name) of the command, or of
	// the read model that declares the query, or of the query itself.
	Parts map[string][]Expression
	// Conditions are named conditions decided in code.
	Conditions map[string]NamedCondition
	// Values are providers of further context values by name, for conditions that read "name.path".
	Values map[string]func(ctx context.Context, ambient map[string]any) (any, error)
}

// Options turn availability on. Without them everything is available and nothing is decided.
type Options struct {
	Definition Definition
	// AudienceSource says who holds which audience; usually also a [ChangeSource].
	AudienceSource AudienceSource
	// SuspensionSource says which paths an operator suspended.
	SuspensionSource SuspensionSource
	// SegmentsToSkip leaves leading namespace segments out of the module, feature and slice.
	SegmentsToSkip int
	// Logger receives availability overrides that were dropped; nil does not log.
	Logger *slog.Logger
}

// UnavailablePart is a command or read model that is not available to the caller, as clients know it.
type UnavailablePart struct {
	Name    string `json:"name"`
	Module  string `json:"module"`
	Feature string `json:"feature"`
	Slice   string `json:"slice"`
	Reason  string `json:"reason"`
}

// AvailableParts is what the availability endpoint carries: what is not available to the caller.
type AvailableParts struct {
	Unavailable []UnavailablePart `json:"unavailable"`
}

// Caller is who is asking.
type Caller struct {
	Tenant string
	User   string
	// Ambient holds further values that always come from the server.
	Ambient map[string]any
	// Rehearsal is the rehearsal the caller works in; empty is production.
	Rehearsal string
	// Layers are what the rehearsal preset and the caller's overrides put on top of production.
	Layers Layers
}

// Layers are applied per request on top of the gates and the real grants: first the rehearsal
// preset, then the caller's overrides. Suspensions are never overridable.
type Layers struct {
	// Grants are the declared audiences the rehearsal grants.
	Grants []string
	// Suspends are the part paths the rehearsal suspends.
	Suspends []string
	// Overrides are what the caller switched, as far as its permission allows.
	Overrides Overrides
}

// SliceLocation is the module, feature (dotted for sub-features) and slice of the segments of a namespace.
func SliceLocation(segments []string) (module, feature, slice string) {
	switch len(segments) {
	case 0:
		return "", "", ""
	case 1:
		return "", "", segments[0]
	case 2:
		return "", segments[0], segments[1]
	default:
		return segments[0], strings.Join(segments[1:len(segments)-1], "."), segments[len(segments)-1]
	}
}

// Service decides every command and query over the caller; one gate, run before everything else.
type Service struct {
	options  Options
	parts    []Part
	byName   map[string]Part
	manifest OverrideManifest
}

// NewService builds the service from the catalog of the application.
func NewService(options Options, catalog metadata.Catalog) *Service {
	service := &Service{options: options, byName: map[string]Part{}}
	definition := options.Definition
	add := func(part Part) {
		service.parts = append(service.parts, part)
		service.byName[part.Name] = part
	}
	for _, command := range catalog.Commands {
		name := command.Type.Identity()
		module, feature, slice := SliceLocation(skip(command.Type.Namespace, options.SegmentsToSkip))
		add(Part{Name: name, Kind: Command, Module: module, Feature: feature, Slice: slice, Gates: append(scopesOf(definition, command.Type.Namespace), definition.Parts[name]...)})
	}
	for _, query := range catalog.Queries {
		owner := query.ReadModel.Identity()
		name := owner + "." + query.Name
		module, feature, slice := SliceLocation(skip(query.ReadModel.Namespace, options.SegmentsToSkip))
		gates := append(scopesOf(definition, query.ReadModel.Namespace), definition.Parts[owner]...)
		add(Part{Name: name, Kind: ReadModel, Module: module, Feature: feature, Slice: slice, Gates: append(gates, definition.Parts[name]...), Owner: owner})
	}
	slices.SortFunc(service.parts, func(a, b Part) int { return strings.Compare(a.Name, b.Name) })
	audiences := make([]string, 0, len(definition.Audiences))
	for name := range definition.Audiences {
		audiences = append(audiences, name)
	}
	service.manifest = NewOverrideManifest(audiences, partPaths(service.parts))
	return service
}

// OverrideManifest returns the entries availability overrides are encoded against: the declared
// audiences, then every module, feature and slice path of the commands and queries.
func (s *Service) OverrideManifest() OverrideManifest {
	return OverrideManifest{Entries: slices.Clone(s.manifest.Entries), Version: s.manifest.Version}
}

// CallerFrom returns who is asking in ctx: the principal, the tenant and the rehearsal, with the
// rehearsal preset and the overrides the caller may apply. Overrides that cannot be decoded are
// dropped and logged; they never fail the request.
func (s *Service) CallerFrom(ctx context.Context) Caller {
	principal, _ := identity.PrincipalFrom(ctx)
	tenant, _ := tenancy.TenantFrom(ctx)
	caller := Caller{Tenant: tenant.String(), User: principal.ID()}
	rehearsal := rehearsals.FromContext(ctx)
	if !rehearsal.IsProduction() {
		caller.Rehearsal = string(rehearsal.Name())
		for _, audience := range rehearsal.Rehearsal.Grants {
			if _, declared := s.options.Definition.Audiences[audience]; declared {
				caller.Layers.Grants = append(caller.Layers.Grants, audience)
			}
		}
		caller.Layers.Suspends = slices.Clone(rehearsal.Rehearsal.Suspends)
	}
	if rehearsal.AvailabilityOverrides != "" {
		overrides, err := DecodeOverrides(rehearsal.AvailabilityOverrides, s.manifest)
		if err != nil {
			if s.options.Logger != nil {
				s.options.Logger.InfoContext(ctx, "Availability overrides were dropped", "reason", err.Error())
			}
		} else {
			caller.Layers.Overrides = overrides.PermittedBy(rehearsal.OverridePermission)
		}
	}
	return caller
}

func skip(namespace string, count int) []string {
	segments := strings.Split(namespace, ".")
	if namespace == "" || count >= len(segments) {
		return nil
	}
	return segments[count:]
}

func scopesOf(definition Definition, namespace string) []Expression {
	var matching []string
	for scope := range definition.Scopes {
		if namespace == scope || strings.HasPrefix(namespace, scope+".") {
			matching = append(matching, scope)
		}
	}
	slices.SortFunc(matching, func(a, b string) int {
		if len(a) != len(b) {
			return len(a) - len(b)
		}
		return strings.Compare(a, b)
	})
	gates := make([]Expression, len(matching))
	for i, scope := range matching {
		gates[i] = definition.Scopes[scope]
	}
	return gates
}

// Parts returns every command and query as an availability part, sorted by name.
func (s *Service) Parts() []Part { return slices.Clone(s.parts) }

// Part returns the part with the full name, or false for one availability does not cover.
func (s *Service) Part(name string) (Part, bool) {
	part, ok := s.byName[name]
	return part, ok
}

// Decide decides the part for the caller over the arguments it is asked with. It returns a
// [*Failure] when the decision cannot be made.
func (s *Service) Decide(ctx context.Context, caller Caller, part Part, arguments any) (Decision, error) {
	environment := s.environment(caller, arguments)
	if source := s.options.SuspensionSource; source != nil {
		suspended, err := source.Suspended(ctx)
		if err != nil {
			return Decision{}, &Failure{Message: "The suspensions could not be read", Cause: err}
		}
		environment.Suspended = append(environment.Suspended, suspended...)
		if rehearsalSource, ok := source.(RehearsalSuspensionSource); ok && caller.Rehearsal != "" {
			suspended, err := rehearsalSource.SuspendedIn(ctx, caller.Rehearsal)
			if err != nil {
				return Decision{}, &Failure{Message: "The suspensions could not be read", Cause: err}
			}
			environment.Suspended = append(environment.Suspended, suspended...)
		}
	}
	return Decide(ctx, part, environment)
}

// AvailableTo decides whether every gate holds for a tenant and a user, with their audiences as
// in production: tenant, user and system grants only. Neither a rehearsal's preset, rehearsal-level
// grants nor overrides count, and no part is decided, so suspensions do not apply. It is how a
// rehearsal's availability gates are evaluated, so a rehearsal cannot make itself available. A
// gate that cannot be decided does not hold. It returns a [*Failure] when a gate cannot be read.
func (s *Service) AvailableTo(ctx context.Context, tenant, user string, gates ...Expression) (bool, error) {
	decision, err := Decide(ctx, Part{Gates: gates}, s.environment(Caller{Tenant: tenant, User: user}, nil))
	return decision.Available, err
}

func (s *Service) environment(caller Caller, arguments any) Environment {
	definition := s.options.Definition
	ambient := map[string]any{}
	for key, value := range caller.Ambient {
		ambient[key] = value
	}
	if caller.Tenant != "" {
		ambient["tenant"] = caller.Tenant
	} else {
		ambient["tenant"] = Absent
	}
	ambient["identity"] = map[string]any{"user": caller.User, "isSystem": false}
	if arguments != nil {
		ambient["arguments"] = arguments
	}
	environment := Environment{Ambient: ambient, Values: definition.Values, Blocks: definition.Blocks, Conditions: definition.Conditions,
		Grants: caller.Layers.Grants, Overrides: caller.Layers.Overrides, Suspended: slices.Clone(caller.Layers.Suspends)}
	if source := s.options.AudienceSource; source != nil {
		subject := Subject{Tenant: caller.Tenant, User: caller.User, Rehearsal: caller.Rehearsal}
		environment.Audiences = func(ctx context.Context) ([]string, error) {
			names, err := source.Grants(ctx, subject)
			if err == nil && names == nil {
				names = []string{}
			}
			return names, err
		}
	}
	return environment
}

// Unavailable returns the parts that are not available to the caller; one part, with its data,
// when part is not empty.
func (s *Service) Unavailable(ctx context.Context, caller Caller, part string, arguments any) ([]UnavailablePart, error) {
	unavailable := []UnavailablePart{}
	for _, candidate := range s.parts {
		if part != "" && candidate.Name != part {
			continue
		}
		decision, err := s.Decide(ctx, caller, candidate, arguments)
		if err != nil {
			return nil, err
		}
		if !decision.Available {
			unavailable = append(unavailable, UnavailablePart{Name: candidate.Name, Module: candidate.Module, Feature: candidate.Feature, Slice: candidate.Slice, Reason: decision.Reason()})
		}
	}
	return unavailable, nil
}

// Tree writes the availability tree of the application as a TypeScript module, for clients to navigate.
func (s *Service) Tree() (string, error) { return RenderTree(s.parts) }

// OnChanged tells when audiences or suspensions change, so open observers decide again; the
// returned function stops it.
func (s *Service) OnChanged(listener func()) func() {
	var stops []func()
	seen := map[ChangeSource]bool{}
	for _, source := range []any{s.options.AudienceSource, s.options.SuspensionSource} {
		if changes, ok := source.(ChangeSource); ok && !seen[changes] {
			seen[changes] = true
			stops = append(stops, changes.OnChanged(listener))
		}
	}
	return func() {
		for _, stop := range stops {
			stop()
		}
	}
}
