// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package artifacts

import (
	"encoding/json"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/cratis/arc.go/metadata"
)

func TestContractGraphRetainsDerivedDefaultAndDiscriminatorShape(t *testing.T) {
	graph := mustContractEdgeGraph(t, `type Notice interface { notice() }
//arc:model
//arc:derived interface=Notice
type Ordinary struct { Title string }; func (Ordinary) notice() {}
//arc:model
//arc:derived id=1578f20a-cd63-456f-98aa-c97daf05d0fa base=Ordinary interface=Notice
type Urgent struct { Ordinary; Priority int }
//arc:command
type Save struct { Notice Notice }; func (Save) Handle() error { return nil }
`, contractProfile(), false)
	assertDerivedContractShape(t, graph.Types)
	if presence := graph.Commands[0].Fields[0].Presence; [2]bool{presence.InputNull, presence.OmitNil} != [2]bool{true, true} {
		t.Fatal(graph.Commands[0].Fields)
	}
}

func assertDerivedContractShape(t *testing.T, types []TypeDescriptor) {
	t.Helper()
	count := 0
	for _, node := range types {
		if node.Discriminator == nil {
			continue
		}
		count++
		assertDerivativeDiscriminator(t, node)
	}
	if count != 2 {
		t.Fatal("missing concrete derivative contracts", types)
	}
}

func assertDerivativeDiscriminator(t *testing.T, node TypeDescriptor) {
	t.Helper()
	discriminator := node.Discriminator
	if discriminator.Property != "_derivedTypeId" || discriminator.InputRequired {
		t.Fatal(node)
	}
	if discriminator.OutputRequired == discriminator.Default {
		t.Fatal(node)
	}
	assertContractVariant(t, node)
}

func assertContractVariant(t *testing.T, node TypeDescriptor) {
	t.Helper()
	discriminator := node.Discriminator
	switch node.Name.Name {
	case "Ordinary":
		if !discriminator.Default || node.DerivedID != "" {
			t.Fatal(node)
		}
	case "Urgent":
		if discriminator.Default || node.Base != "example.test/consumer.Ordinary" {
			t.Fatal(node)
		}
	}
}

func TestContractGraphRejectsUnregisterableDerivedDiscriminators(t *testing.T) {
	_, err := contractGraph(t, `type Notice interface { notice() }
//arc:model
//arc:derived interface=Notice
type Ordinary struct { Title string }; func (Ordinary) notice() {}
//arc:model
//arc:derived id=invalid base=Ordinary interface=Notice
type Urgent struct { Ordinary; Priority int }
`, contractProfile(), false)
	if err == nil || !strings.Contains(err.Error(), "canonical UUID") {
		t.Fatal(err)
	}
}

func TestContractGraphOmissionUsesRuntimeShapeNotJustTags(t *testing.T) {
	source := `import (
 "time"
 "github.com/cratis/arc.go/serialization"
)
//arc:command
type Save struct {
 Fixed [2]int ` + "`json:\"fixed,omitempty\"`" + `
 Empty [0]int ` + "`json:\"empty,omitempty\"`" + `
 Clock time.Time ` + "`json:\"clock,omitempty\"`" + `
 Pointer *serialization.Optional[int]
}
func (Save) Handle() error { return nil }
`
	graph := mustContractEdgeGraph(t, source, contractProfile(), false)
	assertOmissionContractShape(t, fieldsByName(graph.Commands[0].Fields))
	dynamic := "type ID int; func (ID) IsZero() bool { panic(\"analysis executed predicate\") }\n//arc:command\ntype Save struct { ID ID `json:\"id,omitzero\"` }; func (Save) Handle() error { return nil }"
	_, err := contractGraph(t, dynamic, contractProfile(), false)
	requireContractEdgeError(t, err, "dynamic omitzero")
}

func assertOmissionContractShape(t *testing.T, fields map[string]FieldDescriptor) {
	t.Helper()
	if fixed := fields["fixed"]; [3]bool{fixed.OmitEmpty, fixed.Presence.OmitEmpty, fixed.Presence.OutputRequired} != [3]bool{true, false, true} {
		t.Fatal(fields["fixed"])
	}
	if !fields["empty"].Presence.OmitEmpty || fields["empty"].Presence.OutputRequired {
		t.Fatal(fields["empty"])
	}
	if clock := fields["clock"].Presence; [3]bool{clock.OmitEmpty, clock.InputNull, clock.OutputRequired} != [3]bool{false, true, true} {
		t.Fatal(fields["clock"])
	}
	if pointer := fields["pointer"].Presence; [2]bool{pointer.OmitNil, pointer.OmitMissing} != [2]bool{true, true} || pointer.InputMissing != "zero" {
		t.Fatal(fields["pointer"])
	}
}

func TestContractProfileCompatibilityAndNormalizationAreExplicit(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "profile.json")
	put(t, path, `{"formatVersion":1,"name":"legacy","server":{"runtime":"arc-go"}}`)
	_, err := readProfile(path)
	requireContractEdgeError(t, err, "formatVersion 2")
	put(t, path, `{"formatVersion":2,"name":"explicit","openapi":{"title":"API","version":"1"},"server":{"runtime":"arc-go","http":{"unknownReader":true}}}`)
	_, err = readProfile(path)
	requireContractEdgeError(t, err, "unknown field")
	source := "//arc:command\ntype Save struct{}; func (Save) Handle() error { return nil }"
	profile := contractProfile()
	graph := mustContractEdgeGraph(t, source, profile, false)
	assertNormalizedContractProfile(t, graph, profile)
	assertProfileRouteIdentity(t, graph, source, profile)
	// Publication is file-only and needs an explicit output file.
	profile.Server.Environment = "Development"
	profile.OpenAPI.Out = ""
	if err := Generate(t.Context(), Config{Profile: &profile}); err == nil || !strings.Contains(err.Error(), "requires an output file") {
		t.Fatal("OpenAPI profile without an output file was accepted", err)
	}
}

func assertNormalizedContractProfile(t *testing.T, graph *Graph, input ApplicationProfile) {
	t.Helper()
	if graph.FormatVersion != 2 || input.OpenAPI.Streaming != "" {
		t.Fatal(graph.Profile)
	}
	if graph.Profile.OpenAPI.Streaming != "error" || !reflect.DeepEqual(graph.Profile.OpenAPI.Servers, []string{"/"}) {
		t.Fatal(graph.Profile)
	}
	if [2]string{graph.Assertions.Server.Environment, graph.Assertions.DiscoveryExposure} != [2]string{"Production", "unmapped"} || graph.Assertions.Server.HTTP.MaxQueryBytes != 8192 {
		t.Fatal(graph.Assertions)
	}
}

func assertProfileRouteIdentity(t *testing.T, graph *Graph, source string, profile ApplicationProfile) {
	t.Helper()
	profile.Server.Environment = "Development"
	profile.OpenAPI.Out = "ignored/openapi.json"
	dev := mustContractEdgeGraph(t, source, profile, false)
	if dev.Assertions.DiscoveryExposure != "anonymous" {
		t.Fatal(dev.Assertions)
	}
	profile.OpenAPI.Out = "another/openapi.json"
	dev2 := mustContractEdgeGraph(t, source, profile, false)
	if dev.Fingerprint != dev2.Fingerprint || !reflect.DeepEqual(graph.Endpoints, dev.Endpoints) {
		t.Fatal("output roots or environment altered routes/identity")
	}
}

func TestContractGraphSecurityAssertionsDoNotComeFromRoutes(t *testing.T) {
	source := `//arc:command
//arc:authorize roles=Admin
type Save struct{}; func (Save) Handle() error { return nil }
`
	profile := contractProfile()
	profile.Server.Authentication = AuthenticationProfile{Schemes: map[string]SecurityScheme{"Token": {Type: "http", Scheme: "bearer"}}, Handlers: []string{"Token"}}
	graph := mustContractEdgeGraph(t, source, profile, false)
	if graph.Assertions.DiscoveryExposure != "authenticated" || graph.Assertions.SecurityVerification != "not-verified-by-route-expectations" {
		t.Fatal(graph.Assertions)
	}
	value := true
	profile.Server.Authorization.Policies = map[string]PolicyProfile{"Guest": {EvaluatesAnonymous: &value}}
	profile.Server.Authorization.Fallback = &metadata.Authorization{Requirements: []metadata.AuthorizationRequirement{{Policy: "Guest"}}}
	if _, err := contractGraph(t, source, profile, false); err != nil {
		t.Fatal(err)
	}
	profile.ResponseFields["Shop.Save"] = map[string]ResponseField{"response": {Schema: json.RawMessage(`{"type":"integer"}`)}}
	_, err := contractGraph(t, source, profile, false)
	requireContractEdgeError(t, err, "contradicts known response")
}

func TestContractGraphCombinedFamiliesAdmitOnlyTheSelectedTypeScriptClosure(t *testing.T) {
	profile := contractProfile()
	profile.TypeScript.ExcludeTypes = []string{"Shop.Hidden"}
	graph := mustContractEdgeGraph(t, `import "github.com/cratis/arc.go/serialization"
//arc:command
type Hidden struct { Value serialization.Optional[int] }; func (Hidden) Handle() error { return nil }
//arc:command
type Visible struct { Name string }; func (Visible) Handle() error { return nil }
`, profile, true)
	if [2]int{len(graph.Commands), len(graph.Endpoints)} != [2]int{2, 4} {
		t.Fatal(graph)
	}
	if len(graph.Commands[0].Fields) != 1 {
		t.Fatal(graph)
	}
	outputs, err := renderTypeScriptQueries(graph)
	if err != nil {
		t.Fatal(err)
	}
	for _, output := range outputs {
		if strings.Contains(output.path, "Hidden") {
			t.Fatal(output.path)
		}
	}
	if len(outputs) == 0 {
		t.Fatal("selected TS family disappeared")
	}
}

func TestContractGraphDoesNotUseTypeScriptExclusionToEraseAPIOperations(t *testing.T) {
	profile := contractProfile()
	profile.TypeScript.ExcludeTypes = []string{"Shop.Save"}
	graph := mustContractEdgeGraph(t, "//arc:command\ntype Save struct { Name string }; func (Save) Handle() error { return nil }", profile, false)
	if !graph.Commands[0].Excluded || graph.Commands[0].Input == nil {
		t.Fatal(graph.Commands, graph.Endpoints)
	}
	if [2]int{len(graph.Commands[0].Fields), len(graph.Endpoints)} != [2]int{1, 2} {
		t.Fatal(graph.Commands, graph.Endpoints)
	}
}

func mustContractEdgeGraph(t *testing.T, source string, profile ApplicationProfile, ts bool) *Graph {
	t.Helper()
	graph, err := contractGraph(t, source, profile, ts)
	if err != nil {
		t.Fatal(err)
	}
	return graph
}

func requireContractEdgeError(t *testing.T, err error, text string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), text) {
		t.Fatal(err)
	}
}
