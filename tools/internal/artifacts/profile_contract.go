// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package artifacts

import (
	"encoding/json"
	"fmt"
	"net/url"
	"sort"
	"strings"

	"github.com/cratis/arc.go/metadata"
)

// OpenAPIProfile requests a file-only OpenAPI 3.1.1 document. Out names a
// module-relative .json file; the document is never served over HTTP.
type OpenAPIProfile struct {
	Out                       string   `json:"out,omitempty"`
	Title                     string   `json:"title"`
	Version                   string   `json:"version"`
	Servers                   []string `json:"servers,omitempty"`
	IncludeFrameworkEndpoints bool     `json:"includeFrameworkEndpoints,omitempty"`
	Streaming                 string   `json:"streaming,omitempty"`
}

// ServerProfile is an application assertion. It is never inferred from Builder
// calls, generated endpoint expectations, middleware or application execution.
type ServerProfile struct {
	Runtime        string                `json:"runtime"`
	Environment    string                `json:"environment,omitempty"`
	HTTP           HTTPProfile           `json:"http,omitempty"`
	Authentication AuthenticationProfile `json:"authentication,omitempty"`
	Authorization  AuthorizationProfile  `json:"authorization,omitempty"`
	Introspection  IntrospectionProfile  `json:"introspection,omitempty"`
	Identity       IdentityProfile       `json:"identity,omitempty"`
}

// HTTPProfile describes only builtin request readers and unary publication limits.
type HTTPProfile struct {
	CorrelationHeader string `json:"correlationHeader,omitempty"`
	QueryReaders      string `json:"queryReaders,omitempty"`
	MaxBodyBytes      int64  `json:"maxBodyBytes,omitempty"`
	MaxQueryBytes     int    `json:"maxQueryBytes,omitempty"`
	MaxResponseBytes  int64  `json:"maxResponseBytes,omitempty"`
}

// AuthenticationProfile associates registered handlers, in order, with document schemes.
type AuthenticationProfile struct {
	Schemes  map[string]SecurityScheme `json:"schemes,omitempty"`
	Handlers []string                  `json:"handlers,omitempty"`
}

// SecurityScheme is the bounded standard credential-description subset supported
// by contract analysis. OAuth flows require a later explicit declaration boundary;
// unsupported fields fail decoding instead of silently claiming support.
type SecurityScheme struct {
	Type             string `json:"type"`
	Description      string `json:"description,omitempty"`
	Name             string `json:"name,omitempty"`
	In               string `json:"in,omitempty"`
	Scheme           string `json:"scheme,omitempty"`
	BearerFormat     string `json:"bearerFormat,omitempty"`
	OpenIDConnectURL string `json:"openIdConnectUrl,omitempty"`
}

// AuthorizationProfile asserts fallback declarations and policy guest capability.
type AuthorizationProfile struct {
	Fallback *metadata.Authorization  `json:"fallback,omitempty"`
	Policies map[string]PolicyProfile `json:"policies,omitempty"`
}

// PolicyProfile requires an explicit guest-capability assertion, even when false.
type PolicyProfile struct {
	EvaluatesAnonymous *bool `json:"evaluatesAnonymous"`
}

// IntrospectionProfile preserves omitted exposure settings separately from false.
type IntrospectionProfile struct {
	Enabled               *bool    `json:"enabled,omitempty"`
	RequireAuthentication *bool    `json:"requireAuthentication,omitempty"`
	Roles                 []string `json:"roles,omitempty"`
}

// IdentityProfile names the exact custom details wire type; empty means built-in null details.
type IdentityProfile struct {
	DetailsType string `json:"detailsType,omitempty"`
}

// WireSchemas supplies both directions for an opaque Go type. Raw JSON retains
// exact numeric tokens. This checkpoint checks declarations/references, not full
// JSON Schema validity; the future renderer must validate them before publication.
type WireSchemas struct {
	Input  json.RawMessage `json:"input"`
	Output json.RawMessage `json:"output"`
}

// ResponseField asserts absence or exactly one type/schema for an opaque field.
type ResponseField struct {
	Absent bool            `json:"absent,omitempty"`
	Type   string          `json:"type,omitempty"`
	Schema json.RawMessage `json:"schema,omitempty"`
}

// ProfileAssertions records provenance and the limits of generated verification.
type ProfileAssertions struct {
	Provenance           string        `json:"provenance"`
	RouteVerification    string        `json:"routeVerification"`
	SecurityVerification string        `json:"securityVerification"`
	SchemaVerification   string        `json:"schemaVerification"`
	Server               ServerProfile `json:"server"`
	DiscoveryExposure    string        `json:"discoveryExposure"`
}

func validateContractProfile(profile ApplicationProfile) error {
	if err := validateContractOpenAPI(profile.OpenAPI, profile.Server); err != nil {
		return err
	}
	if err := validateWireSchemaAssertions(profile.WireSchemas); err != nil {
		return err
	}
	if err := validateResponseFieldAssertions(profile.ResponseFields); err != nil {
		return err
	}
	return validateContractServer(profile.Server)
}

func validateContractOpenAPI(p *OpenAPIProfile, server *ServerProfile) error {
	if p == nil {
		return nil
	}
	if server == nil {
		return fmt.Errorf("openapi requires explicit server assertions")
	}
	if strings.TrimSpace(p.Title) == "" || strings.TrimSpace(p.Version) == "" {
		return fmt.Errorf("openapi requires title and version")
	}
	switch p.Streaming {
	case "", "error", "metadata":
	default:
		return fmt.Errorf("unsupported openapi streaming contract %q", p.Streaming)
	}
	return validateOpenAPIServers(p.Servers)
}

func validateOpenAPIServers(servers []string) error {
	for _, server := range servers {
		if !validOpenAPIServer(server) {
			return fmt.Errorf("invalid openapi server %q", server)
		}
	}
	return nil
}

func validOpenAPIServer(server string) bool {
	parsed, err := url.Parse(server)
	if err != nil || server == "" {
		return false
	}
	if !plainServerURL(parsed) {
		return false
	}
	switch parsed.Scheme {
	case "", "http", "https":
		return true
	default:
		return false
	}
}

func plainServerURL(parsed *url.URL) bool {
	return parsed.Fragment == "" && parsed.RawQuery == "" && parsed.User == nil
}

func validateWireSchemaAssertions(assertions map[string]WireSchemas) error {
	for _, key := range sortedKeys(assertions) {
		if err := validateWireSchemaPair(key, assertions[key]); err != nil {
			return err
		}
	}
	return nil
}

func validateWireSchemaPair(key string, schemas WireSchemas) error {
	if key == "" {
		return fmt.Errorf("wireSchemas requires exact Go type keys")
	}
	if err := validateSchemaAssertion(schemas.Input); err != nil {
		return fmt.Errorf("wireSchemas %s input: %w", key, err)
	}
	if err := validateSchemaAssertion(schemas.Output); err != nil {
		return fmt.Errorf("wireSchemas %s output: %w", key, err)
	}
	return nil
}

func validateResponseFieldAssertions(assertions map[string]map[string]ResponseField) error {
	for _, identity := range sortedKeys(assertions) {
		if err := validateArtifactResponseFields(identity, assertions[identity]); err != nil {
			return err
		}
	}
	return nil
}

func validateArtifactResponseFields(identity string, fields map[string]ResponseField) error {
	for _, path := range sortedKeys(fields) {
		ref := responseFieldReference{identity: identity, path: path}
		if err := ref.validate(fields[path]); err != nil {
			return err
		}
	}
	return nil
}

type responseFieldReference struct {
	identity string
	path     string
}

func (ref responseFieldReference) validate(field ResponseField) error {
	if !ref.complete() || responseFieldAssertionCount(field) != 1 {
		return fmt.Errorf("responseFields %s.%s requires exactly one absent/type/schema declaration", ref.identity, ref.path)
	}
	if len(field.Schema) == 0 {
		return nil
	}
	if err := validateSchemaAssertion(field.Schema); err != nil {
		return fmt.Errorf("responseFields %s.%s: %w", ref.identity, ref.path, err)
	}
	return nil
}

func (ref responseFieldReference) complete() bool {
	return ref.identity != "" && ref.path != ""
}

func responseFieldAssertionCount(field ResponseField) int {
	count := 0
	if field.Absent {
		count++
	}
	if field.Type != "" {
		count++
	}
	if len(field.Schema) > 0 {
		count++
	}
	return count
}

func sortedKeys[V any](values map[string]V) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

type responseReferences struct {
	artifacts map[string]bool
	commands  map[string]bool
}

func validateResponseReferences(graph *Graph) error {
	refs, err := collectResponseReferences(graph)
	if err != nil {
		return err
	}
	for _, identity := range sortedKeys(graph.Profile.ResponseFields) {
		if err := refs.validatePaths(identity, graph.Profile.ResponseFields[identity]); err != nil {
			return err
		}
	}
	return validateIdentityDetailsReference(graph.Profile)
}

func collectResponseReferences(graph *Graph) (responseReferences, error) {
	refs := responseReferences{artifacts: map[string]bool{}, commands: map[string]bool{}}
	for _, command := range graph.Commands {
		identity := command.Declaration.Type.Identity()
		refs.artifacts[identity] = true
		refs.commands[identity] = true
		if err := validateCommandResponseField(command, identity, graph.Profile.ResponseFields[identity]); err != nil {
			return refs, err
		}
	}
	for _, query := range graph.Queries {
		refs.artifacts[query.Declaration.Identity()] = true
	}
	return refs, nil
}

func validateCommandResponseField(command CommandDescriptor, identity string, fields map[string]ResponseField) error {
	field, exists := fields["response"]
	if !exists {
		return nil
	}
	if contradictsResponsePresence(command.ResponseKind, field.Absent) {
		return fmt.Errorf("responseFields %s.response contradicts known response presence", identity)
	}
	if contradictsTypedResponse(command.Response, field) {
		return fmt.Errorf("responseFields %s.response contradicts typed response; use its exact type or wireSchemas", identity)
	}
	return nil
}

func contradictsResponsePresence(kind string, absent bool) bool {
	switch kind {
	case "none":
		return !absent
	case "value":
		return absent
	default:
		return false
	}
}

func contradictsTypedResponse(response *WireType, field ResponseField) bool {
	if response == nil || response.Kind == "declared" {
		return false
	}
	if len(field.Schema) > 0 {
		return true
	}
	if field.Type == "" || response.Contract == nil {
		return false
	}
	return field.Type != response.Contract.Declared
}

func (refs responseReferences) validatePaths(identity string, fields map[string]ResponseField) error {
	frameworkPath := frameworkResponsePath(identity)
	if !refs.artifacts[identity] && frameworkPath == "" {
		return fmt.Errorf("unknown responseFields artifact reference %q", identity)
	}
	for _, path := range sortedKeys(fields) {
		if !refs.allowsPath(identity, path, frameworkPath) {
			return fmt.Errorf("unknown or unsupported responseFields path %s.%s", identity, path)
		}
	}
	return nil
}

func (refs responseReferences) allowsPath(identity, path, frameworkPath string) bool {
	if frameworkPath != "" && path == frameworkPath {
		return true
	}
	switch path {
	case "response":
		return refs.commands[identity]
	case "validationResults.state":
		return refs.artifacts[identity]
	default:
		return false
	}
}

func frameworkResponsePath(identity string) string {
	switch identity {
	case "Cratis.ValidationResult":
		return "state"
	case "Cratis.Identity":
		return "details"
	case "Cratis.Discovery":
		return "schema"
	default:
		return ""
	}
}

func validateIdentityDetailsReference(profile ApplicationProfile) error {
	if profile.Server == nil || profile.Server.Identity.DetailsType == "" {
		return nil
	}
	key := profile.Server.Identity.DetailsType
	if _, exists := profile.WireSchemas[key]; !exists {
		return fmt.Errorf("identity detailsType %q requires explicit input/output wireSchemas", key)
	}
	return nil
}
