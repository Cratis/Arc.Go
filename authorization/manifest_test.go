package authorization_test

import (
	"errors"
	"slices"
	"testing"

	"github.com/cratis/arc.go/authorization"
	"github.com/cratis/arc.go/metadata"
)

var (
	reader     = authorization.NewRole("Reader", authorization.Describe("Reads the workspace"))
	maintainer = authorization.NewRole("Maintainer",
		authorization.Describe("Runs the workspace"),
		authorization.Carries(reader, authorization.RoleName("cratis-identity:access-administrator")),
		authorization.OperatorOnly())
)

func TestRolesAreNamedByTheirValue(t *testing.T) {
	if got := authorization.Names(maintainer, reader, authorization.RoleName("Auditor"), nil); !slices.Equal(got, []string{"Maintainer", "Reader", "Auditor"}) {
		t.Fatal(got)
	}
	if maintainer.Description() != "Runs the workspace" || !maintainer.IsOperatorOnly() || !slices.Equal(maintainer.CarriedRoles(), []string{"Reader", "cratis-identity:access-administrator"}) {
		t.Fatal(maintainer)
	}
	maintainer.CarriedRoles()[0] = "changed"
	if maintainer.CarriedRoles()[0] != "Reader" {
		t.Fatal("carried roles are not a copy")
	}
}

func TestASystemOwnerRoleIsInTheManifestAsOne(t *testing.T) {
	support := authorization.NewRole("Support", authorization.Describe("Helps customers"), authorization.SystemOwnerRole())
	if !support.IsSystemOwnerRole() || reader.IsSystemOwnerRole() {
		t.Fatal("only the role that says so is a system owner role")
	}
	manifest, err := authorization.BuildManifest([]authorization.Role{support, reader}, nil)
	if err != nil {
		t.Fatal(err)
	}
	owners := map[string]bool{}
	for _, role := range manifest.Roles {
		owners[role.Name] = role.SystemOwner
	}
	if !owners["Support"] || owners["Reader"] {
		t.Fatal(owners)
	}
	if _, err := authorization.BuildManifest([]authorization.Role{support, authorization.NewRole("Support", authorization.Describe("Helps customers"))}, nil); err == nil {
		t.Fatal("the same role declared with and without the system owner marker must be refused")
	}
}

func TestManifestHoldsDeclaredAndReferencedRolesInOrder(t *testing.T) {
	manifest, err := authorization.BuildManifest([]authorization.Role{maintainer, reader, reader}, []authorization.Operation{
		{Kind: authorization.OperationKindQuery, Name: "Workspace.Details", Authorization: &metadata.Authorization{Requirements: []metadata.AuthorizationRequirement{{Roles: []string{"Reader", "Maintainer"}}}}},
		{Kind: authorization.OperationKindCommand, Name: "Workspace.Rename", Authorization: &metadata.Authorization{Requirements: []metadata.AuthorizationRequirement{{Roles: authorization.Names(maintainer)}, {Roles: []string{"Auditor"}, Policy: "Audited"}}}},
		{Kind: authorization.OperationKindCommand, Name: "Workspace.Ping", Authorization: &metadata.Authorization{AllowAnonymous: true}},
	})
	if err != nil {
		t.Fatal(err)
	}
	names := []string{}
	for _, role := range manifest.Roles {
		names = append(names, role.Name)
	}
	if !slices.Equal(names, []string{"Auditor", "Maintainer", "Reader"}) {
		t.Fatal(names)
	}
	if manifest.Roles[0].Description != "" || len(manifest.Roles[0].Carries) != 0 {
		t.Fatal("a role that is only named has an empty description and carries nothing", manifest.Roles[0])
	}
	if got := manifest.Roles[1]; got.Description != "Runs the workspace" || !got.OperatorOnly || !slices.Equal(got.Carries, []string{"Reader", "cratis-identity:access-administrator"}) {
		t.Fatal(got)
	}
	kinds := []string{}
	for _, operation := range manifest.Operations {
		kinds = append(kinds, operation.Kind+" "+operation.Name)
	}
	if !slices.Equal(kinds, []string{"Command Workspace.Ping", "Command Workspace.Rename", "Query Workspace.Details"}) {
		t.Fatal(kinds)
	}
	rename := manifest.Operations[1]
	if !slices.Equal(rename.Roles, []string{"Auditor", "Maintainer"}) || !slices.Equal(rename.Policies, []string{"Audited"}) || rename.AllowsAnonymous {
		t.Fatal(rename)
	}
	if !manifest.Operations[0].AllowsAnonymous || manifest.Operations[0].Roles == nil {
		t.Fatal(manifest.Operations[0])
	}
}

func TestManifestRefusesWhatIsWrong(t *testing.T) {
	for name, declared := range map[string][]authorization.Role{
		"blank name":                 {authorization.NewRole(" ")},
		"carries itself":             {authorization.NewRole("Loop", authorization.Carries(authorization.RoleName("Loop")))},
		"carries a blank role":       {authorization.NewRole("Blank", authorization.Carries(authorization.RoleName("")))},
		"declared twice differently": {reader, authorization.NewRole("Reader", authorization.Describe("Says something else"))},
		"declared twice, operator":   {reader, authorization.NewRole("Reader", authorization.Describe("Reads the workspace"), authorization.OperatorOnly())},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := authorization.BuildManifest(declared, nil); !errors.Is(err, authorization.ErrInvalidConfiguration) {
				t.Fatal(err)
			}
		})
	}
}
