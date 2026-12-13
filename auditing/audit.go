// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

// Package auditing records switching actions: confirmed and refused rehearsal selections,
// rehearsals accepted directly and availability overrides used.
//
// The default [Logging] audit writes a structured log record in the audit category, with the
// action as a stable event id, and adds a cratis.audit event to the request span through an
// optional [Telemetry]. Arc.Go has no OpenTelemetry dependency; an application connects its own
// tracer by implementing [Telemetry].
package auditing

import (
	"context"
	"log/slog"
	"strconv"
)

// Action is an audited action. Its value is a stable event id, shared with every Arc.
type Action int

// The audited actions.
const (
	RehearsalSelectionConfirmed  Action = 9100
	RehearsalSelectionRefused    Action = 9101
	RehearsalRevalidationRefused Action = 9102
	TenantSelectionConfirmed     Action = 9103
	TenantSelectionRefused       Action = 9104
	TenantRevalidationRefused    Action = 9105
	NonDefaultContextAccepted    Action = 9106
	AvailabilityOverridesUsed    Action = 9107
)

// String returns the name of the action, such as RehearsalSelectionConfirmed.
func (a Action) String() string {
	switch a {
	case RehearsalSelectionConfirmed:
		return "RehearsalSelectionConfirmed"
	case RehearsalSelectionRefused:
		return "RehearsalSelectionRefused"
	case RehearsalRevalidationRefused:
		return "RehearsalRevalidationRefused"
	case TenantSelectionConfirmed:
		return "TenantSelectionConfirmed"
	case TenantSelectionRefused:
		return "TenantSelectionRefused"
	case TenantRevalidationRefused:
		return "TenantRevalidationRefused"
	case NonDefaultContextAccepted:
		return "NonDefaultContextAccepted"
	case AvailabilityOverridesUsed:
		return "AvailabilityOverridesUsed"
	default:
		return "Action(" + strconv.Itoa(int(a)) + ")"
	}
}

// Record is one audited action. An empty field is absent.
type Record struct {
	Action Action
	// Subject is the caller, empty when anonymous.
	Subject string
	// Tenant is the tenant of the request, when known.
	Tenant string
	// Rehearsal is the rehearsal concerned; only a valid rehearsal name is ever recorded.
	Rehearsal string
	// Detail says more, such as the trust or the override permission.
	Detail string
	// Refusal is why a selection was refused: not-available, forbidden, switching-not-allowed or
	// undeclared.
	Refusal string
}

// Audit records audited actions. Implementations must be safe for concurrent use. A failure to
// record is logged by Arc and never fails the request.
type Audit interface {
	Record(ctx context.Context, record Record) error
}

// The names of the audit telemetry.
const (
	// Category is the log category of the default audit.
	Category = "audit"
	// SpanEvent is the name of the span event an audited action adds.
	SpanEvent = "cratis.audit"
	// AttributeTenant is the span attribute of the request tenant.
	AttributeTenant = "cratis.tenant"
	// AttributeRehearsal is the span attribute of the request rehearsal.
	AttributeRehearsal = "cratis.rehearsal"
	// AttributeSelectionElevated is the span attribute telling a request runs in a rehearsal or
	// with overrides.
	AttributeSelectionElevated = "cratis.selection.elevated"
	// AttributeAction is the span event attribute of the audited action.
	AttributeAction = "cratis.audit.action"
	// AttributeRefusal is the span event attribute of why a selection was refused.
	AttributeRefusal = "cratis.audit.refusal"
)

// Telemetry connects auditing to the application's tracer, such as OpenTelemetry: Tag sets
// attributes on the span of the request in ctx, and Event adds an event to it. Implementations
// must be safe for concurrent use and must not block.
type Telemetry interface {
	Tag(ctx context.Context, attributes ...slog.Attr)
	Event(ctx context.Context, name string, attributes ...slog.Attr)
}

// Logging returns the default audit. It writes an information record in the audit category to
// logger, which nil leaves out, and adds a cratis.audit span event through telemetry, which nil
// leaves out.
func Logging(logger *slog.Logger, telemetry Telemetry) Audit {
	return logging{logger: logger, telemetry: telemetry}
}

type logging struct {
	logger    *slog.Logger
	telemetry Telemetry
}

func (l logging) Record(ctx context.Context, record Record) error {
	if l.logger != nil {
		l.logger.LogAttrs(ctx, slog.LevelInfo, "Audit "+record.Action.String(),
			slog.String("category", Category),
			slog.Int("eventId", int(record.Action)),
			slog.String("action", record.Action.String()),
			slog.String("subject", record.Subject),
			slog.String("tenant", record.Tenant),
			slog.String("rehearsal", record.Rehearsal),
			slog.String("detail", record.Detail),
			slog.String("refusal", record.Refusal))
	}
	if l.telemetry != nil {
		attributes := []slog.Attr{
			slog.String(AttributeAction, record.Action.String()),
			slog.String(AttributeTenant, record.Tenant),
			slog.String(AttributeRehearsal, record.Rehearsal),
		}
		if record.Refusal != "" {
			attributes = append(attributes, slog.String(AttributeRefusal, record.Refusal))
		}
		l.telemetry.Event(ctx, SpanEvent, attributes...)
	}
	return nil
}

// Tag sets the request span attributes: cratis.tenant when known, cratis.rehearsal (empty for
// production) and cratis.selection.elevated. A nil telemetry does nothing.
func Tag(ctx context.Context, telemetry Telemetry, tenant, rehearsal string, elevated bool) {
	if telemetry == nil {
		return
	}
	attributes := make([]slog.Attr, 0, 3)
	if tenant != "" {
		attributes = append(attributes, slog.String(AttributeTenant, tenant))
	}
	attributes = append(attributes, slog.String(AttributeRehearsal, rehearsal), slog.Bool(AttributeSelectionElevated, elevated))
	telemetry.Tag(ctx, attributes...)
}
