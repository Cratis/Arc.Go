// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package sdk

import (
	"context"
	"log/slog"
	"strings"
	"sync"

	integration "github.com/cratis/arc.go/integrations/chronicle"
	"github.com/cratis/arc.go/rehearsals"
	"github.com/cratis/chronicle.go"
	"github.com/cratis/chronicle.go/branches"
	"github.com/cratis/chronicle.go/events"
)

// Rehearsal is how a rehearsal the application declares is registered with Chronicle.
type Rehearsal struct {
	// Name is the declared rehearsal.
	Name rehearsals.Name
	// AllowMerge lets the rehearsal be merged into production later. Merging deletes the
	// rehearsal; since the application declares it, its next use recreates it fresh and empty.
	AllowMerge bool
}

// EnterRehearsal returns ctx running in the rehearsal an event was delivered in, for a reactor
// handler: what it resolves per rehearsal, such as arc.PerRehearsal instances and the
// rehearsal's configuration, then resolves the rehearsal's. A rehearsal the application no
// longer declares still runs as that rehearsal, with production's configuration. An event in
// production or a branch of production runs in production. An event in a branch, delivered only
// to reactors that opted in for the branch's name, also runs in the branch (see
// integration.EnterBranch), so Arc commands executed with ctx append to it. Arc commands returned
// to integration.ReactorCommands enter the rehearsal and branch themselves.
func EnterRehearsal(ctx context.Context, declared *rehearsals.Set, event events.Context) context.Context {
	namespace := integration.Namespace(event.Namespace)
	if integration.IsBranchNamespace(namespace) {
		if inBranch, err := integration.EnterBranch(ctx, declared, namespace); err == nil {
			return inBranch
		}
	}
	if needsRehearsalNamespace(namespace, event) {
		// A context without its namespace still names the rehearsal it was appended in.
		namespace = integration.RehearsalNamespace(integration.ProductionNamespaceOf(namespace), rehearsals.Name(event.Rehearsal))
	}
	return integration.EnterRehearsalOf(ctx, declared, namespace)
}

func needsRehearsalNamespace(namespace integration.Namespace, event events.Context) bool {
	_, hasRehearsal := integration.RehearsalOf(namespace)
	return !hasRehearsal && event.Rehearsal != "" && event.Branch == nil
}

type registrationKey struct {
	production chronicle.Namespace
	rehearsal  string
}

// registrations registers each rehearsal with Chronicle once per production namespace, with its
// merge setting. A failed registration is logged, never fails the work, and is tried again on
// the next use: Chronicle registers a rehearsal on its first append anyway, with merging off.
type registrations struct {
	mu         sync.Mutex
	done       map[registrationKey]bool
	pending    map[registrationKey]chan struct{}
	configured map[string]Rehearsal
	register   func(ctx context.Context, production chronicle.Namespace, rehearsal branches.RehearsalName, allowMerge bool) error
	logger     *slog.Logger
}

func newRegistrations(configured []Rehearsal, logger *slog.Logger, register func(context.Context, chronicle.Namespace, branches.RehearsalName, bool) error) (*registrations, error) {
	r := &registrations{done: map[registrationKey]bool{}, pending: map[registrationKey]chan struct{}{}, configured: map[string]Rehearsal{}, register: register, logger: logger}
	for _, rehearsal := range configured {
		physical := rehearsal.Name.PhysicalName()
		if _, duplicate := r.configured[physical]; duplicate || !rehearsals.ValidName(string(rehearsal.Name)) {
			return nil, integration.ErrInvalid
		}
		r.configured[physical] = rehearsal
	}
	return r, nil
}

// all returns the configured rehearsals, in no particular order.
func (r *registrations) all() []Rehearsal {
	if r == nil {
		return nil
	}
	all := make([]Rehearsal, 0, len(r.configured))
	for _, rehearsal := range r.configured {
		all = append(all, rehearsal)
	}
	return all
}

// ensure registers the rehearsal in the production namespace unless it already is. Concurrent
// callers wait for the one registering.
func (r *registrations) ensure(ctx context.Context, production chronicle.Namespace, rehearsal string) {
	if r == nil {
		return
	}
	physical := strings.ToLower(rehearsal)
	key := registrationKey{production, physical}
	r.mu.Lock()
	if r.done[key] {
		r.mu.Unlock()
		return
	}
	if waiting, ok := r.pending[key]; ok {
		r.mu.Unlock()
		select {
		case <-waiting:
		case <-ctx.Done():
		}
		return
	}
	registering := make(chan struct{})
	r.pending[key] = registering
	r.mu.Unlock()

	registration := Rehearsal{Name: rehearsals.Name(rehearsal)}
	if configured, ok := r.configured[physical]; ok {
		registration = configured
	}
	err := r.register(ctx, production, branches.RehearsalName(registration.Name), registration.AllowMerge)

	r.mu.Lock()
	delete(r.pending, key)
	if err == nil {
		r.done[key] = true
	}
	r.mu.Unlock()
	close(registering)
	r.logRegistration(ctx, production, registration, err)
}

func (r *registrations) logRegistration(ctx context.Context, production chronicle.Namespace, registration Rehearsal, err error) {
	if r.logger == nil {
		return
	}
	if err != nil {
		r.logger.WarnContext(ctx, "The rehearsal could not be registered with Chronicle; it is tried again on its next use", "rehearsal", string(registration.Name), "namespace", string(production), "error", err)
		return
	}
	r.logger.InfoContext(ctx, "The rehearsal is registered with Chronicle", "rehearsal", string(registration.Name), "namespace", string(production), "allowMerge", registration.AllowMerge)
}

// eventStore opens the event store of a namespace and, for a rehearsal's namespace, first
// registers the rehearsal with Chronicle.
func (a *adapter) eventStore(ctx context.Context, namespace chronicle.Namespace) (*chronicle.EventStore, error) {
	if rehearsal, ok := integration.RehearsalOf(integration.Namespace(namespace)); ok {
		name := rehearsal
		if current := rehearsals.FromContext(ctx); current.Name().Matches(rehearsal) {
			name = string(current.Name())
		}
		a.rehearsals.ensure(ctx, chronicle.Namespace(integration.ProductionNamespaceOf(integration.Namespace(namespace))), name)
	}
	return a.client.EventStore(ctx, a.store, chronicle.WithNamespace(namespace))
}

// startRehearsals registers the configured rehearsals in a production namespace and opens each
// rehearsal's event store, so its reactors and projections run. Failures are logged and never
// fail the start.
func (a *adapter) startRehearsals(ctx context.Context, production chronicle.Namespace) {
	for _, rehearsal := range a.rehearsals.all() {
		if err := ctx.Err(); err != nil {
			return
		}
		namespace := chronicle.Namespace(integration.RehearsalNamespace(integration.Namespace(production), rehearsal.Name))
		if _, err := a.eventStore(rehearsals.WithContext(ctx, rehearsals.Context{Rehearsal: rehearsals.Definition{Name: rehearsal.Name}, Trust: rehearsals.TrustScope}), namespace); err != nil && a.logger != nil {
			a.logger.WarnContext(ctx, "The rehearsal's event store could not be opened", "rehearsal", string(rehearsal.Name), "namespace", string(production), "error", err)
		}
	}
}
