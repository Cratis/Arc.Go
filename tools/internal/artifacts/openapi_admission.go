// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package artifacts

import (
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/cratis/arc.go/metadata"
)

func admitOpenAPIGraph(graph *Graph) error {
	if !hasOpenAPIAssertions(graph) {
		return fmt.Errorf("openapi: finalized v2 graph with explicit OpenAPI/server assertions required")
	}
	if err := validateProfile(graph.Profile); err != nil {
		return fmt.Errorf("openapi: profile: %w", err)
	}
	if err := admitOpenAPIProfile(graph); err != nil {
		return err
	}
	if err := matchOpenAPIServerAssertions(graph); err != nil {
		return err
	}
	if err := matchOpenAPIFramework(graph); err != nil {
		return err
	}
	return matchOpenAPIEndpoints(graph)
}

func hasOpenAPIAssertions(graph *Graph) bool {
	return graph != nil && graph.FormatVersion == ContractGraphVersion && graph.Profile.OpenAPI != nil && graph.Profile.Server != nil && graph.Assertions != nil
}

func admitOpenAPIProfile(graph *Graph) error {
	if hasUnsupportedOpenAPIRoutes(graph) {
		return fmt.Errorf("openapi: framework routes and streaming metadata are outside checkpoint profile")
	}
	if len(graph.Diagnostics) != 0 || len(graph.Profile.WireSchemas) != 0 {
		return fmt.Errorf("openapi: diagnostics and opaque wire schemas require the exact validator integration")
	}
	if hasNonCheckpointResponseFields(graph) {
		return fmt.Errorf("openapi: checkpoint requires exactly the absent validation state assertion")
	}
	if hasOpenAPIServerCustomizations(graph) {
		return fmt.Errorf("openapi: authentication, authorization and identity customizations require a separate witnessed profile")
	}
	return nil
}

func hasUnsupportedOpenAPIRoutes(graph *Graph) bool {
	return graph.Profile.OpenAPI.IncludeFrameworkEndpoints || graph.Profile.OpenAPI.Streaming != "" && graph.Profile.OpenAPI.Streaming != "error"
}

func hasNonCheckpointResponseFields(graph *Graph) bool {
	return len(graph.Profile.ResponseFields) != 1 || len(graph.Profile.ResponseFields["Cratis.ValidationResult"]) != 1 || !graph.Profile.ResponseFields["Cratis.ValidationResult"]["state"].Absent
}

func hasOpenAPIServerCustomizations(graph *Graph) bool {
	server := graph.Profile.Server
	return len(server.Authentication.Schemes) != 0 || len(server.Authentication.Handlers) != 0 || server.Authorization.Fallback != nil || len(server.Authorization.Policies) != 0 || server.Identity.DetailsType != ""
}

func matchOpenAPIServerAssertions(graph *Graph) error {
	assertions, err := normalizeAssertions(graph)
	if err != nil {
		return fmt.Errorf("openapi: normalize assertions: %w", err)
	}
	// The private analysis flag is not serialized. It must not turn a decoded
	// graph into a different contract or establish runtime verification here.
	assertions.RouteVerification = graph.Assertions.RouteVerification
	if !reflect.DeepEqual(assertions, graph.Assertions) {
		return fmt.Errorf("openapi: inconsistent normalized server assertions")
	}
	return nil
}

func matchOpenAPIFramework(graph *Graph) error {
	expectedFramework, err := frameworkContracts(graph, nil)
	if err != nil {
		return fmt.Errorf("openapi: framework contracts: %w", err)
	}
	actualFramework := slices.Clone(graph.Framework)
	orderFramework := func(values []FrameworkContract) {
		slices.SortFunc(values, func(a, b FrameworkContract) int { return strings.Compare(a.Key, b.Key) })
	}
	orderFramework(expectedFramework)
	orderFramework(actualFramework)
	if !reflect.DeepEqual(actualFramework, expectedFramework) {
		return fmt.Errorf("openapi: framework inventory differs from the admitted absent-state profile")
	}
	return nil
}

func matchOpenAPIEndpoints(graph *Graph) error {
	// Resolve is the existing shared route authority, not a renderer router.
	resolved, err := metadata.Resolve(graph.Catalog, graph.Profile.routeOptions())
	if err != nil {
		return fmt.Errorf("openapi: routes: %w", err)
	}
	actual := slices.Clone(graph.Endpoints)
	sortEndpoints := func(endpoints []metadata.Endpoint) {
		slices.SortFunc(endpoints, func(a, b metadata.Endpoint) int { return strings.Compare(fmt.Sprint(a), fmt.Sprint(b)) })
	}
	sortEndpoints(resolved)
	sortEndpoints(actual)
	if !reflect.DeepEqual(resolved, actual) {
		return fmt.Errorf("openapi: endpoint inventory disagrees with shared route authority")
	}
	return nil
}
