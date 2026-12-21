// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package arc_test

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	arc "github.com/cratis/arc.go"
	"github.com/cratis/arc.go/authentication"
	"github.com/cratis/arc.go/identity"
	"github.com/cratis/arc.go/metadata"
	"github.com/cratis/arc.go/observable"
	"github.com/cratis/arc.go/queries"
	"github.com/cratis/arc.go/rehearsals"
	"github.com/cratis/arc.go/tenancy"
)

type initialSSEOriginCase struct {
	name, authority, fetchSite string
	origins                    []string
	wildcard                   bool
	want                       int
}

func TestSSEInitialSubscriptionOriginPrecedesInputAndAuthentication(t *testing.T) {
	for _, tc := range []initialSSEOriginCase{
		{name: "same origin with default port", origins: []string{"http://APP.Example:80"}, want: 414},
		{name: "TLS with default port", authority: "https://app.example", origins: []string{"https://APP.EXAMPLE:443"}, want: 414},
		{name: "nondefault port", authority: "https://APP.example:8443", origins: []string{"https://app.example:08443"}, want: 414},
		{name: "IPv6", authority: "http://[::1]", origins: []string{"http://[0:0:0:0:0:0:0:1]:80"}, want: 414},
		{name: "allowed cross-site", origins: []string{"https://ALLOWED.example"}, fetchSite: "cross-site", want: 414},
		{name: "missing origin", want: 414},
		{name: "cross-site without origin", fetchSite: "CrOsS-SiTe", want: 403},
		{name: "cross-site first in a list without origin", fetchSite: "cross-site, x", want: 403},
		{name: "cross-site later in a list without origin", fetchSite: "x, CrOsS-SiTe ", want: 403},
		{name: "wildcard still checks fetch site", fetchSite: "cross-site", wildcard: true, want: 403},
		{name: "wildcard trusts opaque origin", origins: []string{"null"}, wildcard: true, want: 414},
		{name: "wildcard trusts other site", origins: []string{"https://other.example"}, wildcard: true, want: 414},
		{name: "legacy opaque allowlist not trusted", origins: []string{"null"}, want: 403},
		{name: "other site ignores forwarded host and scheme", origins: []string{"https://forwarded.example"}, want: 403},
		{name: "other port", origins: []string{"http://app.example:81"}, want: 403},
		{name: "other scheme", origins: []string{"https://app.example"}, want: 403},
		{name: "unsupported scheme", origins: []string{"ftp://app.example"}, want: 403},
		{name: "userinfo", origins: []string{"http://alice@app.example"}, want: 403},
		{name: "path", origins: []string{"http://app.example/"}, want: 403},
		{name: "query", origins: []string{"http://app.example?"}, want: 403},
		{name: "fragment", origins: []string{"http://app.example#"}, want: 403},
		{name: "invalid port", origins: []string{"http://app.example:65536"}, want: 403},
		{name: "duplicates", origins: []string{"http://app.example", "http://app.example"}, want: 403},
		{name: "wildcard rejects multiple fields", origins: []string{"http://app.example", "null"}, wildcard: true, want: 403},
		{name: "wildcard rejects coalesced values", origins: []string{"http://app.example,null"}, wildcard: true, want: 403},
		{name: "wildcard rejects origin lists", origins: []string{"http://app.example https://other.example"}, wildcard: true, want: 403},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assertInitialSSEOriginPrecedence(t, tc)
		})
	}
}

func initialSSETestApp(t *testing.T, options arc.Options) *arc.Application {
	t.Helper()
	b, err := arc.NewBuilder(options)
	if err != nil {
		t.Fatal(err)
	}
	a, err := buildStarted(t, b)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

type initialSSEInputCase struct {
	name, query, origin string
	disabled            bool
	want                int
}

func TestSSEInitialSubscriptionRejectsDisabledAndMalformedInput(t *testing.T) {
	encode := base64.RawURLEncoding.EncodeToString
	valid := encode([]byte(`{"queryId":"q","request":{"queryName":"Observe"}}`))
	for _, tc := range []initialSSEInputCase{
		{name: "off by default", query: "subscribe=" + valid, disabled: true, want: 400},
		{name: "origin also checked when disabled", query: "subscribe=" + valid, origin: "https://other.example", disabled: true, want: 403},
		{name: "bare parameter", query: "subscribe", want: 400},
		{name: "malformed escape", query: "subscribe=%xx", want: 400},
		{name: "origin before malformed escape", query: "%73ubscribe=%xx", origin: "https://other.example", want: 403},
		{name: "duplicate parameter", query: "subscribe=" + valid + "&subscribe=" + valid, want: 400},
		{name: "malformed base64url", query: "subscribe=//8=", want: 400},
		{name: "malformed JSON", query: "subscribe=" + encode([]byte(`{"queryId":`)), want: 400},
		{name: "malformed UTF-8", query: "subscribe=" + encode([]byte("{\"queryId\":\"\xff\",\"request\":{\"queryName\":\"Observe\"}}")), want: 400},
		{name: "missing query ID", query: "subscribe=" + encode([]byte(`{"request":{"queryName":"Observe"}}`)), want: 400},
		{name: "missing query name", query: "subscribe=" + encode([]byte(`{"queryId":"q","request":{}}`)), want: 400},
		{name: "malformed revision", query: "subscribe=" + encode([]byte(`{"queryId":"q","revision":"1","request":{"queryName":"Observe"}}`)), want: 400},
		{name: "duplicate JSON key", query: "subscribe=" + encode([]byte(`{"queryId":"q","queryID":"r","request":{"queryName":"Observe"}}`)), want: 400},
		{name: "oversize after percent unescaping", query: "subscribe=" + strings.Repeat("%21", 4097), want: 414},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := initialSSETestApp(t, arc.Options{Observable: arc.ObservableOptions{SingleRequestSubscribe: !tc.disabled}})
			r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, sseHub+"?"+tc.query, nil)
			if tc.origin != "" {
				r.Header.Set("Origin", tc.origin)
			}
			w := httptest.NewRecorder()
			a.ServeHTTP(w, r)
			if w.Code != tc.want || w.Body.Len() != 0 {
				t.Fatalf("status/body = %d/%q; want %d/empty", w.Code, w.Body.String(), tc.want)
			}
		})
	}
}

func TestSSEInitialSubscriptionAdvertisesCapabilityOnlyWhenEnabled(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		t.Run(map[bool]string{false: "default", true: "enabled"}[enabled], func(t *testing.T) {
			b, err := arc.NewBuilder(arc.Options{Observable: arc.ObservableOptions{SingleRequestSubscribe: enabled}})
			if err != nil {
				t.Fatal(err)
			}
			_, server := startSSEServer(t, b, false)
			response := openSSE(t, server, http.MethodGet, sseHub, "")
			frame := readSSEResult(t, bufio.NewReader(response.Body))
			flag, present := frame["supportsSingleRequestSubscribe"]
			switch {
			case frame["type"] != "Connected",
				present != enabled,
				enabled && flag != true:
				t.Fatal(frame)
			}
		})
	}
}

func TestSSEInitialSubscriptionUsesQueryAuthorization(t *testing.T) {
	b, err := arc.NewBuilder(arc.Options{Observable: arc.ObservableOptions{SingleRequestSubscribe: true}})
	if err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	if err := queries.RegisterObservable[builderModel](b, "Observe", queries.Function(func(context.Context, queries.NoArguments) (observable.Source[builderModel], error) {
		calls.Add(1)
		return nil, nil
	}), queries.WithAuthorization[queries.NoArguments](metadata.Authorization{})); err != nil {
		t.Fatal(err)
	}
	a, server := startSSEServer(t, b, false)
	response := openSSE(t, server, http.MethodGet, initialSSEPath(t, a), "")
	reader := bufio.NewReader(response.Body)
	assertInitialSSEConnected(t, response, reader)
	frame := readSSEResult(t, reader)
	switch {
	case frame["type"] != "Unauthorized",
		frame["queryId"] != "q",
		frame["revision"] != float64(2),
		frame["payload"] != nil,
		calls.Load() != 0:
		t.Fatal(frame, calls.Load())
	}
}

func TestSSEInitialSubscriptionRefusesMissingCallerIdentityBeforeArgumentsAndTenantSelection(t *testing.T) {
	for _, tc := range []struct {
		name    string
		headers http.Header
	}{
		{name: "anonymous"},
		{name: "missing subject claim", headers: callerHeaders("\x00", "ada", "")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var tenantCalls atomic.Int32
			h := newCallerHarnessWith(t, arc.Options{
				Observable: arc.ObservableOptions{SingleRequestSubscribe: true},
				TenantResolver: tenancy.ResolverFunc(func(context.Context, *http.Request) (tenancy.ID, error) {
					tenantCalls.Add(1)
					return tenancy.ParseID(invalidTenant)
				}),
			})
			path := initialCallerIdentityPath(t, h, map[string]any{"search": false})
			status, body := h.do(t, http.MethodGet, path, "", tc.headers)
			if status != http.StatusForbidden || body != "" || tenantCalls.Load() != 0 || h.calls.Load() != 0 {
				t.Fatal(status, body, tenantCalls.Load(), h.calls.Load())
			}
		})
	}
}

func TestSSEInitialSubscriptionUsesCallerClaimsAndIgnoresSpoofedArguments(t *testing.T) {
	h := newCallerHarnessWith(t, arc.Options{Observable: arc.ObservableOptions{SingleRequestSubscribe: true}})
	path := initialCallerIdentityPath(t, h, map[string]any{"Owner": false, "WHO_NAME": []string{"spoof"}, "search": "keep"})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, h.server.URL+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	r.Header = callerHeaders("u1", "ada", "")
	response, err := h.server.Client().Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	reader := bufio.NewReader(response.Body)
	assertInitialSSEConnected(t, response, reader)
	frame := readSSEResult(t, reader)
	if frame["type"] != "QueryResult" || frame["queryId"] != "q" || frame["revision"] != float64(2) || dataName(t, toJSON(t, frame["payload"])) != "u1|ada" {
		t.Fatal(frame)
	}
	seen := h.seen.Load()
	if seen == nil || seen.arguments.Search != "keep" || len(seen.names) != 1 || seen.names[0] != "search" {
		t.Fatal(seen)
	}
}

func initialCallerIdentityPath(t *testing.T, h *callerHarness, arguments map[string]any) string {
	t.Helper()
	request := map[string]any{"queryName": h.identity("Watch"), "transferMode": "full", "arguments": arguments}
	body := toJSON(t, map[string]any{"queryId": "q", "revision": 2, "request": request})
	return sseHub + "?subscribe=" + base64.RawURLEncoding.EncodeToString([]byte(body))
}

func TestSSEInitialSubscriptionIgnoresPayloadConnectionID(t *testing.T) {
	b, err := arc.NewBuilder(arc.Options{Observable: arc.ObservableOptions{SingleRequestSubscribe: true}})
	if err != nil {
		t.Fatal(err)
	}
	state, err := observable.NewState(builderModel{Name: "first"}, observable.SubjectOptions[builderModel]{})
	if err != nil {
		t.Fatal(err)
	}
	registerHubState(t, b, state, nil)
	a, server := startSSEServer(t, b, false)
	other := openTestHub(t, server, nil)
	body, err := json.Marshal(map[string]any{"connectionId": other.id, "queryId": "q", "request": hubQueryRequest(a)})
	if err != nil {
		t.Fatal(err)
	}
	path := sseHub + "?subscribe=" + base64.RawURLEncoding.EncodeToString(body)
	response := openSSE(t, server, http.MethodGet, path, "")
	reader := bufio.NewReader(response.Body)
	id := assertInitialSSEConnected(t, response, reader)
	if id == other.id {
		t.Fatal("initial subscription reused the supplied connection ID")
	}
	if frame := readSSEResult(t, reader); frame["type"] != "QueryResult" || frame["queryId"] != "q" {
		t.Fatal(frame)
	}
}

func initialSSEPath(t *testing.T, a *arc.Application) string {
	t.Helper()
	body, err := json.Marshal(map[string]any{"queryId": "q", "revision": 2, "request": hubQueryRequest(a)})
	if err != nil {
		t.Fatal(err)
	}
	// Exercise the inclusive 4096-byte limit and percent-escaped padding.
	body = append(body, strings.Repeat(" ", 3071-len(body))...)
	return sseHub + "?subscribe=" + url.QueryEscape(base64.URLEncoding.EncodeToString(body))
}

func assertInitialSSEConnected(t *testing.T, response *http.Response, reader *bufio.Reader) string {
	t.Helper()
	if response.StatusCode != http.StatusOK {
		t.Fatal(response.StatusCode)
	}
	frame := readSSEResult(t, reader)
	id, ok := frame["payload"].(string)
	switch {
	case frame["type"] != "Connected",
		frame["supportsSingleRequestSubscribe"] != true,
		!ok,
		id == "":
		t.Fatal(frame)
	}
	return id
}

type initialSSEReplicaCase struct {
	name string
	done <-chan struct{}
}

func TestSSEInitialSubscriptionWorksAcrossReplicasAndJoinsOnCancellation(t *testing.T) {
	first, firstDone := initialSSEReplica(t, "first")
	second, secondDone := initialSSEReplica(t, "second")
	var count atomic.Uint32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != sseHub {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		[]*arc.Application{first, second}[(count.Add(1)-1)%2].ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	for _, replica := range []initialSSEReplicaCase{{"first", firstDone}, {"second", secondDone}} {
		t.Run(replica.name, func(t *testing.T) {
			exerciseInitialSSEReplica(t, first, server, replica)
		})
	}
}

func TestSSEInitialSubscriptionJoinsAfterWriteFailure(t *testing.T) {
	a, producerDone := initialSSEReplica(t, "write failure")
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	r := httptest.NewRequestWithContext(ctx, http.MethodGet, initialSSEPath(t, a), nil)
	setInitialSSEHeaders(r)
	w := &initialSSEFailingWriter{ResponseRecorder: httptest.NewRecorder()}
	a.ServeHTTP(w, r)
	assertInitialSSEConnected(t, w.Result(), bufio.NewReader(w.Body))
	if w.writes != 2 || ctx.Err() != nil {
		t.Fatal("stream did not stop promptly after a failed result write", w.writes, ctx.Err())
	}
	select {
	case <-producerDone:
	default:
		t.Fatal("handler returned without joining the source")
	}
}

type initialSSEFailingWriter struct {
	*httptest.ResponseRecorder
	writes int
}

func (*initialSSEFailingWriter) SetWriteDeadline(time.Time) error { return nil }

func (w *initialSSEFailingWriter) Write(body []byte) (int, error) {
	w.writes++
	if w.writes > 1 {
		return 0, io.ErrClosedPipe
	}
	return w.ResponseRecorder.Write(body)
}

func setInitialSSEHeaders(r *http.Request) {
	r.Header.Set("Test-User", "ada")
	r.Header.Set("Test-Tenant", "tenantA")
	r.Header.Set(rehearsals.Header, "Staging")
}

func initialSSEReplica(t *testing.T, name string) (*arc.Application, <-chan struct{}) {
	t.Helper()
	done := make(chan struct{})
	b, err := arc.NewBuilder(arc.Options{
		Environment: "Development",
		Observable:  arc.ObservableOptions{SingleRequestSubscribe: true},
		Authentication: []authentication.Handler{authentication.HandlerFunc(func(_ context.Context, r *http.Request) (authentication.Result, error) {
			return authentication.Authenticated(identity.NewPrincipal(identity.PrincipalData{ID: r.Header.Get("Test-User"), AuthenticationType: "test"}))
		})},
		TenantResolver: tenancy.ResolverFunc(func(_ context.Context, r *http.Request) (tenancy.ID, error) {
			return tenancy.ParseID(r.Header.Get("Test-Tenant"))
		}),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := b.WithRehearsal(rehearsals.Definition{Name: "Staging"}); err != nil {
		t.Fatal(err)
	}
	registerInitialSSEReplicaQuery(t, b, name, done)
	a, err := buildStarted(t, b)
	if err != nil {
		t.Fatal(err)
	}
	return a, done
}

func assertInitialSSEOriginPrecedence(t *testing.T, tc initialSSEOriginCase) {
	t.Helper()
	var authCalls atomic.Int32
	origins := []string{"https://allowed.example:443", "null"}
	if tc.wildcard {
		origins = append(origins, "  * ")
	}
	a := initialSSETestApp(t, arc.Options{
		Observable: arc.ObservableOptions{SingleRequestSubscribe: true, AllowedOrigins: origins},
		Authentication: []authentication.Handler{authentication.HandlerFunc(func(context.Context, *http.Request) (authentication.Result, error) {
			authCalls.Add(1)
			return authentication.Anonymous(), nil
		})},
	})
	r := initialSSEOriginRequest(t.Context(), tc)
	w := httptest.NewRecorder()
	a.ServeHTTP(w, r)
	switch {
	case w.Code != tc.want,
		w.Body.Len() != 0,
		authCalls.Load() != 0:
		t.Fatalf("status/body/authentication calls = %d/%q/%d; want %d/empty/0", w.Code, w.Body.String(), authCalls.Load(), tc.want)
	}
}

func initialSSEOriginRequest(ctx context.Context, tc initialSSEOriginCase) *http.Request {
	authority := tc.authority
	if authority == "" {
		authority = "http://app.example"
	}
	r := httptest.NewRequestWithContext(ctx, http.MethodGet, authority+sseHub+"?subscribe="+strings.Repeat("!", 4097), nil)
	for _, origin := range tc.origins {
		r.Header.Add("Origin", origin)
	}
	r.Header.Set("Sec-Fetch-Site", tc.fetchSite)
	r.Header.Set("X-Forwarded-Host", "forwarded.example")
	r.Header.Set("X-Forwarded-Proto", "https")
	r.Header.Set("Forwarded", "host=forwarded.example;proto=https")
	return r
}

func exerciseInitialSSEReplica(t *testing.T, first *arc.Application, server *httptest.Server, replica initialSSEReplicaCase) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	response := openInitialSSEReplica(t, ctx, first, server)
	reader := bufio.NewReader(response.Body)
	assertInitialSSEConnected(t, response, reader)
	assertInitialSSEReplicaResult(t, reader, replica.name)
	cancel()
	select {
	case <-replica.done:
	case <-time.After(5 * time.Second):
		t.Fatal("subscription source did not exit after request cancellation")
	}
}

func assertInitialSSEReplicaResult(t *testing.T, reader *bufio.Reader, name string) {
	t.Helper()
	frame := readSSEResult(t, reader)
	switch {
	case frame["type"] != "QueryResult",
		frame["queryId"] != "q",
		frame["revision"] != float64(2),
		frame["payload"].(map[string]any)["data"].(map[string]any)["name"] != name+"/ada/tenantA/Staging":
		t.Fatal(frame)
	}
}

func openInitialSSEReplica(t *testing.T, ctx context.Context, first *arc.Application, server *httptest.Server) *http.Response {
	t.Helper()
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+initialSSEPath(t, first), nil)
	if err != nil {
		t.Fatal(err)
	}
	r.Header.Set("Origin", server.URL)
	setInitialSSEHeaders(r)
	response, err := server.Client().Do(r)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := response.Body.Close(); err != nil {
			t.Error(err)
		}
	})
	return response
}

func registerInitialSSEReplicaQuery(t *testing.T, b *arc.Builder, name string, done chan struct{}) {
	t.Helper()
	if err := queries.RegisterObservable[builderModel](b, "Observe", queries.Function(func(ctx context.Context, _ queries.NoArguments) (observable.Source[builderModel], error) {
		principal, _ := identity.PrincipalFrom(ctx)
		tenant, _ := tenancy.TenantFrom(ctx)
		rehearsal := rehearsals.FromContext(ctx)
		value := strings.Join([]string{name, principal.ID(), tenant.String(), string(rehearsal.Name())}, "/")
		return observable.FromProducer(func(ctx context.Context, emit func(builderModel) error) error {
			defer close(done)
			if err := emit(builderModel{Name: value}); err != nil {
				return err
			}
			<-ctx.Done()
			return ctx.Err()
		}), nil
	}), queries.WithAuthorization[queries.NoArguments](metadata.Authorization{})); err != nil {
		t.Fatal(err)
	}
}
