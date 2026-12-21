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
		if method != "GET" && method != "QUERY" {
			return ErrInvalidOptions
		}
		if seen[method] {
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
	reader, ok := a.admitQueryReader(w, r, method, e.Path)
	if !ok {
		return
	}
	id := correlation.FromContext(r.Context())
	name := queries.FullyQualifiedQueryName(e.Identity)
	// Refuse an unidentified caller before any query string, body or argument is read, on every
	// direct transport (HTTP, wait-for-first, SSE and WebSocket share this path).
	registration, known := a.queries.Lookup(name)
	if known && !registration.CallerIdentityAvailable(r.Context()) {
		a.publish(w, r, http.StatusForbidden, queries.Unauthorized[any](id, "caller identity required"))
		return
	}
	values, ok := a.queryParameters(w, r, id, registration, known)
	if !ok {
		return
	}
	transport := a.selectDirectQueryTransport(r, name)
	a.removeQueryLocalizationHint(r, transport, values)
	input, ok := a.readQueryInput(w, r, method, id, values, registration, known)
	if !ok {
		return
	}
	request, err := readQueryRequest(r.Context(), reader.reader, input)
	if err != nil {
		a.publish(w, r, 400, queries.FromError[any](id, err))
		return
	}
	a.performQuery(w, r, name, request, transport)
}

func (a *Application) admitQueryReader(w http.ResponseWriter, r *http.Request, method, path string) (compiledReader, bool) {
	reader := a.readers[method]
	health := path == queryHealthPath && a.options.QueryHealth != nil
	if health {
		privateCache(w)
		if !healthAllowed(r.Context(), a.options.QueryHealth.Roles) {
			a.publish(w, r, http.StatusForbidden, healthDenied(r.Context()))
			return compiledReader{}, false
		}
		reader = healthQueryReader(method)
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
	return reader, true
}

func healthQueryReader(method string) compiledReader {
	// Framework health never activates application request readers.
	if method == "QUERY" {
		return compiledReader{reader: queries.BodyRequestReader{}}
	}
	return compiledReader{reader: queries.QueryStringRequestReader{}}
}

func (a *Application) queryParameters(w http.ResponseWriter, r *http.Request, id correlation.ID, registration queries.Registration, known bool) (url.Values, bool) {
	if len(r.URL.RawQuery) > a.options.HTTP.MaxQueryBytes {
		a.publish(w, r, 413, queries.FromError[any](id, &queries.ReadError{Malformed: true}))
		return nil, false
	}
	rawQuery := r.URL.RawQuery
	if known {
		rawQuery = registration.StripCallerIdentityRawQuery(rawQuery)
	}
	values, err := url.ParseQuery(rawQuery)
	if err != nil {
		a.publish(w, r, 400, queries.FromError[any](id, &queries.ReadError{Malformed: true, Cause: err}))
		return nil, false
	}
	return values, true
}

func (a *Application) removeQueryLocalizationHint(r *http.Request, transport directQueryTransport, values url.Values) {
	if a.localization == nil || transport == queryHTTP {
		return
	}
	if !localizationHandshakeRequested(r) {
		return
	}
	for key := range values {
		if strings.EqualFold(key, uiLanguageHint) {
			delete(values, key)
		}
	}
}

func (a *Application) readQueryInput(w http.ResponseWriter, r *http.Request, method string, id correlation.ID, values url.Values, registration queries.Registration, known bool) (queries.ReaderInput, bool) {
	input := queries.ReaderInput{Query: values}
	if method == "GET" {
		return input, true
	}
	body, status, err := httptransport.ReadBody(w, r, a.options.HTTP.MaxBodyBytes)
	if err != nil {
		a.publish(w, r, status, queries.FromError[any](id, &queries.ReadError{Malformed: true, Cause: err}))
		return queries.ReaderInput{}, false
	}
	if known {
		body = registration.StripCallerIdentityJSON(body, "arguments")
	}
	input.Body = body
	return input, true
}

func readQueryRequest(ctx context.Context, reader queries.RequestReader, input queries.ReaderInput) (queries.Request, error) {
	var request queries.Request
	err := boundary.Call(ctx, func(ctx context.Context) error {
		var err error
		request, err = reader.Read(ctx, input)
		return err
	})
	return request, err
}

func (a *Application) performQuery(w http.ResponseWriter, r *http.Request, name queries.FullyQualifiedQueryName, request queries.Request, transport directQueryTransport) {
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
