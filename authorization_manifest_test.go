package arc_test

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"testing"

	arc "github.com/cratis/arc.go"
	"github.com/cratis/arc.go/authorization"
	"github.com/cratis/arc.go/commands"
	"github.com/cratis/arc.go/metadata"
)

func TestAuthorizationManifestIsServedAtTheDiscoveryRoute(t *testing.T) {
	reader := authorization.NewRole("Reader", authorization.Describe("Reads the workspace"))
	maintainer := authorization.NewRole("Maintainer", authorization.Describe("Runs the workspace"), authorization.Carries(reader))
	b, err := arc.NewBuilder(arc.Options{
		Namespace:     "Company.Tasks",
		Environment:   "Development",
		Authorization: authorization.Options{Roles: []authorization.Role{maintainer, reader}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := commands.Register[httpCommand](b,
		commands.Invoke(func(context.Context, *commands.Invocation, httpCommand) (int, error) { return 0, nil }),
		commands.WithAuthorization[httpCommand](metadata.Authorization{Requirements: []metadata.AuthorizationRequirement{{Roles: authorization.Names(maintainer, reader)}}})); err != nil {
		t.Fatal(err)
	}
	a, err := buildStarted(t, b)
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	a.ServeHTTP(w, httptest.NewRequest("GET", "/.cratis/authorization", nil))
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	requireAuthorizationManifestBody(t, w)
}

func requireAuthorizationManifestBody(t *testing.T, w *httptest.ResponseRecorder) {
	t.Helper()
	var manifest struct {
		Roles []struct {
			Name        string   `json:"name"`
			Description string   `json:"description"`
			Carries     []string `json:"carries"`
		} `json:"roles"`
		Operations []struct {
			Kind  string   `json:"kind"`
			Name  string   `json:"name"`
			Roles []string `json:"roles"`
		} `json:"operations"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &manifest); err != nil {
		t.Fatal(err)
	}
	switch {
	case len(manifest.Roles) != 2,
		manifest.Roles[0].Name != "Maintainer",
		manifest.Roles[0].Description != "Runs the workspace",
		len(manifest.Roles[0].Carries) != 1,
		manifest.Roles[0].Carries[0] != "Reader":
		t.Fatal(w.Body.String())
	}
	switch {
	case len(manifest.Operations) != 1,
		manifest.Operations[0].Kind != "Command",
		len(manifest.Operations[0].Roles) != 2:
		t.Fatal(w.Body.String())
	}
}

func TestAuthorizationManifestRefusesAConflictingDeclarationAtBuild(t *testing.T) {
	b, err := arc.NewBuilder(arc.Options{
		Environment: "Development",
		Authorization: authorization.Options{Roles: []authorization.Role{
			authorization.NewRole("Reader"),
			authorization.NewRole("Reader", authorization.Describe("Says something else")),
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := buildStarted(t, b); err == nil {
		t.Fatal("accepted a role declared twice with different content")
	}
}
