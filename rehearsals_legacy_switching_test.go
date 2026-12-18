// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package arc_test

import (
	"context"
	"encoding/json"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	arc "github.com/cratis/arc.go"
	"github.com/cratis/arc.go/availability"
	"github.com/cratis/arc.go/identity"
	"github.com/cratis/arc.go/observable"
	"github.com/cratis/arc.go/rehearsals"
)

//nolint:staticcheck // Exercise the deprecated roles field for compatibility.
func TestLegacyRehearsalRolesNarrowSelection(t *testing.T) {
	tester := identity.NewPrincipal(identity.PrincipalData{ID: "tester", AuthenticationType: "test", Roles: []string{"Rehearser", "Tester"}})
	roles := []string{"Admin", " Tester "}
	for _, tc := range []struct {
		name        string
		roles       []string
		caller      identity.Principal
		rehearsal   string
		available   bool
		environment string
		refusal     string
		selectable  []string
	}{
		{name: "no configured roles", caller: rehearser, rehearsal: "Staging", available: true, selectable: []string{"Staging"}},
		{name: "blank roles", roles: []string{"", " "}, caller: rehearser, rehearsal: "Staging", available: true, selectable: []string{"Staging"}},
		{name: "missing role", roles: roles, caller: rehearser, rehearsal: "Staging", available: true, refusal: rehearsals.WireForbidden},
		{name: "one matching role", roles: roles, caller: tester, rehearsal: "Staging", available: true, selectable: []string{"Staging"}},
		{name: "availability checked first", roles: roles, caller: rehearser, rehearsal: "Staging", refusal: rehearsals.WireNotAvailable},
		{name: "role cannot open gate-free rehearsal", roles: roles, caller: tester, rehearsal: "Trial", available: true, refusal: rehearsals.WireForbidden, selectable: []string{"Staging"}},
		{name: "development ignores roles and gates", roles: roles, caller: rehearser, rehearsal: "Staging", environment: "Development", selectable: []string{"Staging", "Trial"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			memory := availability.NewInMemory()
			memory.GrantToSystem("Preview")
			if tc.available {
				memory.GrantToSystem("Plus")
			}
			a := rehearsalApp(t, arc.Options{Environment: tc.environment, Switching: rehearsals.SwitchingOptions{
				AllowRehearsalSwitching: true, RehearsalRoles: tc.roles,
			}}, memory)

			w := send(a, http.MethodPost, "/dock", &tc.caller, rehearsals.Header, tc.rehearsal)
			if tc.refusal != "" {
				assertRehearsalRoleRefusal(t, w, tc.refusal)
			} else if w.Code != http.StatusOK {
				t.Errorf("selection status = %d, want 200: %s", w.Code, w.Body)
			}
			got := confirmLegacyRehearsal(t, a, &tc.caller, tc.rehearsal)
			if !slices.Equal(got.Rehearsals, tc.selectable) || got.Refusal != tc.refusal {
				t.Errorf("confirmation = %+v, want rehearsals %v and refusal %q", got, tc.selectable, tc.refusal)
			}
		})
	}
}

func assertRehearsalRoleRefusal(t *testing.T, w *httptest.ResponseRecorder, want string) {
	t.Helper()
	if w.Code != http.StatusForbidden {
		t.Fatalf("selection status = %d, want 403: %s", w.Code, w.Body)
	}
	var got rehearsals.RefusalResponse
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || got.Refusal != want {
		t.Errorf("selection refusal = %s, want %q", w.Body, want)
	}
}

func confirmLegacyRehearsal(t *testing.T, a *arc.Application, principal *identity.Principal, rehearsal string) rehearsals.SelectableRehearsals {
	t.Helper()
	w := send(a, http.MethodGet, "/.cratis/rehearsals/selectable?purpose=select&rehearsal="+rehearsal, principal)
	var got rehearsals.SelectableRehearsals
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != http.StatusOK {
		t.Fatalf("confirmation = %d %s, want 200 with selectable rehearsals", w.Code, w.Body)
	}
	return got
}

type allowRehearsalSelection struct{}

func (allowRehearsalSelection) AccessTo(context.Context, identity.Principal, rehearsals.Definition) (rehearsals.Access, error) {
	return rehearsals.AccessSelectable, nil
}

func (allowRehearsalSelection) OverridePermissionFor(context.Context, identity.Principal, rehearsals.Definition) (rehearsals.Permission, error) {
	return rehearsals.PermissionNone, nil
}

//nolint:staticcheck // Exercise the deprecated roles field for compatibility.
func TestLegacyRehearsalRolesRefuseAnonymousStreams(t *testing.T) {
	b, err := arc.NewBuilder(arc.Options{
		Switching:       rehearsals.SwitchingOptions{AllowRehearsalSwitching: true, RehearsalRoles: []string{"Tester"}},
		SwitchingPolicy: allowRehearsalSelection{},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := b.WithRehearsal(rehearsals.Definition{Name: "Staging"}); err != nil {
		t.Fatal(err)
	}
	state, err := observable.NewState(builderModel{Name: "first"}, observable.SubjectOptions[builderModel]{})
	if err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	registerHubState(t, b, state, &calls)
	a, err := buildStarted(t, b)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, path string
		websocket  bool
	}{
		{"hub WebSocket", wsHub, true},
		{"direct WebSocket", "/observe", true},
		{"hub SSE", sseHub, false},
		{"direct SSE", "/observe", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			w := httptest.NewRecorder()
			a.ServeHTTP(w, selectRehearsalStream(ctx, tc.path, tc.websocket))
			assertRehearsalRoleRefusal(t, w, rehearsals.WireForbidden)
		})
	}
	if calls.Load() != 0 {
		t.Errorf("observable source opened %d times, want none", calls.Load())
	}
}

func selectRehearsalStream(ctx context.Context, path string, websocket bool) *http.Request {
	r := httptest.NewRequestWithContext(ctx, http.MethodGet, path, nil)
	r.Header.Set(rehearsals.Header, "Staging")
	if websocket {
		r.Header.Set("Connection", "Upgrade")
		r.Header.Set("Upgrade", "websocket")
		r.Header.Set("Sec-WebSocket-Version", "13")
		r.Header.Set("Sec-WebSocket-Key", "dGhlIHNhbXBsZSBub25jZQ==")
	} else {
		r.Header.Set("Accept", "text/event-stream")
	}
	return r
}

func assertLegacyOverrideWarning(t *testing.T, records []slog.Record, permission, roles bool) {
	t.Helper()
	want := map[string]bool{}
	if permission || roles {
		want["overridePermissionConfigured"] = permission
		want["overrideRolesConfigured"] = roles
	}
	got := map[string]bool{}
	for _, record := range records {
		if record.Level != slog.LevelWarn {
			continue
		}
		record.Attrs(func(attr slog.Attr) bool {
			switch attr.Key {
			case "overridePermissionConfigured", "overrideRolesConfigured":
				got[attr.Key] = attr.Value.Bool()
			}
			return true
		})
	}
	if !maps.Equal(got, want) {
		t.Errorf("startup warning attributes = %v, want %v", got, want)
	}
}

//nolint:staticcheck // The v0.5.0-style literal must still compile.
func TestLegacyOverrideSettingsAreInertAndReported(t *testing.T) {
	for _, tc := range []struct {
		name       string
		permission rehearsals.Permission
		roles      []string
	}{
		{name: "default"},
		{name: "permission alone", permission: rehearsals.PermissionWiden},
		{name: "roles alone", roles: []string{"Rehearser"}},
		{name: "permission and roles", permission: rehearsals.PermissionWiden, roles: []string{"Rehearser"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			capture := &requestLogCapture{}
			memory := availability.NewInMemory()
			memory.GrantToSystem("Plus")
			a := rehearsalApp(t, arc.Options{Logger: slog.New(capture), Switching: rehearsals.SwitchingOptions{
				AllowTenantSwitching:    false,
				AllowRehearsalSwitching: true,
				RehearsalRoles:          []string{"Rehearser"},
				OverridePermission:      tc.permission,
				OverrideRoles:           tc.roles,
			}}, memory)
			assertLegacyOverrideWarning(t, capture.records, tc.permission != rehearsals.PermissionNone, len(tc.roles) != 0)
			for _, request := range []struct{ rehearsal, permission string }{{"", "none"}, {"Staging", "narrow"}} {
				got := confirmLegacyRehearsal(t, a, &rehearser, request.rehearsal)
				if got.OverridePermission != request.permission {
					t.Errorf("override permission = %q, want %q", got.OverridePermission, request.permission)
				}
			}
		})
	}
}
