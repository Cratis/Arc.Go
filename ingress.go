// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package arc

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"runtime/debug"
	"strconv"
	"strings"
	"time"

	"github.com/cratis/arc.go/authentication"
	"github.com/cratis/arc.go/availability"
	"github.com/cratis/arc.go/commands"
	"github.com/cratis/arc.go/correlation"
	"github.com/cratis/arc.go/execution"
	"github.com/cratis/arc.go/identity"
	"github.com/cratis/arc.go/internal/httptransport"
	boundary "github.com/cratis/arc.go/internal/pipeline"
	"github.com/cratis/arc.go/internal/streaming"
	"github.com/cratis/arc.go/metadata"
	"github.com/cratis/arc.go/queries"
	"github.com/cratis/arc.go/tenancy"
	"github.com/cratis/arc.go/validation"
)

func headerValues(h http.Header, name string) []string {
	var values []string
	for key, v := range h {
		if strings.EqualFold(key, name) {
			values = append(values, v...)
		}
	}
	return values
}
func (a *Application) serveIngress(w http.ResponseWriter, r *http.Request, observed *responseWriter) {
	r, diagnostic := a.beginHTTPDiagnostics(r)
	defer diagnostic.finish(r.Context())
	text := ""
	if values := headerValues(r.Header, a.options.HTTP.CorrelationHeader); len(values) == 1 {
		text = values[0]
	}
	id, err := correlation.Resolve(r.Context(), text)
	if err != nil {
		w.WriteHeader(500)
		return
	}
	w.Header().Set(a.options.HTTP.CorrelationHeader, id.String())
	a.prepareHeaders(w, r)
	ctx := correlation.WithID(r.Context(), id)
	ctx, err = a.requestReceipt(ctx)
	if err != nil {
		w.WriteHeader(500)
		return
	}
	work, release, err := a.admit(ctx)
	if err != nil {
		w.WriteHeader(503)
		return
	}
	defer release()
	r = r.WithContext(work)
	defer a.recoverIngressPanic(w, r, observed)
	if !canonicalPath(r) {
		w.WriteHeader(400)
		return
	}
	a.requestHandler.ServeHTTP(w, r)
}

func (a *Application) requestReceipt(ctx context.Context) (context.Context, error) {
	var received time.Time
	if err := boundary.Call(ctx, func(context.Context) error { received = a.options.Clock(); return nil }); err != nil {
		return nil, err
	}
	return execution.WithReceivedAt(context.WithValue(ctx, httpReceiptKey{}, received), received), nil
}

func (a *Application) recoverIngressPanic(w http.ResponseWriter, r *http.Request, observed *responseWriter) {
	value := recover()
	if value == nil {
		return
	}
	if err, ok := value.(error); ok && errors.Is(err, http.ErrAbortHandler) {
		panic(http.ErrAbortHandler)
	}
	err := &execution.PanicError{Value: value, Stack: debug.Stack()}
	if observed.status != 0 || observed.hijacked {
		a.hostFailure(r.Context(), "HTTP ingress panicked after publication", err)
		return
	}
	e, matched := a.routeTable[r.URL.Path][r.Method]
	if !matched {
		e = metadata.Endpoint{Identity: "/.cratis/raw"}
	}
	w.Header().Del("Content-Length")
	w.Header().Del("Content-Type")
	a.ingressFailure(w, r, e, err, 500)
}

type httpReceiptKey struct{}

// httpPipelineContext installs forwarding only for the immediate endpoint call.
// The ingress timestamp is ordinary metadata everywhere else, not a capability
// to reuse that timestamp for unrelated backend operations.
func httpPipelineContext(ctx context.Context) context.Context {
	if diagnostic, _ := ctx.Value(httpDiagnosticsKey{}).(*httpDiagnostics); diagnostic != nil {
		ctx = boundary.ForwardDiagnostics(ctx, diagnostic.attempt)
		ctx = context.WithValue(ctx, httpDiagnosticsKey{}, (*httpDiagnostics)(nil))
	}
	received, ok := ctx.Value(httpReceiptKey{}).(time.Time)
	ctx = context.WithValue(ctx, httpReceiptKey{}, nil)
	if ok {
		return boundary.ForwardReceipt(ctx, received)
	}
	return ctx
}

func (a *Application) prepareHeaders(w http.ResponseWriter, r *http.Request) {
	e, matched := a.routeTable[r.URL.Path][r.Method]
	if !matched {
		return
	}
	if r.Method == "QUERY" {
		w.Header().Set("Cache-Control", "no-store")
	}
	if !a.privateIngressEndpoint(e) {
		return
	}
	privateCache(w)
	if e.Path == "/.cratis/me" {
		expireLegacyCookie(w, r)
	}
}

func (a *Application) privateIngressEndpoint(e metadata.Endpoint) bool {
	switch {
	case strings.HasPrefix(e.Identity, "/.cratis/"), e.Path == queryHealthPath:
		return true
	default:
		return a.availability != nil && e.Path == availability.Path
	}
}

func (a *Application) authenticateAndDispatch(w http.ResponseWriter, r *http.Request) {
	e, authenticate := a.ingressEndpoint(r)
	if !authenticate {
		a.handler.ServeHTTP(w, r)
		return
	}
	r, initial, status := a.admitInitialSSESubscription(r)
	if status != 0 {
		w.WriteHeader(status)
		return
	}
	ctx := r.Context()
	result, err := a.authenticateIngress(ctx, r)
	if err != nil {
		a.ingressFailure(w, r, e, err, 500)
		return
	}
	if result.Failure() != nil {
		a.ingressFailure(w, r, e, nil, 401)
		return
	}
	principal, _ := result.Principal()
	r, status = initial.admit(r.WithContext(identity.WithPrincipal(ctx, principal)))
	if status != 0 {
		w.WriteHeader(status)
		return
	}
	if a.refuseDirectCallerIdentity(w, r, e) {
		return
	}
	a.dispatchAuthenticated(w, r, e)
}

func (a *Application) dispatchAuthenticated(w http.ResponseWriter, r *http.Request, e metadata.Endpoint) {
	ctx := r.Context()
	if e.Path == hubSSEPath+"/subscribe" {
		var handled bool
		ctx, handled = a.admitHubSubscribeIngress(w, r)
		if handled {
			return
		}
	}
	// On the shared WebSocket hub, tenant and rehearsal checks apply to the handshake.
	// Caller identity is checked for each subscription once the query is known.
	tenant, err := a.resolveIngressTenant(ctx, r)
	if err != nil {
		a.ingressFailure(w, r, e, err, ingressTenantStatus(err))
		return
	}
	ctx = tenancy.WithTenant(ctx, tenant)
	ctx, admitted, err := a.admitRehearsal(w, r.WithContext(ctx))
	if err != nil {
		a.ingressFailure(w, r, e, err, 500)
		return
	}
	if !admitted {
		return
	}
	a.handler.ServeHTTP(w, r.WithContext(ctx))
}

// Direct caller-identity queries refuse unidentified callers before tenant selection,
// rehearsal admission, availability and authorization. Other endpoints are unaffected.
func (a *Application) refuseDirectCallerIdentity(w http.ResponseWriter, r *http.Request, e metadata.Endpoint) bool {
	if e.Method == http.MethodPost || strings.HasPrefix(e.Identity, "/.cratis/") {
		return false
	}
	registration, ok := a.queries.Lookup(queries.FullyQualifiedQueryName(e.Identity))
	if !ok || registration.CallerIdentityAvailable(r.Context()) {
		return false
	}
	a.publish(w, r, http.StatusForbidden, queries.Unauthorized[any](correlation.FromContext(r.Context()), "caller identity required"))
	return true
}

func (a *Application) ingressEndpoint(r *http.Request) (metadata.Endpoint, bool) {
	methods, known := a.routeTable[r.URL.Path]
	if known {
		e, matched := methods[r.Method]
		return e, matched
	}
	// Unknown-route outcomes are not authentication challenges.
	if reservedPath(r.URL.Path) {
		return metadata.Endpoint{}, false
	}
	if _, pattern := a.rawMux.Handler(r); pattern == "" {
		return metadata.Endpoint{}, false
	}
	return metadata.Endpoint{Identity: "/.cratis/raw"}, true
}

func (a *Application) authenticateIngress(ctx context.Context, r *http.Request) (authentication.Result, error) {
	var result authentication.Result
	err := boundary.Call(ctx, func(ctx context.Context) error {
		var err error
		result, err = a.authentication.Authenticate(ctx, r)
		return err
	})
	return result, err
}

func (a *Application) resolveIngressTenant(ctx context.Context, r *http.Request) (tenancy.ID, error) {
	var tenant tenancy.ID
	err := boundary.Call(ctx, func(ctx context.Context) error {
		var err error
		tenant, err = a.options.TenantResolver.Resolve(ctx, r.WithContext(ctx))
		return err
	})
	return tenant, err
}

func ingressTenantStatus(err error) int {
	switch {
	case errors.Is(err, tenancy.ErrInvalidID), errors.Is(err, tenancy.ErrAmbiguousSelection), errors.Is(err, tenancy.ErrUnsupportedHost):
		return 400
	default:
		return 500
	}
}

func (a *Application) ingressFailure(w http.ResponseWriter, r *http.Request, e metadata.Endpoint, err error, status int) {
	if err != nil {
		level := slog.LevelError
		if status < 500 {
			level = slog.LevelWarn
		}
		a.hostFailure(r.Context(), "HTTP ingress failed", err, level)
	}
	if strings.HasPrefix(e.Identity, "/.cratis/") {
		w.WriteHeader(status)
		return
	}
	id := correlation.FromContext(r.Context())
	if e.Method == "POST" {
		a.publish(w, r, status, commandIngressFailure(id, err, status))
		return
	}
	a.publish(w, r, status, queryIngressFailure(id, err, status))
}

func commandIngressFailure(id correlation.ID, err error, status int) any {
	switch status {
	case 401:
		return commands.Unauthorized(id, "")
	case 400:
		return commands.InvalidBody(id)
	default:
		return commands.FromError[any](id, err)
	}
}

func queryIngressFailure(id correlation.ID, err error, status int) queries.Result[any] {
	if status == 401 {
		return queries.Unauthorized[any](id, "")
	}
	if status == 400 {
		err = &ingressReadError{ReadError: &queries.ReadError{Malformed: true, Cause: err}}
	}
	return queries.FromError[any](id, err)
}

// ingressReadError classifies invalid tenant selection as caller validation.
// Reader syntax exceptions retain their existing C# exception envelope.
type ingressReadError struct{ *queries.ReadError }

func (e *ingressReadError) ValidationResults() []validation.Result {
	return []validation.Result{{Severity: validation.Error, Message: "The request tenant selection is malformed.", Reason: "malformedRequest"}}
}

func (a *Application) publish(w http.ResponseWriter, r *http.Request, status int, value any) {
	httpDiagnosticResult(r.Context(), value)
	body, status, ok := a.encodePublication(r.Context(), value, status)
	if !ok {
		w.WriteHeader(500)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(status)
	if r.Method == "HEAD" {
		return
	}
	if _, err := w.Write(body); err != nil && a.options.Logger != nil {
		a.options.Logger.DebugContext(r.Context(), "HTTP publication interrupted", "method", r.Method, "correlationId", correlation.FromContext(r.Context()))
	}
}

func (a *Application) encodePublication(ctx context.Context, value any, status int) ([]byte, int, bool) {
	body, err := encode(ctx, value)
	if err == nil && int64(len(body)) <= a.options.HTTP.MaxResponseBytes {
		return body, status, true
	}
	value, status = publicationFailure(value)
	body, err = encode(ctx, value)
	ok := err == nil && value != nil && int64(len(body)) <= a.options.HTTP.MaxResponseBytes
	return body, status, ok
}

func privateCache(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store, private")
	mergeVary(w.Header(), "Cookie")
}

func mergeVary(headers http.Header, name string) {
	tokens := strings.Join(headers.Values("Vary"), ",")
	for token := range strings.SplitSeq(tokens, ",") {
		trimmed := strings.TrimSpace(token)
		if strings.EqualFold(trimmed, name) || trimmed == "*" {
			return
		}
	}
	if tokens != "" {
		tokens += ", "
	}
	headers.Set("Vary", tokens+name)
}

// plainHTTPLocalhost is the explicit development-only exception to Secure
// cookies, based on the request Host. Forwarded HTTPS only tightens this policy;
// forwarded HTTP is never trusted to relax transport security.
func plainHTTPLocalhost(r *http.Request) bool {
	switch {
	case r.TLS != nil, r.URL.Scheme != "" && r.URL.Scheme != "http", forwardedHTTPS(r):
		return false
	}
	host := r.Host
	if name, _, err := net.SplitHostPort(host); err == nil {
		host = name
	}
	host = strings.Trim(host, "[]")
	return strings.EqualFold(host, "localhost") || net.ParseIP(host).IsLoopback()
}

// forwardedHTTPS is a tightening-only signal, not a proxy trust boundary.
func forwardedHTTPS(r *http.Request) bool {
	for _, header := range r.Header.Values("X-Forwarded-Proto") {
		if forwardedProtoHTTPS(header) {
			return true
		}
	}
	for _, header := range r.Header.Values("Forwarded") {
		for _, element := range strings.Split(header, ",") {
			if forwardedElementHTTPS(element) {
				return true
			}
		}
	}
	return false
}

func forwardedProtoHTTPS(header string) bool {
	for _, proto := range strings.Split(header, ",") {
		if strings.EqualFold(strings.TrimSpace(proto), "https") {
			return true
		}
	}
	return false
}

func forwardedElementHTTPS(element string) bool {
	for _, parameter := range strings.Split(element, ";") {
		key, value, ok := strings.Cut(parameter, "=")
		if !ok || !strings.EqualFold(strings.TrimSpace(key), "proto") {
			continue
		}
		if strings.EqualFold(strings.Trim(strings.TrimSpace(value), "\""), "https") {
			return true
		}
	}
	return false
}

func expireLegacyCookie(w http.ResponseWriter, r *http.Request) {
	if _, err := r.Cookie(".cratis-identity"); err == nil {
		http.SetCookie(w, &http.Cookie{Name: ".cratis-identity", Path: "/", Value: "", Expires: time.Now().Add(-24 * time.Hour), Secure: !plainHTTPLocalhost(r)})
	}
}

// hubSubscribeGate runs for an SSE hub subscribe before tenant selection and rehearsal admission.
// After the origin check it reads the body once through the shared reader, keeping its status, and
// hands the bytes to the control handler in the returned context. It reports whether the control is
// ambiguous (rejected 400) or names a caller-identity query the caller cannot be identified for.
func (a *Application) admitHubSubscribeIngress(w http.ResponseWriter, r *http.Request) (context.Context, bool) {
	ctx, malformed, refused := a.hubSubscribeGate(w, r, r.Context())
	if malformed {
		w.WriteHeader(http.StatusBadRequest)
		return ctx, true
	}
	if !refused {
		return ctx, false
	}
	// Resolve the tenant for ownership only, not as an admission gate. If it cannot
	// be resolved, no connection is owned and the unidentified caller still gets 403.
	tenant, err := a.resolveIngressTenant(ctx, r)
	if err != nil {
		w.WriteHeader(http.StatusForbidden)
		return ctx, true
	}
	a.handler.ServeHTTP(w, r.WithContext(tenancy.WithTenant(ctx, tenant)))
	return ctx, true
}

func (a *Application) hubSubscribeGate(w http.ResponseWriter, r *http.Request, ctx context.Context) (context.Context, bool, bool) {
	if !a.hubOriginAllowed(r) {
		return ctx, false, false // the control handler refuses it, before it reads anything
	}
	var read hubBody
	read.data, read.status, read.err = httptransport.ReadBody(w, r, a.options.HTTP.MaxBodyBytes)
	ctx = context.WithValue(ctx, hubBodyKey{}, read)
	if read.err != nil {
		return ctx, false, false // the control handler answers with the read status
	}
	routing, err := streaming.PeekSubscribeRouting(read.data)
	if err != nil {
		return ctx, true, false
	}
	registration, known := a.queries.Lookup(queries.FullyQualifiedQueryName(routing.QueryName))
	return ctx, false, known && registration.RequiresCallerIdentity() && !registration.CallerIdentityAvailable(ctx)
}
