// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package arc

import (
	"context"
	"net/http"
	"net/url"
	"strings"

	"github.com/cratis/arc.go/correlation"
	"github.com/cratis/arc.go/internal/httptransport"
	boundary "github.com/cratis/arc.go/internal/pipeline"
	"github.com/cratis/arc.go/internal/websockettransport"
	"github.com/cratis/arc.go/metadata"
	"github.com/cratis/arc.go/queries"
)

type compiledReader struct {
	reader queries.RequestReader
	cache  string
}

func (a *Application) compileReaders() error {
	a.readers = map[string]compiledReader{"GET": {reader: queries.QueryStringRequestReader{}}, "QUERY": {reader: queries.BodyRequestReader{}, cache: "no-store"}}
	seen := map[string]bool{}
	for _, reader := range a.options.HTTP.QueryReaders {
		if nilValue(reader) {
			return ErrInvalidOptions
		}
		var method, cache string
		if err := boundary.Call(context.Background(), func(context.Context) error {
			method = reader.Method()
			cache = reader.ResponseCacheControl()
			return nil
		}); err != nil {
			return err
		}
		if method != "GET" && method != "QUERY" || seen[method] {
			return ErrInvalidOptions
		}
		seen[method] = true
		a.readers[method] = compiledReader{reader, cache}
	}
	return nil
}
func (a *Application) queryEndpoint(w http.ResponseWriter, r *http.Request, e metadata.Endpoint) {
	method := r.Method
	if method == "HEAD" {
		method = "GET"
	}
	reader := a.readers[method]
	health := e.Path == queryHealthPath && a.options.QueryHealth != nil
	if health {
		privateCache(w)
		if !healthAllowed(r.Context(), a.options.QueryHealth.Roles) {
			a.publish(w, r, http.StatusForbidden, healthDenied(r.Context()))
			return
		}
		// Framework health never activates application request readers.
		reader = compiledReader{reader: queries.QueryStringRequestReader{}}
		if method == "QUERY" {
			reader = compiledReader{reader: queries.BodyRequestReader{}}
		}
	}
	if cache := reader.cache; cache != "" {
		w.Header().Set("Cache-Control", cache)
	}
	if method == "QUERY" {
		w.Header().Set("Cache-Control", "no-store")
	}
	if health {
		privateCache(w)
	}
	id := correlation.FromContext(r.Context())
	// Refuse an unidentified caller before any query string, body or argument is read, on every
	// direct transport (HTTP, wait-for-first, SSE and WebSocket share this path).
	registration, known := a.queries.Lookup(queries.FullyQualifiedQueryName(e.Identity))
	if known && !registration.CallerIdentityAvailable(r.Context()) {
		a.publish(w, r, http.StatusForbidden, queries.Unauthorized[any](id, "caller identity required"))
		return
	}
	var input queries.ReaderInput
	if len(r.URL.RawQuery) > a.options.HTTP.MaxQueryBytes {
		a.publish(w, r, 413, queries.FromError[any](id, &queries.ReadError{Malformed: true}))
		return
	}
	values, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		a.publish(w, r, 400, queries.FromError[any](id, &queries.ReadError{Malformed: true, Cause: err}))
		return
	}
	name := queries.FullyQualifiedQueryName(e.Identity)
	transport := a.selectDirectQueryTransport(r, name)
	if a.localization != nil && transport != queryHTTP && localizationHandshakeRequested(r) {
		for key := range values {
			if strings.EqualFold(key, uiLanguageHint) {
				delete(values, key)
			}
		}
	}
	// Spoofed caller-identity keys, in either spelling and any case, are dropped before any reader
	// validates them, so they can neither reach the query nor fail the request.
	if known {
		registration.StripCallerIdentityQuery(values)
	}
	input.Query = values
	if method != "GET" {
		body, status, err := httptransport.ReadBody(w, r, a.options.HTTP.MaxBodyBytes)
		if err != nil {
			a.publish(w, r, status, queries.FromError[any](id, &queries.ReadError{Malformed: true, Cause: err}))
			return
		}
		if known {
			body = registration.StripCallerIdentityJSON(body, "arguments")
		}
		input.Body = body
	}
	var request queries.Request
	err = boundary.Call(r.Context(), func(ctx context.Context) error {
		var err error
		request, err = reader.reader.Read(ctx, input)
		return err
	})
	if err != nil {
		a.publish(w, r, 400, queries.FromError[any](id, err))
		return
	}
	ctx := httpPipelineContext(r.Context())
	switch transport {
	case queryWebSocket:
		a.directWebSocket(w, r.WithContext(ctx), name, request)
		return
	case querySSE:
		a.directSSE(w, r.WithContext(ctx), name, request)
		return
	}
	if r.Method == "HEAD" {
		ctx = boundary.WithObservationProbe(ctx)
	}
	result, err := a.queries.Perform(ctx, name, request)
	if err == queries.ErrEnumerableRequiresStreaming {
		a.publish(w, r, http.StatusBadRequest, struct {
			Message string `json:"message"`
		}{Message: err.Error()})
		return
	}
	status := result.StatusCode()
	if _, timeout := err.(*queries.WaitTimeoutError); timeout {
		status = http.StatusRequestTimeout
	}
	a.publish(w, r, status, result)
}

type directQueryTransport uint8

const (
	queryHTTP directQueryTransport = iota
	queryWebSocket
	querySSE
)

func (a *Application) selectDirectQueryTransport(r *http.Request, name queries.FullyQualifiedQueryName) directQueryTransport {
	if r.Method == http.MethodHead {
		return queryHTTP
	}
	registration, known := a.queries.Lookup(name)
	if !known || !registration.Descriptor().Observable {
		return queryHTTP
	}
	if websockettransport.IsUpgrade(r) {
		return queryWebSocket
	}
	if acceptsSSE(r) {
		return querySSE
	}
	return queryHTTP
}

func acceptsSSE(r *http.Request) bool {
	for _, value := range headerValues(r.Header, "Accept") {
		if strings.Contains(strings.ToLower(value), "text/event-stream") {
			return true
		}
	}
	return false
}
