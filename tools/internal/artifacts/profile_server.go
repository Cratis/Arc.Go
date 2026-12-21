// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package artifacts

import (
	"context"
	"fmt"
	"net/url"
	"strings"

	"github.com/cratis/arc.go/authorization"
)

func validateContractServer(p *ServerProfile) error {
	if p == nil {
		return nil
	}
	if p.Runtime != "arc-go" {
		return fmt.Errorf("server.runtime must be arc-go")
	}
	if err := validateServerHTTP(p.HTTP); err != nil {
		return err
	}
	if err := validateIntrospectionRoles(p.Introspection.Roles); err != nil {
		return err
	}
	if err := validateServerAuthentication(p.Authentication); err != nil {
		return err
	}
	if err := validatePolicyAssertions(p.Authorization.Policies); err != nil {
		return err
	}
	return validateIntrospectionEnforcement(p.Introspection, len(p.Authentication.Handlers) > 0)
}

func validateServerHTTP(h HTTPProfile) error {
	if h.QueryReaders != "" && h.QueryReaders != "builtin" {
		return fmt.Errorf("custom query readers require an explicit binding declaration; only builtin is supported")
	}
	if !validHTTPLimits(h) {
		return fmt.Errorf("server HTTP limits must not be negative")
	}
	return validateCorrelationHeader(h.CorrelationHeader)
}

func validHTTPLimits(h HTTPProfile) bool {
	return h.MaxBodyBytes >= 0 && h.MaxQueryBytes >= 0 && h.MaxResponseBytes >= 0
}

func validateCorrelationHeader(header string) error {
	if !validHeaderToken(header) {
		return fmt.Errorf("invalid server correlationHeader")
	}
	for _, reserved := range []string{"Content-Type", "Content-Length", "Cache-Control", "Vary", "Allow", "Set-Cookie", "Authorization", "X-Allowed-Severity", "x-cratis-tenant-id", "Content-Encoding", "Connection", "Transfer-Encoding", "Host"} {
		if strings.EqualFold(header, reserved) {
			return fmt.Errorf("reserved server correlationHeader %q", header)
		}
	}
	return nil
}

func validHeaderToken(header string) bool {
	for _, c := range header {
		if !isHeaderTokenRune(c) {
			return false
		}
	}
	return true
}

func isHeaderTokenRune(c rune) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune("!#$%&'*+-.^_`|~", c)
}

func validateIntrospectionRoles(roles []string) error {
	for _, role := range roles {
		if strings.TrimSpace(role) == "" {
			return fmt.Errorf("server introspection roles must be nonempty")
		}
	}
	return nil
}

func validateServerAuthentication(p AuthenticationProfile) error {
	for _, name := range sortedKeys(p.Schemes) {
		if name == "" || !validSecurityScheme(p.Schemes[name]) {
			return fmt.Errorf("invalid or unsupported server security scheme %q", name)
		}
	}
	return validateAuthenticationHandlers(p)
}

func validSecurityScheme(s SecurityScheme) bool {
	switch s.Type {
	case "http":
		return validHTTPScheme(s)
	case "apiKey":
		return validAPIKeyScheme(s)
	case "openIdConnect":
		return validOpenIDConnectScheme(s)
	default:
		return false
	}
}

func hasAPIKeyFields(s SecurityScheme) bool {
	return s.Name != "" || s.In != ""
}

func hasHTTPSchemeFields(s SecurityScheme) bool {
	return s.Scheme != "" || s.BearerFormat != ""
}

func validHTTPScheme(s SecurityScheme) bool {
	if s.OpenIDConnectURL != "" || hasAPIKeyFields(s) {
		return false
	}
	return s.Scheme != "" && (s.BearerFormat == "" || strings.EqualFold(s.Scheme, "bearer"))
}

func validAPIKeyScheme(s SecurityScheme) bool {
	if hasHTTPSchemeFields(s) || s.OpenIDConnectURL != "" {
		return false
	}
	if s.Name == "" {
		return false
	}
	switch s.In {
	case "header", "query", "cookie":
		return true
	default:
		return false
	}
}

func validOpenIDConnectScheme(s SecurityScheme) bool {
	if hasHTTPSchemeFields(s) || hasAPIKeyFields(s) {
		return false
	}
	u, err := url.Parse(s.OpenIDConnectURL)
	if err != nil || u == nil {
		return false
	}
	return u.Scheme == "https" && u.Host != ""
}

func validateAuthenticationHandlers(p AuthenticationProfile) error {
	seen := map[string]bool{}
	for _, handler := range p.Handlers {
		if _, exists := p.Schemes[handler]; !exists {
			return fmt.Errorf("unknown server authentication scheme reference %q", handler)
		}
		if seen[handler] {
			return fmt.Errorf("duplicate server authentication handler %q", handler)
		}
		seen[handler] = true
	}
	return nil
}

func validatePolicyAssertions(policies map[string]PolicyProfile) error {
	for _, name := range sortedKeys(policies) {
		if name == "" || policies[name].EvaluatesAnonymous == nil {
			return fmt.Errorf("server policy %q requires explicit evaluatesAnonymous", name)
		}
	}
	return nil
}

func validateIntrospectionEnforcement(p IntrospectionProfile, hasHandlers bool) error {
	hasRoles := len(p.Roles) > 0
	if hasRoles && explicitlyRequiresAuthentication(p, false) {
		return fmt.Errorf("server introspection roles contradict requireAuthentication=false")
	}
	requiresHandlers := hasRoles || explicitlyRequiresAuthentication(p, true)
	if !hasHandlers && requiresHandlers {
		return fmt.Errorf("server introspection authentication/roles require authentication handlers")
	}
	return nil
}

func explicitlyRequiresAuthentication(p IntrospectionProfile, value bool) bool {
	return p.RequireAuthentication != nil && *p.RequireAuthentication == value
}

// assertionPolicy cannot evaluate. Registry.Build validates declarations only;
// this object is never an application policy or proof of authorization behavior.
type assertionPolicy struct{}

func (assertionPolicy) Authorize(context.Context, authorization.Context) (authorization.Decision, error) {
	return authorization.Decision{}, fmt.Errorf("profile assertions cannot evaluate authorization")
}

func normalizeAssertions(graph *Graph) (*ProfileAssertions, error) {
	server := *graph.Profile.Server
	if err := validateAuthorizationAssertions(graph, server.Authorization); err != nil {
		return nil, err
	}
	if server.Environment == "" {
		server.Environment = "Production"
	}
	server.HTTP = normalizeAssertionHTTP(server.HTTP)
	routeVerification := "not-requested"
	if graph.verifyEndpoints {
		routeVerification = "generated-endpoint-expectations"
	}
	return &ProfileAssertions{
		Provenance: "application-profile-assertion", RouteVerification: routeVerification,
		SecurityVerification: "not-verified-by-route-expectations", SchemaVerification: "not-verified-by-route-expectations",
		Server: server, DiscoveryExposure: assertionDiscoveryExposure(server),
	}, nil
}

func validateAuthorizationAssertions(graph *Graph, profile AuthorizationProfile) error {
	registry := &authorization.Registry{}
	for _, name := range sortedKeys(profile.Policies) {
		options := authorization.PolicyOptions{EvaluatesAnonymous: *profile.Policies[name].EvaluatesAnonymous}
		if err := registry.Register(name, assertionPolicy{}, options); err != nil {
			return fmt.Errorf("server policy assertion: %w", err)
		}
	}
	if _, err := registry.Build(graph.Catalog, authorization.Options{Fallback: profile.Fallback}); err != nil {
		return fmt.Errorf("server authorization assertion: %w", err)
	}
	return nil
}

func normalizeAssertionHTTP(h HTTPProfile) HTTPProfile {
	if h.CorrelationHeader == "" {
		h.CorrelationHeader = "X-Correlation-ID"
	}
	if h.QueryReaders == "" {
		h.QueryReaders = "builtin"
	}
	if h.MaxBodyBytes == 0 {
		h.MaxBodyBytes = 1 << 20
	}
	if h.MaxQueryBytes == 0 {
		h.MaxQueryBytes = 8 << 10
	}
	if h.MaxResponseBytes == 0 {
		h.MaxResponseBytes = 16 << 20
	}
	return h
}

func assertionDiscoveryExposure(server ServerProfile) string {
	p := server.Introspection
	if explicitlyRequiresAuthentication(p, true) || len(p.Roles) > 0 {
		return "authenticated"
	}
	if server.Environment == "Development" || explicitlyRequiresAuthentication(p, false) {
		return "anonymous"
	}
	if p.RequireAuthentication == nil && len(server.Authentication.Handlers) > 0 {
		return "authenticated"
	}
	return "unmapped"
}
