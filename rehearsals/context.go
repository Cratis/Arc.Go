// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package rehearsals

import (
	"context"
	"fmt"
)

// Permission says how far a caller may override availability for its own requests.
type Permission uint8

const (
	// PermissionNone drops every override.
	PermissionNone Permission = iota
	// PermissionNarrow keeps overrides that switch audiences and parts off.
	PermissionNarrow
	// PermissionWiden keeps overrides that switch audiences and parts on and off.
	PermissionWiden
)

// String returns the wire form: none, narrow or widen.
func (p Permission) String() string {
	switch p {
	case PermissionNarrow:
		return "narrow"
	case PermissionWiden:
		return "widen"
	default:
		return "none"
	}
}

// ParsePermission reads the wire form, exactly none, narrow or widen.
func ParsePermission(value string) (Permission, bool) {
	switch value {
	case "none":
		return PermissionNone, true
	case "narrow":
		return PermissionNarrow, true
	case "widen":
		return PermissionWiden, true
	}
	return PermissionNone, false
}

// MarshalText writes the wire form.
func (p Permission) MarshalText() ([]byte, error) { return []byte(p.String()), nil }

// UnmarshalText reads the wire form.
func (p *Permission) UnmarshalText(text []byte) error {
	parsed, ok := ParsePermission(string(text))
	if !ok {
		return fmt.Errorf("rehearsals: %q is not an availability override permission", string(text))
	}
	*p = parsed
	return nil
}

// Trust says why a request's rehearsal and overrides were accepted.
type Trust uint8

const (
	// TrustDefault is production without overrides; nothing was asked for.
	TrustDefault Trust = iota
	// TrustDevelopment means a Development host accepted the headers as sent.
	TrustDevelopment
	// TrustPolicy means the switching settings and policy allowed the caller.
	TrustPolicy
	// TrustScope means application code entered the rehearsal for work outside a request.
	TrustScope
)

// String returns Default, Development, Policy or Scope.
func (t Trust) String() string {
	switch t {
	case TrustDevelopment:
		return "Development"
	case TrustPolicy:
		return "Policy"
	case TrustScope:
		return "Scope"
	default:
		return "Default"
	}
}

// Context is the rehearsal a piece of work runs in, and the overrides its caller sent.
type Context struct {
	// Rehearsal is the rehearsal; its zero value, with an empty name, is production.
	Rehearsal Definition
	// AvailabilityOverrides is the v1 override text the caller sent, or empty.
	AvailabilityOverrides string
	// OverridePermission says how far the overrides may switch.
	OverridePermission Permission
	// Trust says why the context was accepted.
	Trust Trust
}

// Name returns the rehearsal name, empty for production.
func (c Context) Name() Name { return c.Rehearsal.Name }

// IsProduction reports whether the work runs in production.
func (c Context) IsProduction() bool { return c.Rehearsal.Name == "" }

// IsNonDefault reports whether the work runs in a rehearsal, or with overrides it may apply.
func (c Context) IsNonDefault() bool {
	return !c.IsProduction() || c.AvailabilityOverrides != "" && c.OverridePermission != PermissionNone
}

type contextKey struct{}

// WithContext returns ctx carrying the rehearsal context.
func WithContext(ctx context.Context, rehearsal Context) context.Context {
	rehearsal.Rehearsal = rehearsal.Rehearsal.clone()
	return context.WithValue(ctx, contextKey{}, rehearsal)
}

// ContextFrom returns the rehearsal context ctx carries, and whether it carries one.
func ContextFrom(ctx context.Context) (Context, bool) {
	rehearsal, ok := ctx.Value(contextKey{}).(Context)
	if ok {
		rehearsal.Rehearsal = rehearsal.Rehearsal.clone()
	}
	return rehearsal, ok
}

// FromContext returns the rehearsal context ctx carries, or production without overrides.
func FromContext(ctx context.Context) Context {
	rehearsal, _ := ContextFrom(ctx)
	return rehearsal
}

// Enter returns ctx running in the declared rehearsal, for work outside a request such as a
// reactor or a job. An empty name enters production. It wraps [ErrUndeclared] for a rehearsal
// the set does not declare.
func (s *Set) Enter(ctx context.Context, name string) (context.Context, error) {
	if name == "" {
		return WithContext(ctx, Context{}), nil
	}
	definition, ok := s.Lookup(name)
	if !ok {
		return ctx, fmt.Errorf("%w: %q", ErrUndeclared, name)
	}
	return WithContext(ctx, Context{Rehearsal: definition, Trust: TrustScope}), nil
}
