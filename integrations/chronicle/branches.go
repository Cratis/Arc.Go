// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package chronicle

import (
	"context"
	"errors"
	"strings"

	"github.com/cratis/arc.go/rehearsals"
)

// ErrBranchCannotStartInABranch means work running in a branch tried to start another branch.
// Chronicle has no branch on a branch.
var ErrBranchCannotStartInABranch = errors.New("chronicle integration: work running in a branch cannot start another branch")

// branchKey carries the namespace of the branch work runs in.
type branchKey struct{}

// IsBranchNamespace reports whether Chronicle addresses a namespace as a branch: a branch of
// production is {namespace}~main~{branch} and a branch of a rehearsal
// {namespace}~{rehearsal}~{branch}.
func IsBranchNamespace(namespace Namespace) bool {
	segments := strings.Split(string(namespace), RehearsalSeparator)
	if len(segments) != 3 {
		return false
	}
	for _, segment := range segments {
		if segment == "" {
			return false
		}
	}
	return true
}

// EnterBranch returns ctx running in the branch Chronicle addresses as namespace: the commands
// it executes append to the branch and read their keyed read models from it, and starting
// another branch is refused with ErrBranchCannotStartInABranch. The work also runs in the
// rehearsal a branch of a rehearsal was started from, as EnterRehearsalOf enters it; a branch of
// production runs in production. A namespace that is not a branch's is refused with ErrInvalid.
// The branch is never taken from a caller: Arc ignores the x-cratis-branch header.
func EnterBranch(ctx context.Context, declared *rehearsals.Set, namespace Namespace) (context.Context, error) {
	if ctx == nil || !IsBranchNamespace(namespace) {
		return ctx, ErrInvalid
	}
	return context.WithValue(EnterRehearsalOf(ctx, declared, namespace), branchKey{}, namespace), nil
}

// BranchFrom returns the namespace of the branch the work in ctx runs in, if any.
func BranchFrom(ctx context.Context) (Namespace, bool) {
	if ctx == nil {
		return "", false
	}
	namespace, ok := ctx.Value(branchKey{}).(Namespace)
	return namespace, ok
}

// withBranch routes production coordinates to the branch the work runs in. The branch must
// belong to the production namespace the store resolver selected and to the rehearsal the work
// runs in, so work never lands in another tenant's or rehearsal's branch.
func withBranch(ctx context.Context, branch Namespace, coordinates Coordinates) (Coordinates, error) {
	if ProductionNamespaceOf(branch) != coordinates.Namespace {
		return Coordinates{}, ErrMismatch
	}
	physical, inRehearsal := RehearsalOf(branch)
	current := rehearsals.FromContext(ctx)
	if inRehearsal != !current.IsProduction() || inRehearsal && !current.Name().Matches(physical) {
		return Coordinates{}, ErrMismatch
	}
	coordinates.Namespace = branch
	return coordinates, nil
}
