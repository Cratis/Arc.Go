// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package chronicle

import (
	"context"
	"strings"

	"github.com/cratis/arc.go/rehearsals"
)

// RehearsalSeparator separates a namespace from the rehearsal and branch it belongs to:
// {namespace}~{rehearsal} addresses a rehearsal's event store, {namespace}~{rehearsal}~{branch}
// a branch of it and {namespace}~main~{branch} a branch of production.
const RehearsalSeparator = "~"

// mainSegment names production in the namespace of a branch of production.
const mainSegment = "main"

// RehearsalNamespace returns the namespace Chronicle addresses a rehearsal's event store by,
// {production}~{lowercased rehearsal}, or production for the empty name.
func RehearsalNamespace(production Namespace, rehearsal rehearsals.Name) Namespace {
	if rehearsal.IsProduction() {
		return production
	}
	return production + Namespace(RehearsalSeparator+rehearsal.PhysicalName())
}

// CurrentNamespace returns the namespace work in ctx addresses for a production namespace: the
// branch's when the work runs in a branch of it (see EnterBranch), otherwise the rehearsal's
// when the work runs in one, so a query reads the branch's or rehearsal's read models over its
// origin's and an append lands in its event store.
func CurrentNamespace(ctx context.Context, production Namespace) Namespace {
	if branch, ok := BranchFrom(ctx); ok && ProductionNamespaceOf(branch) == production {
		return branch
	}
	return RehearsalNamespace(production, rehearsals.FromContext(ctx).Name())
}

// ProductionNamespaceOf returns the production namespace a rehearsal's or branch's namespace
// belongs to; a production namespace is returned as it is.
func ProductionNamespaceOf(namespace Namespace) Namespace {
	production, _, _ := strings.Cut(string(namespace), RehearsalSeparator)
	return Namespace(production)
}

// RehearsalOf returns the lowercased rehearsal a namespace belongs to, for the rehearsal itself
// and its branches. It is false for production and a branch of production, which run in
// production.
func RehearsalOf(namespace Namespace) (string, bool) {
	segments := strings.Split(string(namespace), RehearsalSeparator)
	if len(segments) < 2 || len(segments) > 3 || segments[1] == "" {
		return "", false
	}
	if len(segments) == 3 && segments[1] == mainSegment {
		return "", false
	}
	return segments[1], true
}

// EnterRehearsalOf returns ctx running in the rehearsal a namespace belongs to, such as the
// namespace of an observer delivery, so the work resolves the rehearsal's configuration and
// appends to its event store. A rehearsal the application no longer declares still runs as
// that rehearsal, with production's configuration. Production and branches of production run
// in production.
func EnterRehearsalOf(ctx context.Context, declared *rehearsals.Set, namespace Namespace) context.Context {
	physical, ok := RehearsalOf(namespace)
	if !ok {
		return rehearsals.WithContext(ctx, rehearsals.Context{})
	}
	definition, declaredHere := declared.Lookup(physical)
	if !declaredHere {
		definition = rehearsals.Definition{Name: rehearsals.Name(physical)}
	}
	return rehearsals.WithContext(ctx, rehearsals.Context{Rehearsal: definition, Trust: rehearsals.TrustScope})
}

// withRehearsal routes production coordinates to the branch or rehearsal the work runs in. A
// store resolver selects production; a namespace that already names a rehearsal or branch while
// the work runs in a rehearsal or branch is refused, so work never lands in another rehearsal.
func withRehearsal(ctx context.Context, coordinates Coordinates) (Coordinates, error) {
	if branch, ok := BranchFrom(ctx); ok {
		return withBranch(ctx, branch, coordinates)
	}
	rehearsal := rehearsals.FromContext(ctx)
	if rehearsal.IsProduction() {
		return coordinates, nil
	}
	if strings.Contains(string(coordinates.Namespace), RehearsalSeparator) {
		return Coordinates{}, ErrMismatch
	}
	coordinates.Namespace = RehearsalNamespace(coordinates.Namespace, rehearsal.Name())
	return coordinates, nil
}
