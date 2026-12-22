// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package arc_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	arc "github.com/cratis/arc.go"
	"github.com/cratis/arc.go/auditing"
	"github.com/cratis/arc.go/authentication"
	"github.com/cratis/arc.go/authorization"
	"github.com/cratis/arc.go/availability"
	"github.com/cratis/arc.go/commands"
	"github.com/cratis/arc.go/identity"
	"github.com/cratis/arc.go/rehearsals"
)

type recordedAudit struct {
	mu      sync.Mutex
	records []auditing.Record
}

func (a *recordedAudit) Record(_ context.Context, record auditing.Record) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.records = append(a.records, record)
	return nil
}

func (a *recordedAudit) actions() []auditing.Action {
	a.mu.Lock()
	defer a.mu.Unlock()
	actions := []auditing.Action{}
	for _, record := range a.records {
		actions = append(actions, record.Action)
	}
	return actions
}

type recordedTelemetry struct {
	mu   sync.Mutex
	tags map[string]slog.Value
}

func (r *recordedTelemetry) Tag(_ context.Context, attributes ...slog.Attr) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, attribute := range attributes {
		r.tags[attribute.Key] = attribute.Value
	}
}

func (r *recordedTelemetry) Event(context.Context, string, ...slog.Attr) {}

var rehearser = identity.NewPrincipal(identity.PrincipalData{ID: "ada", Name: "Ada", AuthenticationType: "test", Roles: []string{"Rehearser"}})

func rehearsalApp(t *testing.T, options arc.Options, memory *availability.InMemory) *arc.Application {
	t.Helper()
	options.Namespace = "Fleet.Vessels"
	options.Authentication = []authentication.Handler{authentication.HostPrincipal()}
	options.Availability = &availability.Options{
		Definition: availability.Definition{
			Audiences: map[string]string{"Preview": "Early access", "Plus": "The paid plan"},
			Parts:     map[string][]availability.Expression{"Fleet.Vessels.dockVessel": {availability.AvailableFor("Preview")}},
		},
		AudienceSource:   memory,
		SuspensionSource: memory,
	}
	b, err := arc.NewBuilder(options)
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Policies().Register("RehearsalUsers", authorization.PolicyFunc(func(_ context.Context, value authorization.Context) (authorization.Decision, error) {
		return rehearsalSpecPolicy(value)
	}), authorization.PolicyOptions{}); err != nil {
		t.Fatal(err)
	}
	registerTestRehearsals(t, b)
	if err := commands.Register[dockVessel](b, commands.Invoke(func(context.Context, *commands.Invocation, dockVessel) (string, error) { return "docked", nil }), commands.WithPath[dockVessel]("/dock")); err != nil {
		t.Fatal(err)
	}
	a, err := buildStarted(t, b)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func rehearsalSpecPolicy(value authorization.Context) (authorization.Decision, error) {
	switch {
	case value.Target.Kind != authorization.Rehearsal,
		value.Resource.(rehearsals.Definition).Name != rehearsals.Name(value.Target.Identity),
		!value.Principal.HasRole("Rehearser"):
		return authorization.Deny("not a rehearser"), nil
	}
	return authorization.Allow(), nil
}

func registerTestRehearsals(t *testing.T, b *arc.Builder) {
	t.Helper()
	users := rehearsals.Gates{Authorize: "RehearsalUsers"}
	for _, definition := range []rehearsals.Definition{
		{Name: "Staging", Description: "Against partners' test systems", Grants: []string{"Preview", "Undeclared"},
			Access:    rehearsals.Gates{Available: []rehearsals.AvailabilityGate{availability.AvailableFor("Plus")}, Authorize: "RehearsalUsers"},
			Overrides: rehearsals.Overrides{Permission: rehearsals.PermissionNarrow, Gates: users}},
		{Name: "Trial", Suspends: []string{"Fleet/Vessels"}},
	} {
		if err := b.WithRehearsal(definition); err != nil {
			t.Fatal(err)
		}
	}
}

type rehearsalRequests struct {
	app *arc.Application
}

func send(a *arc.Application, method, path string, principal *identity.Principal, headers ...string) *httptest.ResponseRecorder {
	return rehearsalRequests{app: a}.send(method, path, principal, headers...)
}

func (host rehearsalRequests) send(method, path string, principal *identity.Principal, headers ...string) *httptest.ResponseRecorder {
	var body *strings.Reader
	if method == "POST" {
		body = strings.NewReader(`{"vesselId":"v1"}`)
	} else {
		body = strings.NewReader("")
	}
	r := httptest.NewRequest(method, path, body)
	r.Header.Set("Content-Type", "application/json")
	for i := 0; i < len(headers); i += 2 {
		r.Header.Add(headers[i], headers[i+1])
	}
	if principal != nil {
		r = r.WithContext(identity.WithPrincipal(r.Context(), *principal))
	}
	w := httptest.NewRecorder()
	host.app.ServeHTTP(w, r)
	return w
}

func TestWithRehearsalRefusesInvalidAndDuplicateNames(t *testing.T) {
	b, err := arc.NewBuilder(arc.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if err := b.WithRehearsal(rehearsals.Definition{Name: "Main"}); !errors.Is(err, rehearsals.ErrInvalidName) {
		t.Fatal(err)
	}
	if err := b.WithRehearsal(rehearsals.Definition{Name: "Staging"}); err != nil {
		t.Fatal(err)
	}
	if err := b.WithRehearsal(rehearsals.Definition{Name: "STAGING"}); !errors.Is(err, rehearsals.ErrDuplicate) {
		t.Fatal(err)
	}
}

func TestADevelopmentHostRunsARequestInTheRehearsalItAsksFor(t *testing.T) {
	memory := availability.NewInMemory()
	a := rehearsalApp(t, arc.Options{Environment: "Development"}, memory)

	requests := rehearsalRequests{app: a}
	switch w := requests.send("POST", "/dock", nil); {
	case w.Code != 403, !strings.Contains(w.Body.String(), "NotAvailable"):
		t.Fatal("production does not grant the preview", w.Code, w.Body.String())
	}
	if w := requests.send("POST", "/dock", nil, rehearsals.Header, "staging"); w.Code != 200 {
		t.Fatal("the preset grants the preview", w.Code, w.Body.String())
	}
	memory.GrantToSystem("Preview")
	switch w := requests.send("POST", "/dock", nil, rehearsals.Header, "Trial"); {
	case w.Code != 403, !strings.Contains(w.Body.String(), "Suspended"):
		t.Fatal("the preset suspends the part", w.Code, w.Body.String())
	}
	switch w := requests.send("POST", "/dock", nil, rehearsals.Header, "Elsewhere"); {
	case w.Code != 403, w.Body.String() != `{"refusal":"undeclared"}`:
		t.Fatal("an undeclared rehearsal is refused, never run in production", w.Code, w.Body.String())
	}
	memory.WithdrawFromSystem("Preview")
	memory.GrantToRehearsal("TRIAL", "Preview")
	memory.SuspendIn("Staging", "Fleet")
	switch w := requests.send("POST", "/dock", nil, rehearsals.Header, "Staging"); {
	case w.Code != 403, !strings.Contains(w.Body.String(), "Suspended"):
		t.Fatal("an operator suspends for one rehearsal", w.Code, w.Body.String())
	}
	switch w := requests.send("POST", "/dock", nil); {
	case w.Code != 403, !strings.Contains(w.Body.String(), "NotAvailable"):
		t.Fatal("a rehearsal grant stays in the rehearsal", w.Code, w.Body.String())
	}
}

func TestAvailabilityOverridesApplyPerRequest(t *testing.T) {
	memory := availability.NewInMemory()
	a := rehearsalApp(t, arc.Options{Environment: "Development"}, memory)

	requests := rehearsalRequests{app: a}
	w := requests.send("GET", availability.ModelPath, nil)
	var model availability.Model
	switch err := json.Unmarshal(w.Body.Bytes(), &model); {
	case err != nil, w.Code != 200:
		t.Fatal(w.Code, w.Body.String())
	}
	want := availability.NewOverrideManifest([]string{"Plus", "Preview"}, []string{"Fleet", "Fleet/Vessels"})
	switch {
	case model.ManifestVersion != want.Version, strings.Join(model.Entries, ",") != "audience:Plus,audience:Preview,part:Fleet,part:Fleet/Vessels", len(model.Audiences) != 2, model.Audiences[1] != (availability.AudienceModel{Name: "Preview", Description: "Early access"}):
		t.Fatal(w.Body.String())
	}
	on := availability.EncodeOverrides(want, map[string]availability.Switch{"audience:Preview": availability.SwitchOn})
	if w := requests.send("POST", "/dock", nil, rehearsals.AvailabilityOverridesHeader, on); w.Code != 200 {
		t.Fatal("an override switches the audience on for this request", w.Code, w.Body.String())
	}
	if w := requests.send("POST", "/dock", nil); w.Code != 403 {
		t.Fatal("overrides are never kept", w.Code)
	}
	off := availability.EncodeOverrides(want, map[string]availability.Switch{"part:Fleet/Vessels": availability.SwitchOff})
	switch w := requests.send("POST", "/dock", nil, rehearsals.Header, "Staging", rehearsals.AvailabilityOverridesHeader, off); {
	case w.Code != 403, !strings.Contains(w.Body.String(), "NotAvailable"):
		t.Fatal("an override switches the part off over the preset", w.Code, w.Body.String())
	}
	if w := requests.send("GET", availability.ModelPath, nil, rehearsals.AvailabilityOverridesHeader, off); !strings.Contains(w.Body.String(), `"disabledPaths":["Fleet/Vessels"]`) {
		t.Fatal("the model reports the overrides of the request", w.Body.String())
	}
	switch w := requests.send("POST", "/dock", nil, rehearsals.AvailabilityOverridesHeader, "v1.0123456789abcdef.AQ"); {
	case w.Code != 403, !strings.Contains(w.Body.String(), "NotAvailable"):
		t.Fatal("overrides against another manifest are dropped, never failing the request", w.Code, w.Body.String())
	}
}

func TestAProductionHostNeedsTheLockAvailabilityAndThePolicy(t *testing.T) {
	memory := availability.NewInMemory()
	audit := &recordedAudit{}
	telemetry := &recordedTelemetry{tags: map[string]slog.Value{}}
	closed := rehearsalApp(t, arc.Options{}, memory)
	switch w := (rehearsalRequests{app: closed}).send("POST", "/dock", &rehearser, rehearsals.Header, "Staging"); {
	case w.Code != 403, w.Body.String() != `{"refusal":"switching-not-allowed"}`:
		t.Fatal("the application lock is closed by default", w.Code, w.Body.String())
	}
	open := rehearsalApp(t, arc.Options{Audit: audit, Telemetry: telemetry, Switching: rehearsals.SwitchingOptions{AllowRehearsalSwitching: true}}, memory)
	switch w := (rehearsalRequests{app: open}).send("POST", "/dock", &rehearser, rehearsals.Header, "Staging"); {
	case w.Code != 403, w.Body.String() != `{"refusal":"not-available"}`:
		t.Fatal("the rehearsal is available for Plus only", w.Code, w.Body.String())
	}
	assertRehearsalSelectionRefusals(t, open, memory, audit)
	audit.records = nil
	assertAcceptedRehearsalSelection(t, open, audit, telemetry)
	assertRehearsalOverrideNarrowing(t, open)
}

func assertRehearsalSelectionRefusals(t *testing.T, open *arc.Application, memory *availability.InMemory, audit *recordedAudit) {
	t.Helper()
	memory.GrantToRehearsal("Staging", "Plus")
	requests := rehearsalRequests{app: open}
	switch w := requests.send("POST", "/dock", &rehearser, rehearsals.Header, "Staging"); {
	case w.Code != 403, w.Body.String() != `{"refusal":"not-available"}`:
		t.Fatal("a rehearsal cannot grant access to itself", w.Code, w.Body.String())
	}
	memory.GrantToUser("ada", "Plus")
	memory.GrantToUser("bob", "Plus")
	other := identity.NewPrincipal(identity.PrincipalData{ID: "bob", AuthenticationType: "test"})
	switch w := requests.send("POST", "/dock", &other, rehearsals.Header, "Staging"); {
	case w.Code != 403, w.Body.String() != `{"refusal":"forbidden"}`:
		t.Fatal("the policy refuses a caller without the role", w.Code, w.Body.String())
	}
	switch w := requests.send("POST", "/dock", &rehearser, rehearsals.Header, "Trial"); {
	case w.Code != 403, w.Body.String() != `{"refusal":"forbidden"}`:
		t.Fatal("a rehearsal without gates cannot be selected", w.Code, w.Body.String())
	}
	switch refused := audit.records; {
	case len(refused) != 4, refused[0].Action != auditing.RehearsalSelectionRefused, refused[0].Refusal != "not-available", refused[2].Subject != "bob", refused[2].Refusal != "forbidden", refused[3].Rehearsal != "Trial":
		t.Fatal(refused)
	}
}

func assertAcceptedRehearsalSelection(t *testing.T, open *arc.Application, audit *recordedAudit, telemetry *recordedTelemetry) {
	t.Helper()
	requests := rehearsalRequests{app: open}
	if w := requests.send("POST", "/dock", &rehearser, rehearsals.Header, "Staging"); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	switch actions := audit.actions(); {
	case len(actions) != 1, actions[0] != auditing.NonDefaultContextAccepted, audit.records[0].Rehearsal != "Staging", audit.records[0].Detail != "Policy", audit.records[0].Subject != "ada":
		t.Fatal(audit.records)
	}
	switch {
	case telemetry.tags[auditing.AttributeRehearsal].String() != "Staging", !telemetry.tags[auditing.AttributeSelectionElevated].Bool():
		t.Fatal(telemetry.tags)
	}
	switch w := requests.send("POST", "/dock", &rehearser); {
	case w.Code != 403, len(audit.actions()) != 1, telemetry.tags[auditing.AttributeSelectionElevated].Bool():
		t.Fatal("production is neither elevated nor audited", w.Code, audit.records)
	}
}

func assertRehearsalOverrideNarrowing(t *testing.T, open *arc.Application) {
	t.Helper()
	off := availability.EncodeOverrides(open.Availability().OverrideManifest(), map[string]availability.Switch{"part:Fleet/Vessels": availability.SwitchOff})
	on := availability.EncodeOverrides(open.Availability().OverrideManifest(), map[string]availability.Switch{"audience:Preview": availability.SwitchOn})
	requests := rehearsalRequests{app: open}
	if w := requests.send("POST", "/dock", &rehearser, rehearsals.AvailabilityOverridesHeader, on); w.Code != 403 {
		t.Fatal("production always runs as declared", w.Code)
	}
	switch w := requests.send("POST", "/dock", &rehearser, rehearsals.Header, "Staging", rehearsals.AvailabilityOverridesHeader, off); {
	case w.Code != 403, !strings.Contains(w.Body.String(), "NotAvailable"):
		t.Fatal("the rehearsal allows narrowing", w.Code, w.Body.String())
	}
	if w := requests.send("GET", "/.cratis/me", &rehearser, rehearsals.Header, "Staging"); !strings.Contains(w.Body.String(), `"overrides":"narrow"`) {
		t.Fatal(w.Body.String())
	}
}

func TestBuildRefusesRehearsalGatesItCannotEvaluate(t *testing.T) {
	for name, definition := range map[string]rehearsals.Definition{
		"an unregistered policy":           {Name: "Staging", Access: rehearsals.Gates{Authorize: "Nobody"}},
		"an unregistered overrides policy": {Name: "Staging", Overrides: rehearsals.Overrides{Permission: rehearsals.PermissionWiden, Gates: rehearsals.Gates{Authorize: "Nobody"}}},
		"a gate that is not an expression": {Name: "Staging", Access: rehearsals.Gates{Available: []rehearsals.AvailabilityGate{"Plus"}}},
		"a gate without availability":      {Name: "Staging", Access: rehearsals.Gates{Available: []rehearsals.AvailabilityGate{availability.AvailableFor("Plus")}}},
	} {
		b, err := arc.NewBuilder(arc.Options{})
		if err != nil {
			t.Fatal(err)
		}
		if err := b.WithRehearsal(definition); err != nil {
			t.Fatal(err)
		}
		if _, err := b.Build(); !errors.Is(err, rehearsals.ErrInvalidDefinition) {
			t.Fatal(name, err)
		}
	}
}

func TestTheSelectableEndpointConfirmsAndAuditsSelections(t *testing.T) {
	memory := availability.NewInMemory()
	if w := (rehearsalRequests{app: rehearsalApp(t, arc.Options{}, memory)}).send("GET", "/.cratis/rehearsals/selectable?purpose=select", &rehearser); w.Code != 404 {
		t.Fatal("not mapped while nothing is switchable", w.Code)
	}
	audit := &recordedAudit{}
	memory.GrantToUser("ada", "Plus")
	a := rehearsalApp(t, arc.Options{Audit: audit, Switching: rehearsals.SwitchingOptions{AllowRehearsalSwitching: true}}, memory)
	requests := rehearsalRequests{app: a}
	if w := requests.send("GET", "/.cratis/rehearsals/selectable?purpose=select", nil); w.Code != 401 {
		t.Fatal(w.Code)
	}
	if w := requests.send("GET", "/.cratis/rehearsals/selectable?purpose=elsewhere", &rehearser); w.Code != 400 {
		t.Fatal(w.Code)
	}
	w := requests.send("GET", "/.cratis/rehearsals/selectable?purpose=select&rehearsal=staging", &rehearser)
	var selectable rehearsals.SelectableRehearsals
	switch err := json.Unmarshal(w.Body.Bytes(), &selectable); {
	case err != nil, w.Code != 200, strings.Join(selectable.Rehearsals, ",") != "Staging", selectable.OverridePermission != "narrow", strings.Contains(w.Body.String(), "refusal"), w.Header().Get("Cache-Control") != "no-store, private":
		t.Fatal(w.Code, w.Body.String(), w.Header())
	}
	assertSelectableRehearsalAudit(t, a, audit)
	w = requests.send("GET", "/.cratis/rehearsals/selectable?purpose=select&rehearsal=Trial", &rehearser)
	switch {
	case !strings.Contains(w.Body.String(), `"refusal":"forbidden"`), !strings.Contains(w.Body.String(), `"overridePermission":"none"`):
		t.Fatal(w.Body.String())
	}
}

func assertSelectableRehearsalAudit(t *testing.T, a *arc.Application, audit *recordedAudit) {
	t.Helper()
	other := identity.NewPrincipal(identity.PrincipalData{ID: "bob", AuthenticationType: "test"})
	requests := rehearsalRequests{app: a}
	requests.send("GET", "/.cratis/rehearsals/selectable?purpose=select&rehearsal=Staging", &other)
	requests.send("GET", "/.cratis/rehearsals/selectable?purpose=revalidate&rehearsal=Staging", &other)
	requests.send("GET", "/.cratis/rehearsals/selectable?purpose=revalidate&rehearsal=Staging", &rehearser)
	requests.send("GET", "/.cratis/rehearsals/selectable?purpose=select&rehearsal=%3Cforged%3E", &other)
	actions := audit.actions()
	want := []auditing.Action{auditing.RehearsalSelectionConfirmed, auditing.RehearsalSelectionRefused, auditing.RehearsalRevalidationRefused, auditing.RehearsalSelectionRefused}
	switch {
	case len(actions) != len(want), actions[0] != want[0], actions[1] != want[1], actions[2] != want[2], actions[3] != want[3]:
		t.Fatal(actions)
	}
	switch {
	case audit.records[0].Rehearsal != "staging", audit.records[0].Detail != "narrow", audit.records[0].Tenant != "", audit.records[3].Rehearsal != "":
		t.Fatal("only a valid rehearsal name is recorded", audit.records)
	}
	switch {
	case audit.records[0].Refusal != "", audit.records[1].Refusal != "not-available", audit.records[3].Refusal != "undeclared":
		t.Fatal("a refusal says who to ask", audit.records)
	}
}

func TestDiscoveryReportsRehearsalsAndSwitching(t *testing.T) {
	a := rehearsalApp(t, arc.Options{Environment: "Development"}, availability.NewInMemory())
	requests := rehearsalRequests{app: a}
	w := requests.send("GET", "/.cratis/rehearsals", nil)
	var listed []rehearsals.Model
	switch err := json.Unmarshal(w.Body.Bytes(), &listed); {
	case err != nil, w.Code != 200, len(listed) != 2, listed[0].Name != "Staging", listed[0].Description != "Against partners' test systems", strings.Join(listed[0].Grants, ",") != "Preview,Undeclared", listed[1].Name != "Trial", strings.Join(listed[1].Suspends, ",") != "Fleet/Vessels", !strings.Contains(w.Body.String(), `"suspends":[]`), listed[0].Access != rehearsals.AccessSelectable, !strings.Contains(w.Body.String(), `"access":"selectable"`):
		t.Fatal(w.Code, w.Body.String())
	}
	w = requests.send("GET", "/.cratis/me", &rehearser, rehearsals.Header, "Staging")
	var me struct {
		ID        string                     `json:"id"`
		Rehearsal *string                    `json:"rehearsal"`
		Switching rehearsals.SwitchingStatus `json:"switching"`
	}
	switch err := json.Unmarshal(w.Body.Bytes(), &me); {
	case err != nil, me.ID != "ada", me.Rehearsal == nil, *me.Rehearsal != "Staging", me.Switching != (rehearsals.SwitchingStatus{Tenant: "selectable", Rehearsal: "selectable", User: "selectable", Overrides: "widen"}):
		t.Fatal(w.Code, w.Body.String(), err)
	}
	production := rehearsalApp(t, arc.Options{}, availability.NewInMemory())
	productionRequests := rehearsalRequests{app: production}
	w = productionRequests.send("GET", "/.cratis/me", &rehearser)
	me.Rehearsal = nil
	switch err := json.Unmarshal(w.Body.Bytes(), &me); {
	case err != nil, me.Rehearsal != nil, !strings.Contains(w.Body.String(), `"rehearsal":null`), me.Switching != (rehearsals.SwitchingStatus{Tenant: "fixed", Rehearsal: "not-allowed", User: "fixed", Overrides: "none"}):
		t.Fatal(w.Body.String())
	}
	if w = productionRequests.send("GET", "/.cratis/rehearsals", nil); w.Code != 401 {
		t.Fatal("tooling endpoints are protected in production", w.Code)
	}
	w = productionRequests.send("GET", "/.cratis/rehearsals", &rehearser)
	switch {
	case w.Code != 200, strings.Count(w.Body.String(), `"access":"forbidden"`) != 2:
		t.Fatal("the application lock is closed: ask the application owner", w.Code, w.Body.String())
	}
}

func registerConfiguredRehearsals(t *testing.T, b *arc.Builder) {
	t.Helper()
	for _, name := range []rehearsals.Name{"Staging", "Trial"} {
		if err := b.WithRehearsal(rehearsals.Definition{Name: name}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestPerRehearsalReportsTheRehearsalsUsingProductionConfiguration(t *testing.T) {
	var logs bytes.Buffer
	b, err := arc.NewBuilder(arc.Options{
		Logger: slog.New(slog.NewJSONHandler(&logs, nil)),
		RehearsalConfiguration: rehearsals.NewConfiguration(map[string]string{
			"PartnerApi:BaseUrl":                    "https://api.partner.com",
			"rehearsals:Staging:PartnerApi:BaseUrl": "https://sandbox.partner.com",
		}),
	})
	if err != nil {
		t.Fatal(err)
	}
	registerConfiguredRehearsals(t, b)
	urls, err := arc.PerRehearsal(b, "PartnerApi", func(_ context.Context, _ rehearsals.Name, section rehearsals.Section) (string, error) {
		url, _ := section.Value("BaseUrl")
		return url, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	a, err := buildStarted(t, b)
	if err != nil {
		t.Fatal(err)
	}
	switch {
	case !strings.Contains(logs.String(), `"rehearsal":"Trial","section":"PartnerApi"`), strings.Contains(logs.String(), `"rehearsal":"Staging"`):
		t.Fatal(logs.String())
	}
	ctx, _ := a.Rehearsals().Enter(t.Context(), "Staging")
	switch url, err := urls.Current(ctx); {
	case err != nil, url != "https://sandbox.partner.com":
		t.Fatal(url, err)
	}
	if url, _ := urls.Current(t.Context()); url != "https://api.partner.com" {
		t.Fatal(url)
	}
}
