// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package availability

import (
	"context"
	"slices"
	"strings"
	"sync"
)

// Subject is whose audiences are asked for.
type Subject struct {
	Tenant string
	User   string
	// Rehearsal is the rehearsal the subject works in; empty is production.
	Rehearsal string
}

// AudienceSource says who holds which audience. An error means the audiences cannot be
// decided, which is never a denial.
type AudienceSource interface {
	Grants(ctx context.Context, subject Subject) ([]string, error)
}

// SuspensionSource says which paths an operator suspended.
type SuspensionSource interface {
	Suspended(ctx context.Context) ([]string, error)
}

// RehearsalSuspensionSource is a [SuspensionSource] that also suspends paths for one rehearsal,
// on top of what it suspends everywhere.
type RehearsalSuspensionSource interface {
	SuspendedIn(ctx context.Context, rehearsal string) ([]string, error)
}

// ChangeSource is a source that tells when it changed, so open observers decide again.
type ChangeSource interface {
	// OnChanged registers listener; the returned function removes it.
	OnChanged(listener func()) (stop func())
}

// InMemory holds audiences by tenant, by user, by rehearsal and for the system, and suspended
// paths everywhere and by rehearsal, in memory, for specifications and samples. Rehearsal names
// are matched without regard to case. It is safe for concurrent use.
type InMemory struct {
	mu                   sync.Mutex
	tenants              map[string]map[string]bool
	users                map[string]map[string]bool
	rehearsals           map[string]map[string]bool
	system               map[string]bool
	suspended            map[string]bool
	rehearsalSuspensions map[string]map[string]bool
	listeners            map[int]func()
	next                 int
}

// NewInMemory returns an empty InMemory source.
func NewInMemory() *InMemory {
	return &InMemory{tenants: map[string]map[string]bool{}, users: map[string]map[string]bool{}, rehearsals: map[string]map[string]bool{},
		system: map[string]bool{}, suspended: map[string]bool{}, rehearsalSuspensions: map[string]map[string]bool{}, listeners: map[int]func(){}}
}

// GrantToRehearsal grants the audience to every caller working in the rehearsal.
func (m *InMemory) GrantToRehearsal(rehearsal, audience string) {
	m.change(func() { add(m.rehearsals, strings.ToLower(rehearsal), audience) })
}

// WithdrawFromRehearsal withdraws the audience from the rehearsal.
func (m *InMemory) WithdrawFromRehearsal(rehearsal, audience string) {
	m.change(func() { delete(m.rehearsals[strings.ToLower(rehearsal)], audience) })
}

// SuspendIn suspends the path, and every part below it, in the rehearsal.
func (m *InMemory) SuspendIn(rehearsal, path string) {
	m.change(func() { add(m.rehearsalSuspensions, strings.ToLower(rehearsal), path) })
}

// ResumeIn resumes the path in the rehearsal.
func (m *InMemory) ResumeIn(rehearsal, path string) {
	m.change(func() { delete(m.rehearsalSuspensions[strings.ToLower(rehearsal)], path) })
}

// GrantToTenant grants the audience to every caller of the tenant.
func (m *InMemory) GrantToTenant(tenant, audience string) {
	m.change(func() { add(m.tenants, tenant, audience) })
}

// GrantToUser grants the audience to the user.
func (m *InMemory) GrantToUser(user, audience string) {
	m.change(func() { add(m.users, user, audience) })
}

// GrantToSystem grants the audience to every caller.
func (m *InMemory) GrantToSystem(audience string) { m.change(func() { m.system[audience] = true }) }

// WithdrawFromSystem withdraws the audience from every caller.
func (m *InMemory) WithdrawFromSystem(audience string) {
	m.change(func() { delete(m.system, audience) })
}

// WithdrawFromTenant withdraws the audience from the tenant.
func (m *InMemory) WithdrawFromTenant(tenant, audience string) {
	m.change(func() { delete(m.tenants[tenant], audience) })
}

// WithdrawFromUser withdraws the audience from the user.
func (m *InMemory) WithdrawFromUser(user, audience string) {
	m.change(func() { delete(m.users[user], audience) })
}

// Suspend suspends the path and every part below it.
func (m *InMemory) Suspend(path string) { m.change(func() { m.suspended[path] = true }) }

// Resume resumes the path.
func (m *InMemory) Resume(path string) { m.change(func() { delete(m.suspended, path) }) }

func add(groups map[string]map[string]bool, key, audience string) {
	if groups[key] == nil {
		groups[key] = map[string]bool{}
	}
	groups[key][audience] = true
}

func (m *InMemory) change(mutate func()) {
	m.mu.Lock()
	mutate()
	listeners := make([]func(), 0, len(m.listeners))
	for _, listener := range m.listeners {
		listeners = append(listeners, listener)
	}
	m.mu.Unlock()
	for _, listener := range listeners {
		listener()
	}
}

// Grants returns the audiences of the tenant, of the user, of the rehearsal the subject works
// in and of the system, together.
func (m *InMemory) Grants(_ context.Context, subject Subject) ([]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	held := map[string]bool{}
	for name := range m.tenants[subject.Tenant] {
		held[name] = true
	}
	for name := range m.users[subject.User] {
		held[name] = true
	}
	for name := range m.system {
		held[name] = true
	}
	if subject.Rehearsal != "" {
		for name := range m.rehearsals[strings.ToLower(subject.Rehearsal)] {
			held[name] = true
		}
	}
	names := make([]string, 0, len(held))
	for name := range held {
		names = append(names, name)
	}
	slices.Sort(names)
	return names, nil
}

// Suspended returns the suspended paths.
func (m *InMemory) Suspended(context.Context) ([]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	paths := make([]string, 0, len(m.suspended))
	for path := range m.suspended {
		paths = append(paths, path)
	}
	slices.Sort(paths)
	return paths, nil
}

// SuspendedIn returns the paths suspended in the rehearsal only.
func (m *InMemory) SuspendedIn(_ context.Context, rehearsal string) ([]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	paths := make([]string, 0, len(m.rehearsalSuspensions[strings.ToLower(rehearsal)]))
	for path := range m.rehearsalSuspensions[strings.ToLower(rehearsal)] {
		paths = append(paths, path)
	}
	slices.Sort(paths)
	return paths, nil
}

// OnChanged registers listener and returns the function that removes it.
func (m *InMemory) OnChanged(listener func()) func() {
	m.mu.Lock()
	defer m.mu.Unlock()
	id := m.next
	m.next++
	m.listeners[id] = listener
	return func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		delete(m.listeners, id)
	}
}
