// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package arc_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	arc "github.com/cratis/arc.go"
	"github.com/cratis/arc.go/authentication"
	"github.com/cratis/arc.go/commands"
	"github.com/cratis/arc.go/identity"
)

func credentialOnly() authentication.Handler {
	return authentication.HandlerFunc(func(context.Context, *http.Request) (authentication.Result, error) {
		return authentication.Authenticated(identity.NewPrincipal(identity.PrincipalData{ID: "ada", AuthenticationType: "test", Roles: []string{"Viewer"}}))
	})
}

func TestRolesProviderRefusalIsUnauthorizedAndNotLeaked(t *testing.T) {
	b, err := arc.NewBuilder(arc.Options{
		Authentication: []authentication.Handler{credentialOnly()},
		RolesProviders: []authentication.RolesProvider{authentication.RolesProviderFunc(func(context.Context, *http.Request, identity.Principal) ([]string, error) {
			return nil, authentication.Refuse("SECRET access store down")
		})},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := commands.Register[builderCommand](b); err != nil {
		t.Fatal(err)
	}
	a, err := buildStarted(t, b)
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	a.ServeHTTP(w, httptest.NewRequest("POST", "/api/builder-command", strings.NewReader("{}")))
	if w.Code != 401 || strings.Contains(w.Body.String(), "SECRET") {
		t.Fatal(w.Code, w.Body.String())
	}
}

func TestRolesProviderRolesReachTheIdentityEndpoint(t *testing.T) {
	b, err := arc.NewBuilder(arc.Options{
		Authentication: []authentication.Handler{credentialOnly()},
		RolesProviders: []authentication.RolesProvider{authentication.RolesProviderFunc(func(context.Context, *http.Request, identity.Principal) ([]string, error) {
			return []string{"Editor"}, nil
		})},
	})
	if err != nil {
		t.Fatal(err)
	}
	a, err := buildStarted(t, b)
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	a.ServeHTTP(w, httptest.NewRequest("GET", "/.cratis/me", nil))
	if w.Code != 200 || !strings.Contains(w.Body.String(), "\"Editor\"") || !strings.Contains(w.Body.String(), "\"Viewer\"") {
		t.Fatal(w.Code, w.Body.String())
	}
}
