// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package metadata

import (
	"fmt"
	"slices"
	"strings"
	"unicode"
)

// Endpoint is a resolved literal method/path pair. Resolve returns fresh values.
type Endpoint struct {
	// Identity is the artifact identity, unaffected by route options.
	Identity string
	// Method is POST, GET or QUERY.
	Method string
	// Path is the resolved path; explicit paths retain casing and trailing slashes.
	Path string
	// ValidateOnly identifies a command's validation endpoint.
	ValidateOnly bool
}

// CollisionError names both owners of a conflicting identity or method/path.
// Resolve sorts artifacts first so errors do not depend on registration order.
type CollisionError struct {
	// Key is the conflicting identity or HTTP method/path.
	Key string
	// First is the first owner in deterministic identity order.
	First string
	// Second is the second owner.
	Second string
}

// Error describes a collision without silently selecting a winning performer.
func (e *CollisionError) Error() string {
	return fmt.Sprintf("metadata collision %q between %q and %q", e.Key, e.First, e.Second)
}

type artifact struct {
	identity, namespace, name, path string
	command                         bool
	httpMethod                      QueryHTTPMethod
}

// Resolve validates descriptor identities and returns routes sorted by identity and
// method. Conflicts are case-insensitive per HTTP method, including /validate.
// Commands and queries may share paths when methods differ. It never retains catalog.
// Only literal absolute paths are supported; templates and unsafe/ambiguous paths
// fail explicitly. An empty method override falls back to convention, not model path.
func Resolve(catalog Catalog, options Options) ([]Endpoint, error) {
	if catalog.Version != Version {
		return nil, fmt.Errorf("unsupported metadata version %d (want %d)", catalog.Version, Version)
	}
	if options.SegmentsToSkip < 0 {
		return nil, fmt.Errorf("segments to skip must not be negative")
	}
	artifacts, err := sortedArtifacts(catalog, options)
	if err != nil {
		return nil, err
	}
	groups, err := countRouteGroups(artifacts, options)
	if err != nil {
		return nil, err
	}
	endpoints := make([]Endpoint, 0, len(artifacts)*2)
	seen := make(map[string]string)
	for _, a := range artifacts {
		path := artifactPath(a, options, groups)
		if err := validatePath(path); err != nil {
			return nil, fmt.Errorf("route for %s: %w", a.identity, err)
		}
		endpoints, err = appendRoutes(endpoints, seen, artifactRoutes(a, path, options))
		if err != nil {
			return nil, err
		}
	}
	return endpoints, nil
}

func sortedArtifacts(catalog Catalog, options Options) ([]artifact, error) {
	artifacts := make([]artifact, 0, len(catalog.Commands)+len(catalog.Queries))
	for _, c := range catalog.Commands {
		artifacts = append(artifacts, artifact{identity: c.Type.Identity(), namespace: c.Type.Namespace, name: c.Type.Name, path: c.Path, command: true})
	}
	for _, q := range catalog.Queries {
		a, err := queryArtifact(q, options.EnableQueryHTTPMethod)
		if err != nil {
			return nil, err
		}
		artifacts = append(artifacts, a)
	}
	slices.SortFunc(artifacts, func(a, b artifact) int { return strings.Compare(a.identity, b.identity) })
	return artifacts, nil
}

func queryArtifact(q Query, enableQueryHTTPMethod bool) (artifact, error) {
	if err := validateType(q.ReadModel); err != nil {
		return artifact{}, err
	}
	path := q.ReadModelPath
	if q.Path != nil {
		path = *q.Path
	}
	switch q.HTTPMethod {
	case QueryHTTPDefault, QueryHTTPGet:
	case QueryHTTPQuery:
		if !enableQueryHTTPMethod {
			return artifact{}, fmt.Errorf("QUERY support disabled for %s", q.Identity())
		}
	default:
		return artifact{}, fmt.Errorf("unsupported query HTTP method %q", q.HTTPMethod)
	}
	return artifact{identity: q.Identity(), namespace: q.ReadModel.Namespace, name: q.Name, path: path, httpMethod: q.HTTPMethod}, nil
}

func countRouteGroups(artifacts []artifact, options Options) (map[string]int, error) {
	groups := make(map[string]int)
	for i, a := range artifacts {
		if err := validateType(TypeName{Namespace: a.namespace, Name: a.name}); err != nil {
			return nil, err
		}
		if i > 0 && artifacts[i-1].identity == a.identity {
			return nil, &CollisionError{Key: a.identity, First: a.identity, Second: a.identity}
		}
		groups[group(a, options)]++
	}
	return groups, nil
}

func artifactPath(a artifact, options Options, groups map[string]int) string {
	include := options.IncludeQueryName
	if a.command {
		include = options.IncludeCommandName
	}
	if a.path != "" {
		return a.path
	}
	return route(a, options, include || groups[group(a, options)] > 1)
}

func artifactRoutes(a artifact, path string, options Options) []Endpoint {
	if a.command {
		return []Endpoint{{a.identity, "POST", path, false}, {a.identity, "POST", path + "/validate", true}}
	}
	if a.httpMethod == QueryHTTPQuery {
		return []Endpoint{{Identity: a.identity, Method: "QUERY", Path: path}}
	}
	routes := []Endpoint{{Identity: a.identity, Method: "GET", Path: path}}
	if options.EnableQueryHTTPMethod && a.httpMethod == QueryHTTPDefault {
		routes = append(routes, Endpoint{Identity: a.identity, Method: "QUERY", Path: path})
	}
	return routes
}

func appendRoutes(endpoints []Endpoint, seen map[string]string, routes []Endpoint) ([]Endpoint, error) {
	for _, endpoint := range routes {
		if err := validatePath(endpoint.Path); err != nil {
			return nil, fmt.Errorf("route for %s: %w", endpoint.Identity, err)
		}
		key := endpoint.Method + " " + strings.ToLower(endpoint.Path)
		if first, ok := seen[key]; ok {
			return nil, &CollisionError{key, first, endpoint.Identity}
		}
		seen[key] = endpoint.Identity
		endpoints = append(endpoints, endpoint)
	}
	return endpoints, nil
}

func group(a artifact, o Options) string {
	return fmt.Sprintf("%t:%s", a.command, strings.Join(location(a.namespace, o.SegmentsToSkip), "."))
}

func route(a artifact, o Options, include bool) string {
	parts := []string{strings.Trim(o.RoutePrefix, "/")}
	for _, segment := range location(a.namespace, o.SegmentsToSkip) {
		parts = append(parts, kebab(segment))
	}
	if include {
		parts = append(parts, kebab(a.name))
	}
	path := "/" + strings.ToLower(strings.Join(parts, "/"))
	for strings.Contains(path, "//") {
		path = strings.ReplaceAll(path, "//", "/")
	}
	path = strings.TrimRight(path, "/")
	if path == "" {
		return "/"
	}
	return path
}

func kebab(value string) string {
	var b strings.Builder
	previous := rune(0)
	for i, c := range value {
		if c == '_' {
			b.WriteRune('-')
			previous = c
			continue
		}
		if i > 0 && startsKebabWord(c, previous) {
			b.WriteRune('-')
		}
		b.WriteRune(unicode.ToLower(c))
		previous = c
	}
	return b.String()
}

func startsKebabWord(c, previous rune) bool {
	return unicode.IsUpper(c) && previous != '_'
}

func validateType(t TypeName) error {
	names := []string{t.Name}
	if t.Namespace != "" {
		names = append(names, strings.Split(t.Namespace, ".")...)
	}
	for _, name := range names {
		if err := validateIdentitySegment(t, name); err != nil {
			return err
		}
	}
	return nil
}

func validateIdentitySegment(t TypeName, name string) error {
	if name == "" {
		return fmt.Errorf("empty identity segment in %q", t.Identity())
	}
	for i, c := range name {
		if !identityRune(c, i) {
			return fmt.Errorf("invalid identity segment %q", name)
		}
	}
	return nil
}

func identityRune(c rune, i int) bool {
	if c == '_' || unicode.IsLetter(c) {
		return true
	}
	return i > 0 && unicode.IsDigit(c)
}

func validatePath(path string) error {
	if !strings.HasPrefix(path, "/") {
		return fmt.Errorf("path must be absolute")
	}
	if strings.IndexFunc(path, nonLiteralPathRune) >= 0 {
		return fmt.Errorf("path must be literal and unescaped")
	}
	if slices.ContainsFunc(strings.Split(path, "/"), isDotSegment) {
		return fmt.Errorf("dot path segments are unsupported")
	}
	if strings.Contains(path, "//") {
		return fmt.Errorf("repeated slashes are unsupported in explicit paths")
	}
	return nil
}

func nonLiteralPathRune(c rune) bool {
	return unicode.IsSpace(c) || unicode.IsControl(c) || strings.ContainsRune("{}?#%\\", c)
}

func isDotSegment(s string) bool {
	return s == "." || s == ".."
}
