// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package auditing_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"testing"

	"github.com/cratis/arc.go/auditing"
)

type events struct {
	name       string
	attributes map[string]string
}

func (e *events) Tag(context.Context, ...slog.Attr) {}

func (e *events) Event(_ context.Context, name string, attributes ...slog.Attr) {
	e.name = name
	e.attributes = map[string]string{}
	for _, attribute := range attributes {
		e.attributes[attribute.Key] = attribute.Value.String()
	}
}

func TestTheLoggingAuditWritesAStableEventAndASpanEvent(t *testing.T) {
	var logs bytes.Buffer
	span := &events{}
	audit := auditing.Logging(slog.New(slog.NewJSONHandler(&logs, nil)), span)
	if err := audit.Record(t.Context(), auditing.Record{Action: auditing.RehearsalSelectionConfirmed, Subject: "ada", Tenant: "acme", Rehearsal: "Staging", Detail: "narrow"}); err != nil {
		t.Fatal(err)
	}
	var entry map[string]any
	if err := json.Unmarshal(logs.Bytes(), &entry); err != nil {
		t.Fatal(err)
	}
	assertConfirmedRehearsalAuditEntry(t, entry)
	switch {
	case span.name != auditing.SpanEvent,
		span.attributes[auditing.AttributeAction] != "RehearsalSelectionConfirmed",
		span.attributes[auditing.AttributeRehearsal] != "Staging":
		t.Fatal(span)
	}
}

func TestTheLoggingAuditCarriesTheRefusal(t *testing.T) {
	var logs bytes.Buffer
	span := &events{}
	audit := auditing.Logging(slog.New(slog.NewJSONHandler(&logs, nil)), span)
	if err := audit.Record(t.Context(), auditing.Record{Action: auditing.RehearsalSelectionRefused, Subject: "ada", Rehearsal: "Staging", Refusal: "not-available"}); err != nil {
		t.Fatal(err)
	}
	var entry map[string]any
	err := json.Unmarshal(logs.Bytes(), &entry)
	switch {
	case err != nil, entry["refusal"] != "not-available", span.attributes[auditing.AttributeRefusal] != "not-available":
		t.Fatal(entry, span, err)
	}
}

func TestActionsKeepTheirSharedEventIds(t *testing.T) {
	for action, id := range map[auditing.Action]int{
		auditing.RehearsalSelectionConfirmed: 9100, auditing.RehearsalSelectionRefused: 9101, auditing.RehearsalRevalidationRefused: 9102,
		auditing.TenantSelectionConfirmed: 9103, auditing.TenantSelectionRefused: 9104, auditing.TenantRevalidationRefused: 9105,
		auditing.NonDefaultContextAccepted: 9106, auditing.AvailabilityOverridesUsed: 9107,
	} {
		if int(action) != id {
			t.Fatal(action, id)
		}
	}
}

type rehearsalAuditField struct {
	key   string
	value any
}

func assertConfirmedRehearsalAuditEntry(t *testing.T, entry map[string]any) {
	t.Helper()
	for _, field := range []rehearsalAuditField{
		{"level", "INFO"},
		{"category", "audit"},
		{"eventId", float64(9100)},
		{"action", "RehearsalSelectionConfirmed"},
		{"subject", "ada"},
		{"tenant", "acme"},
		{"rehearsal", "Staging"},
		{"detail", "narrow"},
	} {
		if entry[field.key] != field.value {
			t.Fatal(entry)
		}
	}
}
