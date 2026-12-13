// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package sdk

import (
	"context"
	"fmt"
	"strings"

	integration "github.com/cratis/arc.go/integrations/chronicle"
	"github.com/cratis/arc.go/rehearsals"
	"github.com/cratis/arc.go/tenancy"
	"github.com/cratis/chronicle.go"
	"github.com/cratis/chronicle.go/branches"
	"github.com/cratis/chronicle.go/events"
)

// mainOrigin is the origin Chronicle reports for a branch of production.
const mainOrigin = "Main"

// catalog is the part of a namespace's chronicle.Branches that Branches uses.
type catalog interface {
	Start(ctx context.Context, name branches.Name, id branches.ID, lease branches.Lease, tags ...string) (*chronicle.Branch, error)
	StartFromRehearsal(ctx context.Context, rehearsal branches.RehearsalName, name branches.Name, id branches.ID, lease branches.Lease, tags ...string) (*chronicle.Branch, error)
	Get(ctx context.Context, name branches.Name, id branches.ID) (*chronicle.Branch, bool, error)
	ListOpen(ctx context.Context, name branches.Name) ([]*chronicle.Branch, error)
	MergeRehearsal(ctx context.Context, rehearsal branches.RehearsalName, sequenceNumbers ...events.SequenceNumber) error
}

// Branches starts and finds the branches of an application, as Arc .NET's IBranches does. Every
// call works on the catalog of the production namespace of the tenant the work runs for
// (tenancy.TenantFrom, the default tenant without one), mapped as Config.Namespace maps it.
//
// A branch started while the work runs in a rehearsal is a branch of that rehearsal: it sees the
// rehearsal, not production. Work that runs in a branch cannot start another branch. A branch is
// never selected by a caller: Arc ignores the x-cratis-branch header, and work runs in a branch
// only when the application enters it with Branch.Enter. Branches is safe for concurrent use.
type Branches struct {
	config     Config
	declared   *rehearsals.Set
	rehearsals *registrations
	production func(context.Context, chronicle.Namespace) (catalog, error)
}

// NewBranches returns the branches of the configured store. The client is borrowed. Use the
// Config given to New, so a rehearsal is registered with its merge setting before a branch of it
// starts, and the application's declared rehearsals (Application.Rehearsals) to run work entered
// in a branch of a rehearsal with the rehearsal's configuration.
func NewBranches(client *chronicle.Client, config Config, declared *rehearsals.Set) (*Branches, error) {
	if client == nil || strings.TrimSpace(string(config.Store)) == "" {
		return nil, integration.ErrInvalid
	}
	production := func(ctx context.Context, namespace chronicle.Namespace) (*chronicle.Branches, error) {
		store, err := client.EventStore(ctx, config.Store, chronicle.WithNamespace(namespace))
		if err != nil {
			return nil, err
		}
		return store.Branches(), nil
	}
	registered, err := newRegistrations(config.Rehearsals, config.Logger, func(ctx context.Context, namespace chronicle.Namespace, rehearsal branches.RehearsalName, allowMerge bool) error {
		catalog, err := production(ctx, namespace)
		if err != nil {
			return err
		}
		return catalog.RegisterRehearsal(ctx, rehearsal, allowMerge)
	})
	if err != nil {
		return nil, err
	}
	return &Branches{config: config, declared: declared, rehearsals: registered, production: func(ctx context.Context, namespace chronicle.Namespace) (catalog, error) {
		return production(ctx, namespace)
	}}, nil
}

// Start starts a branch with the name and the id the application supplies, and the required
// lease. Tags help finding it. When the work runs in a rehearsal the branch is a branch of that
// rehearsal, which is registered with its merge setting first; otherwise it is a branch of
// production, a snapshot at this point. Work that runs in a branch is refused with
// integration.ErrBranchCannotStartInABranch.
func (b *Branches) Start(ctx context.Context, name branches.Name, id branches.ID, lease branches.Lease, tags ...string) (*Branch, error) {
	if ctx == nil {
		return nil, integration.ErrInvalid
	}
	if rehearsal := rehearsals.FromContext(ctx); !rehearsal.IsProduction() {
		return b.StartFromRehearsal(ctx, rehearsal.Name(), name, id, lease, tags...)
	}
	if err := b.refuseInABranch(ctx, name); err != nil {
		return nil, err
	}
	production, _, err := b.catalog(ctx)
	if err != nil {
		return nil, err
	}
	return b.wrap(production.Start(ctx, name, id, lease, tags...))
}

// StartFromRehearsal starts a branch of a named rehearsal, whatever the work runs in, after
// registering the rehearsal with its merge setting. Work that runs in a branch is refused with
// integration.ErrBranchCannotStartInABranch.
func (b *Branches) StartFromRehearsal(ctx context.Context, rehearsal rehearsals.Name, name branches.Name, id branches.ID, lease branches.Lease, tags ...string) (*Branch, error) {
	if err := b.refuseInABranch(ctx, name); err != nil {
		return nil, err
	}
	if !rehearsals.ValidName(string(rehearsal)) {
		return nil, fmt.Errorf("%w: rehearsal %q", integration.ErrInvalid, rehearsal)
	}
	if declared, ok := b.declared.Lookup(string(rehearsal)); ok {
		rehearsal = declared.Name
	}
	production, namespace, err := b.catalog(ctx)
	if err != nil {
		return nil, err
	}
	b.rehearsals.ensure(ctx, namespace, string(rehearsal))
	return b.wrap(production.StartFromRehearsal(ctx, branches.RehearsalName(rehearsal), name, id, lease, tags...))
}

// Get returns the branch with the name and id. The boolean is false when Chronicle knows no such
// branch.
func (b *Branches) Get(ctx context.Context, name branches.Name, id branches.ID) (*Branch, bool, error) {
	production, _, err := b.catalog(ctx)
	if err != nil {
		return nil, false, err
	}
	branch, found, err := production.Get(ctx, name, id)
	if err != nil || !found {
		return nil, found, err
	}
	return &Branch{Branch: branch, declared: b.declared}, true, nil
}

// ListOpen returns the branches with the name that have not ended, as .NET's GetOpen does.
func (b *Branches) ListOpen(ctx context.Context, name branches.Name) ([]*Branch, error) {
	production, _, err := b.catalog(ctx)
	if err != nil {
		return nil, err
	}
	open, err := production.ListOpen(ctx, name)
	if err != nil {
		return nil, err
	}
	result := make([]*Branch, 0, len(open))
	for _, branch := range open {
		result = append(result, &Branch{Branch: branch, declared: b.declared})
	}
	return result, nil
}

// MergeRehearsal appends a rehearsal's events to production, or only those at the given sequence
// numbers, and deletes the rehearsal. Chronicle refuses it unless the rehearsal was registered
// with AllowMerge.
func (b *Branches) MergeRehearsal(ctx context.Context, rehearsal rehearsals.Name, sequenceNumbers ...events.SequenceNumber) error {
	if declared, ok := b.declared.Lookup(string(rehearsal)); ok {
		rehearsal = declared.Name
	}
	production, _, err := b.catalog(ctx)
	if err != nil {
		return err
	}
	return production.MergeRehearsal(ctx, branches.RehearsalName(rehearsal), sequenceNumbers...)
}

func (b *Branches) refuseInABranch(ctx context.Context, name branches.Name) error {
	if ctx == nil {
		return integration.ErrInvalid
	}
	if branch, ok := integration.BranchFrom(ctx); ok {
		return fmt.Errorf("%w: the branch %q cannot be started from %q", integration.ErrBranchCannotStartInABranch, name, branch)
	}
	return nil
}

// catalog returns the branches of the production namespace of the work's tenant.
func (b *Branches) catalog(ctx context.Context) (catalog, chronicle.Namespace, error) {
	if b == nil || ctx == nil {
		return nil, "", integration.ErrInvalid
	}
	tenant, ok := tenancy.TenantFrom(ctx)
	if !ok {
		tenant = tenancy.Default()
	}
	namespace, err := namespaceFor(b.config, tenant)
	if err != nil {
		return nil, "", err
	}
	if strings.TrimSpace(string(namespace)) == "" || strings.Contains(string(namespace), integration.RehearsalSeparator) {
		return nil, "", integration.ErrMismatch
	}
	production, err := b.production(ctx, namespace)
	if err != nil {
		return nil, "", err
	}
	return production, namespace, nil
}

func (b *Branches) wrap(branch *chronicle.Branch, err error) (*Branch, error) {
	if err != nil {
		return nil, err
	}
	return &Branch{Branch: branch, declared: b.declared}, nil
}

// Branch is a snapshot of a branch Chronicle reported, with what Arc adds to work in it: Enter
// runs work in the branch and ReadModelOverlay tells a read-model store how to read it. Renew,
// Discard and Merge return a new snapshot. It is safe for concurrent use.
type Branch struct {
	*chronicle.Branch
	declared *rehearsals.Set
}

// Rehearsal returns the rehearsal the branch was started from, as the application declares it,
// or the empty name for a branch of production.
func (b *Branch) Rehearsal() rehearsals.Name {
	origin := b.Origin()
	if origin == "" || strings.EqualFold(origin, mainOrigin) {
		return ""
	}
	if declared, ok := b.declared.Lookup(origin); ok {
		return declared.Name
	}
	return rehearsals.Name(origin)
}

// Renew extends the lease from now, including during the grace period of an expired branch.
func (b *Branch) Renew(ctx context.Context) (*Branch, error) {
	return b.wrap(b.Branch.Renew(ctx))
}

// Discard ends the branch without merging it.
func (b *Branch) Discard(ctx context.Context) (*Branch, error) {
	return b.wrap(b.Branch.Discard(ctx))
}

// Merge appends the branch's events to its origin, or only those at the given sequence numbers,
// and ends the branch. Merging is append-only; Chronicle rejects conflicts.
func (b *Branch) Merge(ctx context.Context, sequenceNumbers ...events.SequenceNumber) (*Branch, error) {
	return b.wrap(b.Branch.Merge(ctx, sequenceNumbers...))
}

// Enter returns ctx running in the branch: Arc commands executed with it append to the branch
// and read their keyed read models from it, in the rehearsal of a branch of a rehearsal, and
// starting another branch is refused. See integration.EnterBranch.
func (b *Branch) Enter(ctx context.Context) (context.Context, error) {
	return integration.EnterBranch(ctx, b.declared, integration.Namespace(b.Namespace()))
}

// ReadModelOverlay returns what a read-model store needs to read the branch's read models over
// its origin's: the branch's identifier, the rehearsal it was started from (empty for
// production) and, for a branch of production, the sequence number production is read at. A
// branch of production reads production as it was when the branch started; a branch of a
// rehearsal reads the rehearsal as it is now. The results match mongodb.BranchOverlay, so
// mongodb.BranchOverlay(branch.ReadModelOverlay()) gives the MongoDB overlay to enter.
func (b *Branch) ReadModelOverlay() (id string, rehearsal rehearsals.Name, forkPoint *uint64) {
	rehearsal = b.Rehearsal()
	if rehearsal.IsProduction() {
		if point := b.ForkPoint(); point.IsActualValue() {
			value := uint64(point)
			forkPoint = &value
		}
	}
	return string(b.ID()), rehearsal, forkPoint
}

func (b *Branch) wrap(branch *chronicle.Branch, err error) (*Branch, error) {
	if err != nil {
		return nil, err
	}
	return &Branch{Branch: branch, declared: b.declared}, nil
}
