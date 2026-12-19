// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package identity

import (
	"cmp"
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"unicode/utf8"
)

var (
	// ErrUnauthenticated identifies an anonymous details caller.
	ErrUnauthenticated = errors.New("identity unauthenticated")
	// ErrDetailsDenied identifies a details provider's application denial.
	ErrDetailsDenied = errors.New("identity details denied")
	// ErrInvalidProvider identifies a nil/typed-nil details provider or context.
	ErrInvalidProvider = errors.New("invalid identity details provider")
)

// Context is an immutable display ID/name and trusted claim snapshot. It confers
// no new authority. Claims returns an independent copy on every call.
type Context struct {
	id     string
	name   string
	claims []Claim
}

// ContextFor copies claims and uses unknown for empty display ID/name, without
// modifying principal or inferring trusted identity from arbitrary claims.
func ContextFor(principal Principal) Context {
	id, name := principal.ID(), principal.Name()
	if id == "" {
		id = "unknown"
	}
	if name == "" {
		name = "unknown"
	}
	return Context{id: id, name: name, claims: principal.Claims()}
}

// ID returns the subject's display identifier, including unknown fallback.
func (c Context) ID() string { return c.id }

// Name returns the display name, including unknown fallback.
func (c Context) Name() string { return c.name }

// Claims returns independent ordered claim pairs.
func (c Context) Claims() []Claim { return slices.Clone(c.claims) }

// Details is provider-owned output. Value is display data, never trusted metadata.
type Details[T any] struct {
	// IsUserAuthorized decides whether the identity view may be provided.
	IsUserAuthorized bool
	// Value is application display data, borrowed by the returned View.
	Value T
}

// DetailsProvider produces display details synchronously. Implementations must
// honor cancellation and support concurrent use if shared; they may not retain ctx.
type DetailsProvider[T any] interface {
	Provide(context.Context, Context) (Details[T], error)
}

// DetailsProviderFunc adapts a details callback.
type DetailsProviderFunc[T any] func(context.Context, Context) (Details[T], error)

// Provide invokes f without installing details into trusted context metadata.
func (f DetailsProviderFunc[T]) Provide(ctx context.Context, value Context) (Details[T], error) {
	return f(ctx, value)
}

// DetailsWithRoles is opt-in provider output with additional display roles.
// The zero value denies the identity view, like Details.
type DetailsWithRoles[T any] struct {
	Details[T]
	// Roles adds to View.Roles only. It never changes the principal or operation
	// authorization. A nil slice adds nothing; the returned View owns its roles.
	Roles []string
}

// DetailsWithRolesProviderFunc adapts a role-aware callback to DetailsProvider.
// The callback has the same cancellation and concurrency contract as DetailsProvider.
type DetailsWithRolesProviderFunc[T any] func(context.Context, Context) (DetailsWithRoles[T], error)

// Provide invokes f and returns the base details. Use ProvideDetails to include
// display roles in the view.
func (f DetailsWithRolesProviderFunc[T]) Provide(ctx context.Context, value Context) (Details[T], error) {
	result, err := f(ctx, value)
	return result.Details, err
}

func (f DetailsWithRolesProviderFunc[T]) provideWithRoles(ctx context.Context, value Context) (DetailsWithRoles[T], error) {
	return f(ctx, value)
}

// ProvideDetails suppresses providers for anonymous callers, invokes freshly on
// every authenticated call and rejects provider denial. Errors remain inspectable;
// panics belong to the hosting boundary. The view unions principal and opt-in
// display roles without modifying the principal.
func ProvideDetails[T any](ctx context.Context, provider DetailsProvider[T]) (View[T], error) {
	if ctx == nil {
		return View[T]{}, ErrInvalidProvider
	}
	if err := ctx.Err(); err != nil {
		return View[T]{}, err
	}
	principal, _ := PrincipalFrom(ctx)
	if !principal.IsAuthenticated() {
		return View[T]{}, ErrUnauthenticated
	}
	if provider == nil {
		return View[T]{}, ErrInvalidProvider
	}
	v := reflect.ValueOf(provider)
	switch v.Kind() {
	case reflect.Pointer, reflect.Func, reflect.Interface, reflect.Map, reflect.Slice, reflect.Chan:
		if v.IsNil() {
			return View[T]{}, ErrInvalidProvider
		}
	}
	value := ContextFor(principal)
	details, err := provideDetailsResult(ctx, value, provider)
	if canceled := ctx.Err(); canceled != nil {
		return View[T]{}, canceled
	}
	if err != nil {
		return View[T]{}, err
	}
	if !details.IsUserAuthorized {
		return View[T]{}, ErrDetailsDenied
	}
	roles := normalizeDisplayRoles(append(principal.Roles(), details.Roles...))
	return View[T]{ID: value.ID(), Name: value.Name(), IsAuthenticated: true, IsAuthorized: true, Roles: roles, Details: details.Value}, nil
}

func provideDetailsResult[T any](ctx context.Context, value Context, provider DetailsProvider[T]) (DetailsWithRoles[T], error) {
	if roleAware, ok := provider.(interface {
		provideWithRoles(context.Context, Context) (DetailsWithRoles[T], error)
	}); ok {
		return roleAware.provideWithRoles(ctx, value)
	}
	details, err := provider.Provide(ctx, value)
	return DetailsWithRoles[T]{Details: details}, err
}

func normalizeDisplayRoles(roles []string) []string {
	roles = slices.DeleteFunc(roles, func(role string) bool { return strings.TrimSpace(role) == "" })
	if len(roles) == 0 {
		return []string{}
	}
	slices.SortFunc(roles, compareOrdinal)
	return slices.Compact(roles)
}

func compareOrdinal(left, right string) int {
	rest := right
	for _, l := range left {
		if rest == "" {
			return 1
		}
		r, width := utf8.DecodeRuneInString(rest)
		if l != r {
			return cmp.Compare(ordinalRank(l), ordinalRank(r))
		}
		rest = rest[width:]
	}
	if rest != "" {
		return -1
	}
	// Keep distinct Go strings with invalid UTF-8 ordered too.
	return strings.Compare(left, right)
}

func ordinalRank(r rune) rune {
	// .NET compares UTF-16 code units. The high surrogates for supplementary
	// characters sort before BMP characters at U+E000 and above.
	if r >= 0xE000 && r <= 0xFFFF {
		return r + utf8.MaxRune
	}
	return r
}
