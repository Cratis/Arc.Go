// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package sdk

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/cratis/arc.go/auditing"
	integration "github.com/cratis/arc.go/integrations/chronicle"
	"github.com/cratis/arc.go/tenancy"
	"github.com/cratis/chronicle.go"
	"github.com/cratis/chronicle.go/events"
	"github.com/cratis/chronicle.go/eventsequences"
)

// AnonymousEventSource is the event source of an action audited without a caller.
const AnonymousEventSource events.SourceID = "anonymous"

// The events NewAudit appends, one per audited action. Their identifiers and properties are those
// every Arc appends, so the trail reads the same whichever Arc wrote it.
type (
	// RehearsalSelectionConfirmed is appended when AuthProxy's selection of a rehearsal is confirmed.
	RehearsalSelectionConfirmed struct {
		Tenant    string `json:"tenant"`
		Rehearsal string `json:"rehearsal"`
		Detail    string `json:"detail"`
	}
	// RehearsalSelectionRefused is appended when the selection of a rehearsal is refused.
	RehearsalSelectionRefused struct {
		Tenant    string `json:"tenant"`
		Rehearsal string `json:"rehearsal"`
		Detail    string `json:"detail"`
		// Refusal is why: not-available, forbidden, switching-not-allowed or undeclared.
		Refusal string `json:"refusal"`
	}
	// RehearsalRevalidationRefused is appended when a selected rehearsal is refused on revalidation.
	RehearsalRevalidationRefused struct {
		Tenant    string `json:"tenant"`
		Rehearsal string `json:"rehearsal"`
		Detail    string `json:"detail"`
		// Refusal is why: not-available, forbidden, switching-not-allowed or undeclared.
		Refusal string `json:"refusal"`
	}
	// TenantSelectionConfirmed is appended when the selection of a tenant is confirmed.
	TenantSelectionConfirmed struct {
		Tenant    string `json:"tenant"`
		Rehearsal string `json:"rehearsal"`
		Detail    string `json:"detail"`
	}
	// TenantSelectionRefused is appended when the selection of a tenant is refused.
	TenantSelectionRefused struct {
		Tenant    string `json:"tenant"`
		Rehearsal string `json:"rehearsal"`
		Detail    string `json:"detail"`
	}
	// TenantRevalidationRefused is appended when a selected tenant is refused on revalidation.
	TenantRevalidationRefused struct {
		Tenant    string `json:"tenant"`
		Rehearsal string `json:"rehearsal"`
		Detail    string `json:"detail"`
	}
	// NonDefaultContextAccepted is appended when a request runs in a rehearsal accepted directly.
	NonDefaultContextAccepted struct {
		Tenant    string `json:"tenant"`
		Rehearsal string `json:"rehearsal"`
		Detail    string `json:"detail"`
	}
	// AvailabilityOverridesUsed is appended when a request applies availability overrides.
	AvailabilityOverridesUsed struct {
		Tenant    string `json:"tenant"`
		Rehearsal string `json:"rehearsal"`
		Detail    string `json:"detail"`
	}
)

// RegisterAuditEvents registers the events NewAudit appends. Register them before NewClient.
func RegisterAuditEvents(registry *chronicle.Registry) error {
	for _, register := range []func(*chronicle.Registry) error{
		registerAudit[RehearsalSelectionConfirmed], registerAudit[RehearsalSelectionRefused], registerAudit[RehearsalRevalidationRefused],
		registerAudit[TenantSelectionConfirmed], registerAudit[TenantSelectionRefused], registerAudit[TenantRevalidationRefused],
		registerAudit[NonDefaultContextAccepted], registerAudit[AvailabilityOverridesUsed],
	} {
		if err := register(registry); err != nil {
			return err
		}
	}
	return nil
}

func registerAudit[T any](registry *chronicle.Registry) error {
	name := fmt.Sprintf("%T", *new(T))
	_, err := chronicle.RegisterEvent[T](registry, events.WithID(events.TypeID(name[strings.LastIndex(name, ".")+1:])), events.WithGeneration(1))
	return err
}

// auditEventFor returns the event of an audited action.
func auditEventFor(record auditing.Record) (any, error) {
	if event := rehearsalAuditEventFor(record); event != nil {
		return event, nil
	}
	switch record.Action {
	case auditing.TenantSelectionConfirmed:
		return TenantSelectionConfirmed{record.Tenant, record.Rehearsal, record.Detail}, nil
	case auditing.TenantSelectionRefused:
		return TenantSelectionRefused{record.Tenant, record.Rehearsal, record.Detail}, nil
	case auditing.TenantRevalidationRefused:
		return TenantRevalidationRefused{record.Tenant, record.Rehearsal, record.Detail}, nil
	case auditing.NonDefaultContextAccepted:
		return NonDefaultContextAccepted{record.Tenant, record.Rehearsal, record.Detail}, nil
	case auditing.AvailabilityOverridesUsed:
		return AvailabilityOverridesUsed{record.Tenant, record.Rehearsal, record.Detail}, nil
	default:
		return nil, fmt.Errorf("%w: the audited action %s has no event to append", integration.ErrUnsupported, record.Action)
	}
}

func rehearsalAuditEventFor(record auditing.Record) any {
	switch record.Action {
	case auditing.RehearsalSelectionConfirmed:
		return RehearsalSelectionConfirmed{record.Tenant, record.Rehearsal, record.Detail}
	case auditing.RehearsalSelectionRefused:
		return RehearsalSelectionRefused{Tenant: record.Tenant, Rehearsal: record.Rehearsal, Detail: record.Detail, Refusal: record.Refusal}
	case auditing.RehearsalRevalidationRefused:
		return RehearsalRevalidationRefused{Tenant: record.Tenant, Rehearsal: record.Rehearsal, Detail: record.Detail, Refusal: record.Refusal}
	default:
		return nil
	}
}

type chronicleAudit struct {
	inner auditing.Audit
	log   func(ctx context.Context, namespace chronicle.Namespace) (*eventsequences.Sequence, error)
	space func(tenancy.ID) (chronicle.Namespace, error)
}

// NewAudit returns an audit that records each action with inner, such as auditing.Logging, then
// appends it as an event to production's event log of the request's tenant, with the caller's
// subject as event source (AnonymousEventSource without one). The trail stays in production, so
// it outlives a rehearsal being reset or merged. Register the events with RegisterAuditEvents
// before NewClient; NewAudit refuses a client without them. The client is borrowed. Set the
// result as arc.Options.Audit; Arc logs a failed append and never fails the request.
func NewAudit(client *chronicle.Client, config Config, inner auditing.Audit) (auditing.Audit, error) {
	if !validAuditSetup(client, config.Store, inner) {
		return nil, integration.ErrInvalid
	}
	catalog, _, err := client.Catalogs(config.Store)
	if err != nil {
		return nil, err
	}
	for _, event := range []any{RehearsalSelectionConfirmed{}, RehearsalSelectionRefused{}, RehearsalRevalidationRefused{}, TenantSelectionConfirmed{}, TenantSelectionRefused{}, TenantRevalidationRefused{}, NonDefaultContextAccepted{}, AvailabilityOverridesUsed{}} {
		if _, ok := catalog.Lookup(event); !ok {
			return nil, fmt.Errorf("%w: register the audit events with sdk.RegisterAuditEvents before NewClient", integration.ErrNotRegistered)
		}
	}
	return chronicleAudit{inner: inner, space: func(tenant tenancy.ID) (chronicle.Namespace, error) { return namespaceFor(config, tenant) }, log: func(ctx context.Context, namespace chronicle.Namespace) (*eventsequences.Sequence, error) {
		store, err := client.EventStore(ctx, config.Store, chronicle.WithNamespace(namespace))
		if err != nil {
			return nil, err
		}
		return store.EventLog(), nil
	}}, nil
}

func validAuditSetup(client *chronicle.Client, store chronicle.StoreName, inner auditing.Audit) bool {
	return client != nil && inner != nil && strings.TrimSpace(string(store)) != ""
}

func (a chronicleAudit) Record(ctx context.Context, record auditing.Record) error {
	if err := a.inner.Record(ctx, record); err != nil {
		return err
	}
	event, err := auditEventFor(record)
	if err != nil {
		return err
	}
	tenant, _ := tenancy.TenantFrom(ctx)
	namespace, err := a.space(tenant)
	if err != nil {
		return err
	}
	log, err := a.log(ctx, namespace)
	if err != nil {
		return err
	}
	source := AnonymousEventSource
	if record.Subject != "" {
		source = events.SourceID(record.Subject)
	}
	result, err := log.Append(ctx, source, event)
	if err != nil {
		return err
	}
	if result.Disposition != eventsequences.Committed {
		return errors.Join(integration.ErrUnsupported, result.Err())
	}
	return nil
}
