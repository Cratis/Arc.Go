// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package arc

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/cratis/arc.go/auditing"
	"github.com/cratis/arc.go/authorization"
	"github.com/cratis/arc.go/identity"
	boundary "github.com/cratis/arc.go/internal/pipeline"
	"github.com/cratis/arc.go/rehearsals"
	"github.com/cratis/arc.go/tenancy"
)

// The rehearsal routes Arc serves.
const (
	rehearsalsPath          = "/.cratis/rehearsals"
	selectableRehearsalPath = "/.cratis/rehearsals/selectable"
)

// WithRehearsal declares a rehearsal: a stage inside the production deployment that an
// authorized caller selects per request with the x-cratis-rehearsal header. Outside Development
// a caller selects it when the application allows rehearsal switching and the caller passes the
// gates the rehearsal declares in Access: availability first, then authorization. It wraps
// rehearsals.ErrInvalidName, rehearsals.ErrDuplicate or rehearsals.ErrInvalidDefinition; Build
// also refuses availability gates that are not availability expressions, availability gates
// without availability, and policies that are not registered with Policies().
func (b *Builder) WithRehearsal(definition rehearsals.Definition) error {
	if b.attempted {
		return ErrFrozen
	}
	declared := append(append([]rehearsals.Definition(nil), b.rehearsals...), definition)
	if _, err := rehearsals.NewSet(declared...); err != nil {
		return err
	}
	b.rehearsals = declared
	return nil
}

// PerRehearsal keeps one instance per rehearsal of a configuration section, such as a client of
// a third party's test system, created on first use from Options.RehearsalConfiguration by
// factory. Stopping the application closes the instances that are io.Closers. Build logs, as
// information, each declared rehearsal that has no value of its own in the section and so uses
// production's.
func PerRehearsal[T any](b *Builder, section string, factory rehearsals.Factory[T]) (*rehearsals.Instances[T], error) {
	if b == nil || factory == nil || strings.TrimSpace(section) == "" {
		return nil, ErrInvalidOptions
	}
	instances := rehearsals.NewInstances(b.options.RehearsalConfiguration, section, factory)
	if err := b.AddLifecycle("rehearsals:"+section, instances); err != nil {
		return nil, err
	}
	b.rehearsalSections = append(b.rehearsalSections, section)
	return instances, nil
}

// Rehearsals returns the rehearsals the application declares.
func (a *Application) Rehearsals() *rehearsals.Set { return a.rehearsals }

func (b *Builder) buildRehearsals(a *Application, evaluator *authorization.Evaluator) error {
	set, err := rehearsals.NewSet(b.rehearsals...)
	if err != nil {
		return err
	}
	if err := a.checkRehearsalGates(set, evaluator); err != nil {
		return err
	}
	o := b.options
	a.rehearsals = set
	a.resolver = rehearsals.Resolver{Rehearsals: set, Switching: o.Switching, Policy: a.rehearsalPolicy(evaluator), Development: o.Environment == "Development"}
	a.audit = o.Audit
	if a.audit == nil {
		a.audit = auditing.Logging(o.Logger, o.Telemetry)
	}
	if o.Logger != nil {
		for _, gap := range o.RehearsalConfiguration.Gaps(set, b.rehearsalSections...) {
			o.Logger.Info("The rehearsal uses production's configuration for an integration", "rehearsal", string(gap.Rehearsal), "section", gap.Section)
		}
	}
	return nil
}

// admitRehearsal resolves the rehearsal of an authenticated request. A refused rehearsal is
// answered with 403 and the body {"refusal": "..."}, and never run in production. The refusal of
// an authenticated caller with a well-formed name is audited as RehearsalSelectionRefused.
// A request that expects a different rehearsal is answered with 409 without auditing it.
func (a *Application) admitRehearsal(w http.ResponseWriter, r *http.Request) (context.Context, bool, error) {
	ctx := r.Context()
	principal, _ := identity.PrincipalFrom(ctx)
	var resolution rehearsals.Resolution
	err := boundary.Call(ctx, func(ctx context.Context) error {
		var err error
		resolution, err = a.resolver.Resolve(ctx, r.Header, principal)
		return err
	})
	if err != nil {
		return ctx, false, err
	}
	if resolution.Refusal != rehearsals.Accepted {
		requested := resolution.Requested
		if !rehearsals.ValidName(requested) {
			requested = ""
		}
		if a.options.Logger != nil {
			a.options.Logger.WarnContext(ctx, "A request asked for a rehearsal and was refused", "path", r.URL.Path, "rehearsal", requested, "refusal", resolution.Refusal.String())
		}
		// An anonymous caller or a header that cannot name a rehearsal could otherwise write
		// arbitrary entries into the audit trail.
		if resolution.Refusal != rehearsals.Malformed && principal.IsAuthenticated() && requested != "" {
			a.record(ctx, auditing.Record{Action: auditing.RehearsalSelectionRefused, Subject: subjectOf(ctx), Tenant: tenantOf(ctx), Rehearsal: requested, Refusal: resolution.Refusal.Wire()})
		}
		a.publish(w, r, http.StatusForbidden, rehearsals.RefusalResponse{Refusal: resolution.Refusal.Wire()})
		return ctx, false, nil
	}
	if effective := unexpectedRehearsal(r.Header, resolution.Context); effective != "" {
		a.publish(w, r, http.StatusConflict, struct {
			Refusal   string `json:"refusal"`
			Effective string `json:"effective"`
		}{Refusal: "rehearsal-mismatch", Effective: effective})
		return ctx, false, nil
	}
	if resolution.OverridesDropped && a.options.Logger != nil {
		a.options.Logger.InfoContext(ctx, "A request sent availability overrides it may not apply; they were dropped", "path", r.URL.Path)
	}
	ctx = rehearsals.WithContext(ctx, resolution.Context)
	a.auditAdmitted(ctx, resolution.Context)
	return ctx, true, nil
}

// unexpectedRehearsal returns the effective rehearsal on a mismatch, or empty when the caller's
// expectation matches or it made no claim.
func unexpectedRehearsal(header http.Header, rehearsal rehearsals.Context) string {
	expected := headerValues(header, rehearsals.ExpectedRehearsalHeader)
	if len(expected) == 0 {
		return ""
	}
	effective := string(rehearsal.Name())
	if rehearsal.IsProduction() {
		effective = "production"
	}
	if len(expected) == 1 && strings.EqualFold(strings.TrimSpace(expected[0]), effective) {
		return ""
	}
	return effective
}

func (a *Application) auditAdmitted(ctx context.Context, rehearsal rehearsals.Context) {
	tenant := tenantOf(ctx)
	name := string(rehearsal.Name())
	auditing.Tag(ctx, a.options.Telemetry, tenant, name, rehearsal.IsNonDefault())
	if !rehearsal.IsNonDefault() {
		return
	}
	subject := subjectOf(ctx)
	if !rehearsal.IsProduction() && (rehearsal.Trust == rehearsals.TrustDevelopment || rehearsal.Trust == rehearsals.TrustPolicy) {
		a.record(ctx, auditing.Record{Action: auditing.NonDefaultContextAccepted, Subject: subject, Tenant: tenant, Rehearsal: name, Detail: rehearsal.Trust.String()})
	}
	if rehearsal.AvailabilityOverrides != "" && rehearsal.OverridePermission != rehearsals.PermissionNone {
		a.record(ctx, auditing.Record{Action: auditing.AvailabilityOverridesUsed, Subject: subject, Tenant: tenant, Rehearsal: name, Detail: rehearsal.OverridePermission.String()})
	}
}

// record records an audited action; a failure is logged and never fails the request.
func (a *Application) record(ctx context.Context, record auditing.Record) {
	if err := boundary.Call(ctx, func(ctx context.Context) error { return a.audit.Record(ctx, record) }); err != nil {
		a.hostFailure(ctx, fmt.Sprintf("The audited action %s could not be recorded", record.Action), err)
	}
}

func subjectOf(ctx context.Context) string {
	principal, _ := identity.PrincipalFrom(ctx)
	if !principal.IsAuthenticated() {
		return ""
	}
	if principal.ID() != "" {
		return principal.ID()
	}
	return principal.Name()
}

func tenantOf(ctx context.Context) string {
	tenant, ok := tenancy.TenantFrom(ctx)
	if !ok || !tenant.IsSet() {
		return ""
	}
	return tenant.String()
}

// selectableRehearsalsEndpoint confirms selections for AuthProxy: the rehearsals the caller may
// select and, for the asked rehearsal, how far it may override availability inside it or why it
// may not select it. It audits confirmed and refused selections and refused revalidations.
func (a *Application) selectableRehearsalsEndpoint(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	principal, _ := identity.PrincipalFrom(ctx)
	if !principal.IsAuthenticated() {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	query := r.URL.Query()
	purpose, ok := rehearsals.ParsePurpose(query.Get("purpose"))
	if !ok || len(query["purpose"]) != 1 {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	requested := strings.TrimSpace(query.Get("rehearsal"))
	var selectable rehearsals.SelectableRehearsals
	err := boundary.Call(ctx, func(ctx context.Context) error {
		var err error
		selectable, err = a.resolver.Selectable(ctx, principal, requested)
		return err
	})
	if err != nil {
		a.hostFailure(ctx, "The selectable rehearsals could not be decided", err)
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	if requested != "" {
		confirmed := false
		for _, name := range selectable.Rehearsals {
			confirmed = confirmed || strings.EqualFold(name, requested)
		}
		action := auditing.Action(0)
		switch {
		case purpose == rehearsals.PurposeSelect && confirmed:
			action = auditing.RehearsalSelectionConfirmed
		case purpose == rehearsals.PurposeSelect:
			action = auditing.RehearsalSelectionRefused
		case !confirmed:
			action = auditing.RehearsalRevalidationRefused
		}
		if action != 0 {
			// Only a valid name is recorded, so a caller cannot write arbitrary text into the audit trail.
			if !rehearsals.ValidName(requested) {
				requested = ""
			}
			refusal := ""
			if !confirmed {
				refusal = selectable.Refusal
				if refusal == "" {
					refusal = rehearsals.WireForbidden
				}
			}
			a.record(ctx, auditing.Record{Action: action, Subject: subjectOf(ctx), Tenant: tenantOf(ctx), Rehearsal: requested, Detail: selectable.OverridePermission, Refusal: refusal})
		}
	}
	a.publish(w, r, http.StatusOK, selectable)
}

// identityWithSwitching appends the request rehearsal and what the caller may switch to the
// identity GET /.cratis/me returns.
func (a *Application) identityWithSwitching(ctx context.Context, body []byte) ([]byte, error) {
	principal, _ := identity.PrincipalFrom(ctx)
	var status rehearsals.SwitchingStatus
	if err := boundary.Call(ctx, func(ctx context.Context) error {
		var err error
		status, err = a.resolver.Describe(ctx, principal, rehearsals.FromContext(ctx))
		return err
	}); err != nil {
		return nil, err
	}
	var current *string
	if rehearsal := rehearsals.FromContext(ctx); !rehearsal.IsProduction() {
		name := string(rehearsal.Name())
		current = &name
	}
	extra, err := json.Marshal(struct {
		Rehearsal *string                    `json:"rehearsal"`
		Switching rehearsals.SwitchingStatus `json:"switching"`
	}{current, status})
	if err != nil {
		return nil, err
	}
	body = bytes.TrimSpace(body)
	if len(body) < 2 || body[0] != '{' || body[len(body)-1] != '}' {
		return nil, fmt.Errorf("the identity is not a JSON object")
	}
	spliced := append([]byte(nil), body[:len(body)-1]...)
	if len(bytes.TrimSpace(body[1:len(body)-1])) > 0 {
		spliced = append(spliced, ',')
	}
	return append(spliced, extra[1:]...), nil
}
