// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package arc

import (
	"context"
	"errors"
	"fmt"
	"github.com/cratis/arc.go/availability"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/cratis/arc.go/authentication"
	"github.com/cratis/arc.go/metadata"
)

type rawHandler struct {
	pattern string
	handler http.Handler
}

var frameworkPaths = []string{"/.cratis/me", "/.cratis/commands", "/.cratis/queries", "/.cratis/identity-details/schema", authorizationPath, "/.cratis/users", "/.cratis/tenants", rehearsalsPath}

// Handle registers a borrowed raw handler with normal ServeMux pattern syntax.
// Exact Arc/reserved-path ownership conflicts fail Build. Overlapping subtree
// and catch-all handlers are fallbacks: Arc routes and /.cratis/* always win.
func (b *Builder) Handle(pattern string, handler http.Handler) error {
	if b.attempted {
		return ErrFrozen
	}
	if nilValue(handler) || pattern == "" {
		return ErrInvalidOptions
	}
	b.rawHandlers = append(b.rawHandlers, rawHandler{pattern, handler})
	return nil
}

func (a *Application) compileRoutes(raw []rawHandler) error {
	access, err := a.configureAccess()
	if err != nil {
		return err
	}
	endpoints := a.collectEndpoints(access)
	if err := a.buildRouteTable(endpoints); err != nil {
		return err
	}
	custom, err := a.compileRawHandlers(raw)
	if err != nil {
		return err
	}
	mux, err := a.arcMux()
	if err != nil {
		return err
	}
	a.rawMux = custom
	a.endpoints = endpoints
	a.handler = a.routingHandler(mux, custom)
	return nil
}

// configureAccess resolves discovery access and the authentication chain.
func (a *Application) configureAccess() (discoveryMode, error) {
	access, err := discoveryAccess(a.options)
	if err != nil {
		return 0, err
	}
	a.discovery = access
	chain, err := authentication.New(a.options.Authentication...)
	if err != nil {
		return 0, err
	}
	a.authentication, err = chain.WithEnrichment(authentication.Enrichment{
		Transformations: a.options.ClaimsTransformations,
		RolesProviders:  a.options.RolesProviders,
		Report: func(ctx context.Context, reason string) {
			a.hostFailure(ctx, "Claims enrichment refused the request", errors.New(reason), slog.LevelWarn)
		},
	})
	return access, err
}

// collectEndpoints returns the application endpoints followed by every
// endpoint Arc serves itself, in registration order.
func (a *Application) collectEndpoints(access discoveryMode) []metadata.Endpoint {
	endpoints := slices.Clone(a.endpoints)
	endpoints = append(endpoints, headEndpoints(a.endpoints)...)
	endpoints = append(endpoints, a.queryHealthEndpoints()...)
	endpoints = append(endpoints, a.frameworkEndpoints(access)...)
	endpoints = append(endpoints, readEndpoints(a.optionalPaths(access))...)
	return append(endpoints, hubEndpoints()...)
}

func headEndpoints(endpoints []metadata.Endpoint) []metadata.Endpoint {
	var heads []metadata.Endpoint
	for _, e := range endpoints {
		if e.Method == "GET" {
			e.Method = "HEAD"
			heads = append(heads, e)
		}
	}
	return heads
}

func (a *Application) queryHealthEndpoints() []metadata.Endpoint {
	if a.options.QueryHealth == nil {
		return nil
	}
	methods := []string{"GET", "HEAD"}
	if a.options.Routes.EnableQueryHTTPMethod {
		methods = append(methods, "QUERY")
	}
	var endpoints []metadata.Endpoint
	for _, method := range methods {
		endpoints = append(endpoints, metadata.Endpoint{Identity: string(QueryHealthName), Method: method, Path: queryHealthPath})
	}
	return endpoints
}

func (a *Application) frameworkEndpoints(access discoveryMode) []metadata.Endpoint {
	var paths []string
	for _, path := range frameworkPaths {
		if a.frameworkPathServed(path, access) {
			paths = append(paths, path)
		}
	}
	return readEndpoints(paths)
}

// frameworkPathServed reports whether a framework path is served: only
// /.cratis/me without discovery, and no introspection when it is disabled.
func (a *Application) frameworkPathServed(path string, access discoveryMode) bool {
	if path != "/.cratis/me" && access == discoveryUnavailable {
		return false
	}
	introspection := path == "/.cratis/commands" || path == "/.cratis/queries"
	return !introspection || !a.introspectionDisabled()
}

func (a *Application) introspectionDisabled() bool {
	enabled := a.options.Introspection.Enabled
	return enabled != nil && !*enabled
}

func (a *Application) optionalPaths(access discoveryMode) []string {
	var optional []string
	if a.options.Switching.SelectionOffered() {
		optional = append(optional, selectableRehearsalPath)
	}
	if a.availability != nil && access != discoveryUnavailable {
		optional = append(optional, availability.ModelPath)
	}
	return optional
}

// hubEndpoints serves the WebSocket and SSE hubs with GET/HEAD and the SSE
// subscription controls with POST.
func hubEndpoints() []metadata.Endpoint {
	endpoints := readEndpoints([]string{hubWSPath, hubSSEPath})
	for _, path := range []string{hubSSEPath + "/subscribe", hubSSEPath + "/unsubscribe"} {
		endpoints = append(endpoints, metadata.Endpoint{Identity: path, Method: "POST", Path: path})
	}
	return endpoints
}

// readEndpoints returns GET and HEAD endpoints identified by their path.
func readEndpoints(paths []string) []metadata.Endpoint {
	var endpoints []metadata.Endpoint
	for _, path := range paths {
		for _, method := range []string{"GET", "HEAD"} {
			endpoints = append(endpoints, metadata.Endpoint{Identity: path, Method: method, Path: path})
		}
	}
	return endpoints
}

func (a *Application) buildRouteTable(endpoints []metadata.Endpoint) error {
	a.routeTable = make(map[string]map[string]metadata.Endpoint)
	for _, e := range endpoints {
		if err := a.addRoute(e); err != nil {
			return err
		}
	}
	return nil
}

func (a *Application) addRoute(e metadata.Endpoint) error {
	if a.claimsReservedPath(e) || a.caseConflict(e.Path) {
		return ErrRouteConflict
	}
	methods := a.routeTable[e.Path]
	if methods == nil {
		methods = make(map[string]metadata.Endpoint)
		a.routeTable[e.Path] = methods
	}
	if _, exists := methods[e.Method]; exists {
		return ErrRouteConflict
	}
	methods[e.Method] = e
	return nil
}

// claimsReservedPath reports whether a non-framework endpoint takes a /.cratis
// path other than the query health and availability endpoints.
func (a *Application) claimsReservedPath(e metadata.Endpoint) bool {
	if strings.HasPrefix(e.Identity, "/.cratis/") || !reservedPath(e.Path) {
		return false
	}
	healthEndpoint := a.options.QueryHealth != nil && e.Path == queryHealthPath && e.Identity == string(QueryHealthName)
	availabilityEndpoint := a.availability != nil && e.Path == availability.Path
	return !healthEndpoint && !availabilityEndpoint
}

func (a *Application) caseConflict(path string) bool {
	for existing := range a.routeTable {
		if existing != path && strings.EqualFold(existing, path) {
			return true
		}
	}
	return false
}

func (a *Application) compileRawHandlers(raw []rawHandler) (*http.ServeMux, error) {
	custom := http.NewServeMux()
	for _, h := range raw {
		if err := muxHandle(custom, h.pattern, h.handler); err != nil {
			return nil, err
		}
		if err := a.probeRawHandler(h); err != nil {
			return nil, err
		}
	}
	return custom, nil
}

// probeRawHandler probes an exact pattern in isolation, including host
// constraints. Subtree and wildcard patterns are allowed fallbacks, never Arc
// route owners.
func (a *Application) probeRawHandler(h rawHandler) error {
	probe := http.NewServeMux()
	if err := muxHandle(probe, h.pattern, h.handler); err != nil {
		return err
	}
	host, pattern := splitRawPattern(h.pattern)
	exact := strings.TrimSuffix(pattern, "{$}")
	if strings.Contains(exact, "{") || strings.HasSuffix(pattern, "/") {
		return nil
	}
	if reservedPath(exact) {
		return fmt.Errorf("%w: %s owns reserved path %s", ErrRouteConflict, h.pattern, exact)
	}
	if !a.ownsPath(exact) {
		return nil
	}
	return probeOverlap(probe, h.pattern, host, exact)
}

// splitRawPattern drops the method and splits the host from the path.
func splitRawPattern(pattern string) (host, path string) {
	if _, rest, ok := strings.Cut(pattern, " "); ok {
		pattern = rest
	}
	if i := strings.IndexByte(pattern, '/'); i > 0 {
		return pattern[:i], pattern[i:]
	}
	return "example.invalid", pattern
}

func (a *Application) ownsPath(path string) bool {
	_, routed := a.routeTable[path]
	return routed || slices.Contains(frameworkPaths, path)
}

func probeOverlap(probe *http.ServeMux, pattern, host, path string) error {
	method := "ARC-PROBE"
	if first, _, ok := strings.Cut(pattern, " "); ok {
		method = first
	}
	for _, m := range []string{method, "GET", "HEAD", "POST", "QUERY", "OPTIONS"} {
		r := &http.Request{Method: m, Host: host, URL: &url.URL{Path: path}}
		if _, p := probe.Handler(r); p != "" {
			return fmt.Errorf("%w: %s overlaps %s", ErrRouteConflict, pattern, path)
		}
	}
	return nil
}

func (a *Application) arcMux() (*http.ServeMux, error) {
	mux := http.NewServeMux()
	for path, methods := range a.routeTable {
		if err := a.handlePath(mux, path, methods); err != nil {
			return nil, err
		}
	}
	return mux, nil
}

func (a *Application) handlePath(mux *http.ServeMux, path string, methods map[string]metadata.Endpoint) error {
	names := make([]string, 0, len(methods))
	for method := range methods {
		names = append(names, method)
	}
	slices.Sort(names)
	allow := strings.Join(names, ", ")
	if err := muxHandle(mux, literalPattern(path), http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Allow", allow)
		w.WriteHeader(http.StatusMethodNotAllowed)
	})); err != nil {
		return err
	}
	for _, e := range methods {
		if err := muxHandle(mux, e.Method+" "+literalPattern(path), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { a.dispatch(w, r, e) })); err != nil {
			return err
		}
	}
	return nil
}

// routingHandler serves Arc routes first, keeps unknown /.cratis paths
// unserved and falls back to the borrowed raw handlers.
func (a *Application) routingHandler(mux, custom *http.ServeMux) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, known := a.routeTable[r.URL.Path]; known {
			mux.ServeHTTP(w, r)
			return
		}
		if reservedPath(r.URL.Path) {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		handler, pattern := custom.Handler(r)
		if pattern != "" {
			handler.ServeHTTP(w, r)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	})
}
func reservedPath(path string) bool {
	return strings.EqualFold(path, "/.cratis") || strings.HasPrefix(strings.ToLower(path), "/.cratis/")
}

func muxHandle(mux *http.ServeMux, pattern string, h http.Handler) (err error) {
	defer func() {
		if v := recover(); v != nil {
			err = fmt.Errorf("%w: %v", ErrRouteConflict, v)
		}
	}()
	mux.Handle(pattern, h)
	return nil
}
func literalPattern(path string) string {
	if strings.HasSuffix(path, "/") {
		return path + "{$}"
	}
	return path
}
func canonicalPath(r *http.Request) bool {
	if r.URL == nil || !wellFormedPath(r.URL.Path) {
		return false
	}
	canonical := (&url.URL{Path: r.URL.Path}).EscapedPath()
	return r.URL.EscapedPath() == canonical
}

// wellFormedPath reports whether a path is rooted, uses only single forward
// slashes and has no dot segments.
func wellFormedPath(path string) bool {
	rooted := strings.HasPrefix(path, "/") && !strings.ContainsAny(path, "\\")
	return rooted && !strings.Contains(path, "//") && !slices.ContainsFunc(strings.Split(path, "/"), dotSegment)
}

func dotSegment(segment string) bool {
	return segment == "." || segment == ".."
}

func (a *Application) dispatch(w http.ResponseWriter, r *http.Request, e metadata.Endpoint) {
	if a.dispatchHub(w, r, e.Path) {
		return
	}
	if e.Method == "POST" {
		a.commandEndpoint(w, r, e)
		return
	}
	if !strings.HasPrefix(e.Identity, "/.cratis/") {
		a.queryEndpoint(w, r, e)
		return
	}
	if e.Path == "/.cratis/me" {
		a.identityEndpoint(w, r)
		return
	}
	if e.Path == selectableRehearsalPath {
		a.selectableRehearsalsEndpoint(w, r)
		return
	}
	a.discoveryEndpoint(w, r)
}

// dispatchHub serves the hub endpoints and reports whether the path was one.
func (a *Application) dispatchHub(w http.ResponseWriter, r *http.Request, path string) bool {
	switch path {
	case hubWSPath:
		a.hubWebSocketEndpoint(w, r)
	case hubSSEPath:
		a.hubSSEEndpoint(w, r)
	case hubSSEPath + "/subscribe":
		a.hubSSEControl(w, r, true)
	case hubSSEPath + "/unsubscribe":
		a.hubSSEControl(w, r, false)
	default:
		return false
	}
	return true
}

type discoveryMode uint8

const (
	discoveryUnavailable discoveryMode = iota
	discoveryAnonymous
	discoveryAuthenticated
)

func discoveryAccess(o Options) (discoveryMode, error) {
	if slices.ContainsFunc(o.Introspection.Roles, blankRole) {
		return 0, ErrInvalidOptions
	}
	required, err := discoveryRequiresAuthentication(o.Introspection, o.Environment)
	if err != nil {
		return 0, err
	}
	if !required {
		return discoveryAnonymous, nil
	}
	if len(o.Authentication) > 0 {
		return discoveryAuthenticated, nil
	}
	if demandsAuthentication(o.Introspection) {
		return 0, ErrAuthenticationSetup
	}
	return discoveryUnavailable, nil
}

func blankRole(role string) bool {
	return strings.TrimSpace(role) == ""
}

// discoveryRequiresAuthentication applies, in order of precedence: roles
// (which cannot be combined with an explicit opt-out), the explicit setting,
// and the environment default.
func discoveryRequiresAuthentication(introspection IntrospectionOptions, environment string) (bool, error) {
	explicit := introspection.RequireAuthentication
	if len(introspection.Roles) > 0 {
		if explicit != nil && !*explicit {
			return false, ErrInvalidOptions
		}
		return true, nil
	}
	if explicit != nil {
		return *explicit, nil
	}
	return environment != "Development", nil
}

// demandsAuthentication reports whether discovery authentication was asked for
// explicitly or through roles, rather than by the environment default.
func demandsAuthentication(introspection IntrospectionOptions) bool {
	explicit := introspection.RequireAuthentication
	return explicit != nil && *explicit || len(introspection.Roles) > 0
}
