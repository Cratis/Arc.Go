// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package artifacts

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"go/types"

	"github.com/cratis/arc.go/metadata"
	"github.com/cratis/arc.go/validation"
)

// GraphVersion versions the richer contract projection separately from metadata.
const GraphVersion = 1

// ContractGraphVersion adds directional wire contracts and application assertions.
// The v1 projection remains stable for existing adapter and TypeScript profiles.
const ContractGraphVersion = 2

// Graph is the shared normalized Go/TypeScript/future OpenAPI contract. Compiler attachments stay in
// analysis; this projection can be serialized without AST or go/types objects.
type Graph struct {
	FormatVersion   int `json:"formatVersion"`
	verifyEndpoints bool
	Profile         ApplicationProfile  `json:"profile"`
	Catalog         metadata.Catalog    `json:"catalog"`
	Endpoints       []metadata.Endpoint `json:"endpoints"`
	Packages        []PackageDescriptor `json:"packages"`
	Types           []TypeDescriptor    `json:"types"`
	Commands        []CommandDescriptor `json:"commands"`
	Queries         []QueryDescriptor   `json:"queries"`
	Diagnostics     []string            `json:"diagnostics,omitempty"`
	Fingerprint     string              `json:"fingerprint"`
	Assertions      *ProfileAssertions  `json:"assertions,omitempty"`
	Framework       []FrameworkContract `json:"framework,omitempty"`
}

type PackageDescriptor struct {
	GoPath    string   `json:"goPath"`
	Namespace string   `json:"namespace"`
	Sources   []string `json:"sources"`
}

// WireType separates optionality, cardinality and exact runtime constructors.
type WireType struct {
	Kind     string        `json:"kind"`
	Target   string        `json:"target,omitempty"`
	Element  *WireType     `json:"element,omitempty"`
	Nullable bool          `json:"nullable,omitempty"`
	Contract *WireContract `json:"contract,omitempty"`
}

type FieldDescriptor struct {
	Name       string                      `json:"name"`
	Type       WireType                    `json:"type"`
	Optional   bool                        `json:"optional"`
	OmitEmpty  bool                        `json:"omitEmpty,omitempty"`
	OmitZero   bool                        `json:"omitZero,omitempty"`
	Required   bool                        `json:"required,omitempty"`
	HasDefault bool                        `json:"hasDefault,omitempty"`
	Default    string                      `json:"default,omitempty"`
	Sortable   bool                        `json:"sortable,omitempty"`
	Identity   bool                        `json:"identity,omitempty"`
	Rules      []validation.RuleDescriptor `json:"rules,omitempty"`
	Presence   *FieldPresence              `json:"presence,omitempty"`
	Binding    *QueryBinding               `json:"binding,omitempty"`
	QueryRules *QueryRuleRepresentation    `json:"queryRules,omitempty"`
}

type EnumMember struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

type TypeDescriptor struct {
	Key           string            `json:"key"`
	Name          metadata.TypeName `json:"name"`
	Kind          string            `json:"kind"`
	Source        string            `json:"source"`
	Fields        []FieldDescriptor `json:"fields,omitempty"`
	Members       []EnumMember      `json:"members,omitempty"`
	Flags         bool              `json:"flags,omitempty"`
	EnumDomain    string            `json:"enumDomain,omitempty"`
	Import        *ImportMapping    `json:"import,omitempty"`
	Base          string            `json:"base,omitempty"`
	DerivedID     string            `json:"derivedId,omitempty"`
	Interface     string            `json:"interface,omitempty"`
	Derivatives   []string          `json:"derivatives,omitempty"`
	Scalar        *ScalarContract   `json:"scalar,omitempty"`
	Schemas       *WireSchemas      `json:"schemas,omitempty"`
	Discriminator *DerivedContract  `json:"discriminator,omitempty"`
	TSIncluded    *bool             `json:"tsIncluded,omitempty"`
}

type CommandDescriptor struct {
	Declaration   metadata.Command  `json:"declaration"`
	TypeKey       string            `json:"typeKey"`
	Source        string            `json:"source"`
	Fields        []FieldDescriptor `json:"fields,omitempty"`
	Input         *WireType         `json:"input,omitempty"`
	Response      *WireType         `json:"response,omitempty"`
	ResponseKind  string            `json:"responseKind"`
	Roles         []string          `json:"roles"`
	Excluded      bool              `json:"excluded"`
	PortableRules bool              `json:"portableRules,omitempty"`
}

type QueryDescriptor struct {
	Declaration   metadata.Query    `json:"declaration"`
	TypeKey       string            `json:"typeKey"`
	Source        string            `json:"source"`
	Parameters    []FieldDescriptor `json:"parameters,omitempty"`
	Result        WireType          `json:"result"`
	Delivery      string            `json:"delivery"`
	Paged         bool              `json:"paged"`
	SortFields    []string          `json:"sortFields"`
	ClientHTTP    string            `json:"clientHttp,omitempty"`
	DataPresence  string            `json:"dataPresence,omitempty"`
	Roles         []string          `json:"roles"`
	Excluded      bool              `json:"excluded"`
	PortableRules bool              `json:"portableRules,omitempty"`
}

func typeKey(t types.Type) string {
	return types.TypeString(t, func(pkg *types.Package) string { return pkg.Path() })
}

func buildGraph(analyses []*analysis, profile ApplicationProfile, typescript bool) (*Graph, error) {
	if err := validateProfile(profile); err != nil {
		return nil, err
	}
	wire := typescript || profile.OpenAPI != nil || profile.Screenplay != nil
	if !wire && hasGraphWireAssertions(profile) {
		return nil, fmt.Errorf("schema/response assertions require a wire-contract consumer (TypeScript or internal OpenAPI analysis)")
	}
	graph := newContractGraph(profile, wire)
	if err := graph.populateCatalog(analyses, profile); err != nil {
		return nil, err
	}
	endpoints, err := metadata.Resolve(graph.Catalog, profile.routeOptions())
	if err != nil {
		return nil, err
	}
	graph.Endpoints = endpoints
	graph.linkAnalyses(analyses)
	if err := graph.completeContracts(analyses, profile, typescript); err != nil {
		return nil, err
	}
	if err := graph.setFingerprint(); err != nil {
		return nil, err
	}
	return graph, nil
}

func hasGraphWireAssertions(profile ApplicationProfile) bool {
	return len(profile.WireSchemas) > 0 || len(profile.ResponseFields) > 0
}

func newContractGraph(profile ApplicationProfile, wire bool) *Graph {
	graph := &Graph{FormatVersion: GraphVersion, Profile: graphProfile(profile), Catalog: metadata.Catalog{Version: metadata.Version}, verifyEndpoints: wire}
	if profile.FormatVersion == ContractGraphVersion {
		graph.FormatVersion = ContractGraphVersion
	}
	return graph
}

func graphProfile(profile ApplicationProfile) ApplicationProfile {
	// Output locations are operational, not contract identity or machine provenance.
	profile.TypeScript.Out = ""
	profile.Screenplay = nil
	if profile.OpenAPI == nil {
		return profile
	}
	copy := *profile.OpenAPI
	copy.Out = ""
	if len(copy.Servers) == 0 {
		copy.Servers = []string{"/"}
	}
	if copy.Streaming == "" {
		copy.Streaming = "error"
	}
	profile.OpenAPI = &copy
	return profile
}

func (g *Graph) completeContracts(analyses []*analysis, profile ApplicationProfile, typescript bool) error {
	if g.verifyEndpoints {
		if err := analyzeWireGraph(g, analyses, profile, typescript); err != nil {
			return err
		}
	}
	if g.FormatVersion == ContractGraphVersion {
		if err := validateResponseReferences(g); err != nil {
			return err
		}
	}
	if profile.Server == nil {
		return nil
	}
	assertions, err := normalizeAssertions(g)
	if err != nil {
		return err
	}
	g.Assertions = assertions
	return nil
}

func (g *Graph) setFingerprint() error {
	projection, err := json.Marshal(g)
	if err != nil {
		return err
	}
	fingerprint := sha256.Sum256(projection)
	g.Fingerprint = hex.EncodeToString(fingerprint[:])
	return nil
}
