// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package arc_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	arc "github.com/cratis/arc.go"
	"github.com/cratis/arc.go/authentication"
	"github.com/cratis/arc.go/identity"
	"github.com/cratis/arc.go/metadata"
	"github.com/cratis/arc.go/observable"
	"github.com/cratis/arc.go/queries"
)

type callerArguments struct {
	Search string `json:"search"`
	Owner  string `json:"owner" query:"callerIdentity=id"`
	Who    string `json:"who_name" query:"callerIdentity=userName"`
}

// callerHarness hosts a unary and an observable query that report what they were invoked with.
type callerHarness struct {
	server *httptest.Server
	app    *arc.Application
	calls  atomic.Int32
	seen   atomic.Pointer[callerSeen]
}

type callerSeen struct {
	arguments callerArguments
	names     []string
}

// callerAuthentication builds the principal from test headers. X-Auth marks it authenticated;
// X-Sub and X-Preferred become the sub and preferred_username claims; X-Name is the principal name.
func callerAuthentication() authentication.Handler {
	return authentication.HandlerFunc(func(_ context.Context, r *http.Request) (authentication.Result, error) {
		if r.Header.Get("X-Auth") == "" {
			return authentication.Anonymous(), nil
		}
		var claims []identity.Claim
		if _, ok := r.Header["X-Sub"]; ok {
			claims = append(claims, identity.Claim{Type: "sub", Value: r.Header.Get("X-Sub")})
		}
		if _, ok := r.Header["X-Preferred"]; ok {
			claims = append(claims, identity.Claim{Type: "preferred_username", Value: r.Header.Get("X-Preferred")})
		}
		return authentication.Authenticated(identity.NewPrincipal(identity.PrincipalData{ID: "principal-id-not-sub", Name: r.Header.Get("X-Name"), AuthenticationType: "test", Claims: claims}))
	})
}

func newCallerHarness(t *testing.T) *callerHarness {
	t.Helper()
	return newCallerHarnessWith(t, arc.Options{})
}

func newCallerHarnessWith(t *testing.T, options arc.Options) *callerHarness {
	t.Helper()
	h := &callerHarness{}
	options.Authentication = []authentication.Handler{callerAuthentication()}
	b, err := arc.NewBuilder(options)
	if err != nil {
		t.Fatal(err)
	}
	record := func(inv *queries.Invocation, a callerArguments) {
		h.calls.Add(1)
		var names []string
		for name := range inv.QueryContext().Arguments().Entries() {
			names = append(names, name)
		}
		h.seen.Store(&callerSeen{arguments: a, names: names})
	}
	anonymous := queries.WithAuthorization[callerArguments](metadata.Authorization{AllowAnonymous: true})
	if err := queries.Register[builderModel](b, "Mine", queries.Invoke(func(_ context.Context, inv *queries.Invocation, a callerArguments) (builderModel, error) {
		record(inv, a)
		return builderModel{Name: a.Owner + "|" + a.Who}, nil
	}), queries.WithPath[callerArguments]("/mine"), anonymous); err != nil {
		t.Fatal(err)
	}
	if err := queries.RegisterObservable[builderModel](b, "Watch", queries.Invoke(func(_ context.Context, inv *queries.Invocation, a callerArguments) (observable.Source[builderModel], error) {
		record(inv, a)
		return observable.NewState(builderModel{Name: a.Owner + "|" + a.Who}, observable.SubjectOptions[builderModel]{})
	}), queries.WithPath[callerArguments]("/watch"), anonymous); err != nil {
		t.Fatal(err)
	}
	h.app, h.server = startSSEServer(t, b, false)
	return h
}

func (h *callerHarness) identity(name string) string {
	for _, q := range h.app.Catalog().Queries {
		if q.Name == name {
			return q.Identity()
		}
	}
	panic("unknown query " + name)
}

func (h *callerHarness) do(t *testing.T, method, path, body string, headers http.Header) (int, string) {
	t.Helper()
	r, err := http.NewRequestWithContext(t.Context(), method, h.server.URL+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	for name, values := range headers {
		r.Header[name] = values
	}
	response, err := h.server.Client().Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	data, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	return response.StatusCode, string(data)
}

func callerHeaders(sub, preferred, name string) http.Header {
	h := http.Header{"X-Auth": {"1"}}
	if sub != "\x00" {
		h["X-Sub"] = []string{sub}
	}
	if preferred != "\x00" {
		h["X-Preferred"] = []string{preferred}
	}
	h["X-Name"] = []string{name}
	return h
}

func dataName(t *testing.T, body string) string {
	t.Helper()
	var result struct {
		Data struct {
			Name string `json:"name"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(body), &result); err != nil {
		t.Fatal(err, body)
	}
	return result.Data.Name
}

func TestCallerIdentityIsFilledFromTrimmedSubAndPreferredUsernameWithNameFallback(t *testing.T) {
	for _, tc := range []struct {
		name    string
		headers http.Header
		want    string
	}{
		{"preferred username wins over the name", callerHeaders(" u1 ", " ada ", "Ada L"), "u1|ada"},
		{"falls back to principal name", callerHeaders("u1", "\x00", "Ada L"), "u1|Ada L"},
		{"blank preferred username falls back", callerHeaders("u1", "   ", " Ada L "), "u1|Ada L"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newCallerHarness(t)
			status, body := h.do(t, "GET", "/mine", "", tc.headers)
			if status != 200 || dataName(t, body) != tc.want {
				t.Fatal(status, body)
			}
		})
	}
}

func TestCallerIdentityIgnoresSpoofedValuesCaseInsensitivelyOnEveryReader(t *testing.T) {
	for _, tc := range []struct{ name, method, path, body string }{
		{"get", "GET", "/mine?OWNER=evil&Who=evil&search=x", ""},
		{"query", "QUERY", "/mine", `{"arguments":{"Owner":"evil","WHO":"evil","search":"x"}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newCallerHarness(t)
			status, body := h.do(t, tc.method, tc.path, tc.body, callerHeaders("u1", "ada", "n"))
			seen := h.seen.Load()
			if status != 200 || dataName(t, body) != "u1|ada" || seen == nil || len(seen.names) != 1 || seen.names[0] != "search" {
				t.Fatal(status, body, seen)
			}
		})
	}
}

func TestCallerIdentityQueryStringDiscardsValuesBeforeParsing(t *testing.T) {
	h := newCallerHarnessWith(t, arc.Options{HTTP: arc.HTTPOptions{MaxQueryBytes: 64}})
	headers := callerHeaders("u1", "ada", "n")
	for _, tc := range []struct {
		name, query string
		status      int
	}{
		{"wire name with malformed value", "owner=bad;value&search=x", http.StatusOK},
		{"encoded declared name with malformed value", "%57HO=%ZZ&search=x", http.StatusOK},
		{"ordinary value remains subject to parsing", "owner=bad;value&search=bad;value", http.StatusBadRequest},
		{"raw size limit includes discarded keys", "owner=" + strings.Repeat("x", 64), http.StatusRequestEntityTooLarge},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status, body := h.do(t, http.MethodGet, "/mine?"+tc.query, "", headers)
			if status != tc.status {
				t.Fatalf("status = %d, want %d: %s", status, tc.status, body)
			}
			if status == http.StatusOK {
				seen := h.seen.Load()
				if got := dataName(t, body); got != "u1|ada" || seen == nil || seen.arguments.Search != "x" {
					t.Fatalf("data name = %q, invocation = %+v", got, seen)
				}
			}
		})
	}
}

func TestCallerIdentityDoesNotInterfereWithQueryStringLocalization(t *testing.T) {
	h := newCallerHarnessWith(t, arc.Options{
		HTTP: arc.HTTPOptions{MaxQueryBytes: 64},
		Localization: &arc.LocalizationOptions{
			Languages: []string{"en", "fr-FR"}, Default: "en", Providers: []arc.LocalizationProvider{arc.QueryString},
		},
	})
	for _, tc := range []struct {
		name, query, language string
		status                int
	}{
		{"malformed discarded value", "owner=%ZZ&ui-culture=fr-FR", "fr-FR", http.StatusOK},
		{"discarded value still counts toward the byte limit", "owner=" + strings.Repeat("x", 64) + "&ui-culture=fr-FR", "en", http.StatusRequestEntityTooLarge},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, "/mine?"+tc.query, nil)
			r.Header = callerHeaders("u1", "ada", "n")
			w := httptest.NewRecorder()
			h.app.ServeHTTP(w, r)
			if w.Code != tc.status || w.Header().Get("Content-Language") != tc.language {
				t.Fatalf("status = %d, Content-Language = %q; want %d, %q", w.Code, w.Header().Get("Content-Language"), tc.status, tc.language)
			}
		})
	}
}

func TestCallerIdentityRefusesWith403BeforeAnyInputIsReadAndNeverInvokesTheQuery(t *testing.T) {
	malformed := "/mine?page=not-a-number&pageSize=-1&sortDirection=sideways&waitForFirstResult=maybe&%zz"
	for _, tc := range []struct {
		name    string
		method  string
		path    string
		body    string
		headers http.Header
	}{
		{"anonymous with malformed query string", "GET", malformed, "", nil},
		{"anonymous with malformed body", "QUERY", "/mine", `{"paging":{"page":"no"}`, nil},
		{"authenticated without sub", "GET", "/mine?page=x", "", callerHeaders("\x00", "ada", "n")},
		{"principal ID is not the subject", "GET", "/mine", "", callerHeaders("\x00", "\x00", "n")},
		{"whitespace-only subject", "GET", "/mine", "", callerHeaders("  \t ", "ada", "n")},
		{"no preferred username and blank name", "GET", "/mine", "", callerHeaders("u1", "\x00", "  ")},
		{"unauthenticated principal never identifies", "GET", "/mine", "", http.Header{"X-Sub": {"u1"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newCallerHarness(t)
			status, body := h.do(t, tc.method, tc.path, tc.body, tc.headers)
			if status != 403 || h.calls.Load() != 0 || !strings.Contains(body, `"isAuthorized":false`) {
				t.Fatal(status, body, h.calls.Load())
			}
		})
	}
}

func TestCallerIdentityRefusesBeforeWaitForFirstResultAndAcrossObservableTransports(t *testing.T) {
	malformed := "?page=x&waitForFirstResult=maybe"
	t.Run("wait-for-first over HTTP", func(t *testing.T) {
		h := newCallerHarness(t)
		status, _ := h.do(t, "GET", "/watch"+malformed, "", nil)
		if status != 403 || h.calls.Load() != 0 {
			t.Fatal(status, h.calls.Load())
		}
		status, body := h.do(t, "GET", "/watch?waitForFirstResult=true&owner=evil", "", callerHeaders("u1", "ada", "n"))
		if status != 200 || dataName(t, body) != "u1|ada" {
			t.Fatal(status, body)
		}
	})
	t.Run("direct SSE", func(t *testing.T) {
		h := newCallerHarness(t)
		status, _ := h.sse(t, "/watch"+malformed, nil)
		if status != 403 || h.calls.Load() != 0 {
			t.Fatal(status, h.calls.Load())
		}
		status, frame := h.sse(t, "/watch?OWNER=evil", callerHeaders("u1", "ada", "n"))
		if status != 200 || !strings.Contains(frame, `"name":"u1|ada"`) {
			t.Fatal(status, frame)
		}
	})
	t.Run("direct WebSocket", func(t *testing.T) {
		h := newCallerHarness(t)
		_, response := openWireWS(t, h.server, "/watch"+malformed, nil)
		_ = response.Body.Close()
		if response.StatusCode != 403 || h.calls.Load() != 0 {
			t.Fatal(response.StatusCode, h.calls.Load())
		}
		client, response := openWireWS(t, h.server, "/watch?OWNER=evil", callerHeaders("u1", "ada", "n"))
		if response.StatusCode != 101 {
			t.Fatal(response.StatusCode)
		}
		if message := client.message(t); message["type"] != "Data" || !strings.Contains(toJSON(t, message), `"name":"u1|ada"`) {
			t.Fatal(message)
		}
	})
}

func (h *callerHarness) sse(t *testing.T, path string, headers http.Header) (int, string) {
	t.Helper()
	r, err := http.NewRequestWithContext(t.Context(), "GET", h.server.URL+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	for name, values := range headers {
		r.Header[name] = values
	}
	r.Header.Set("Accept", "text/event-stream")
	response, err := h.server.Client().Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != 200 {
		return response.StatusCode, ""
	}
	frame, err := bufio.NewReader(response.Body).ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	return response.StatusCode, frame
}

func toJSON(t *testing.T, v any) string {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestCallerIdentityOnTheSSEHubRefusesBeforeArgumentsAreParsedAndFillsFromThePrincipal(t *testing.T) {
	h := newCallerHarness(t)
	anonymous := openTestHub(t, h.server, nil)
	// Invalid paging is malformed input; an anonymous caller still gets the refusal, not a validation failure.
	request := map[string]any{"queryName": h.identity("Watch"), "transferMode": "full", "page": -5, "pageSize": -1, "arguments": map[string]any{"owner": "a"}}
	anonymous.control(t, "/subscribe", hubTestControl{queryID: "q1", revision: 1, request: request, status: 403})
	if message := readSSEResult(t, anonymous.reader); message["type"] != "Unauthorized" || message["queryId"] != "q1" || message["payload"] != nil || h.calls.Load() != 0 {
		t.Fatal(message, h.calls.Load())
	}
	headers := callerHeaders("u1", "ada", "n")
	identified := openTestHub(t, h.server, headers)
	identified.control(t, "/subscribe", hubTestControl{queryID: "q2", revision: 1, request: map[string]any{"queryName": h.identity("Watch"), "transferMode": "full", "arguments": map[string]any{"Owner": "evil"}}, headers: headers, status: 200})
	message := readSSEResult(t, identified.reader)
	if message["type"] != "QueryResult" || !strings.Contains(toJSON(t, message), `"name":"u1|ada"`) {
		t.Fatal(message)
	}
}

func TestCallerIdentityOnTheWebSocketHubRefusesBeforeArgumentsAreParsedAndFillsFromThePrincipal(t *testing.T) {
	h := newCallerHarness(t)
	client, response := openWireWS(t, h.server, wsHub, nil)
	if response.StatusCode != 101 {
		t.Fatal(response.StatusCode)
	}
	client.message(t)
	client.send(t, map[string]any{"type": "Subscribe", "queryId": "q1", "payload": map[string]any{"queryName": h.identity("Watch"), "transferMode": "full", "page": -5, "pageSize": -1, "arguments": map[string]any{"owner": "a"}}})
	if message := client.message(t); message["type"] != "Unauthorized" || message["queryId"] != "q1" || message["payload"] != nil || h.calls.Load() != 0 {
		t.Fatal(message, h.calls.Load())
	}
	headers := callerHeaders("u1", "ada", "n")
	client, response = openWireWS(t, h.server, wsHub, headers)
	if response.StatusCode != 101 {
		t.Fatal(response.StatusCode)
	}
	client.message(t)
	client.send(t, map[string]any{"type": "Subscribe", "queryId": "q2", "payload": map[string]any{"queryName": h.identity("Watch"), "transferMode": "full", "arguments": map[string]any{"Owner": "evil"}}})
	if message := client.message(t); message["type"] != "QueryResult" || !strings.Contains(toJSON(t, message), `"name":"u1|ada"`) {
		t.Fatal(message)
	}
}

func TestCallerIdentityParametersNeverReachTheWireCatalogOrParameters(t *testing.T) {
	h := newCallerHarness(t)
	status, body := h.do(t, "GET", "/.cratis/queries", "", callerHeaders("u1", "ada", "n"))
	if status != 200 {
		t.Fatal(status, body)
	}
	for _, hidden := range []string{`"owner"`, `"who"`, `"Owner"`, `"Who"`} {
		if strings.Contains(body, hidden) {
			t.Fatal("catalog exposes", hidden, body)
		}
	}
	if !strings.Contains(body, `"search"`) {
		t.Fatal("catalog lost the ordinary parameter", body)
	}
	for _, q := range h.app.Catalog().Queries {
		registration, ok := h.app.Queries().Lookup(queries.FullyQualifiedQueryName(q.Identity()))
		if !ok || len(registration.Parameters()) != 1 || registration.Parameters()[0].Name != "search" {
			t.Fatal(q.Name, registration.Parameters())
		}
	}
}

func TestCallerIdentityRegistrationReportsTheTenantQueryKeyTheHostReads(t *testing.T) {
	type tenantArguments struct {
		Tenant string `json:"tenantKey" query:"callerIdentity=id"`
	}
	b, err := arc.NewBuilder(arc.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if err := queries.Register[builderModel](b, "Q", queries.Function(func(context.Context, tenantArguments) (builderModel, error) { return builderModel{}, nil })); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Build(); err != nil {
		t.Fatal("a non-colliding name must build:", err)
	}
	var failure *queries.CallerIdentityError
	options := arc.Options{}
	options.Tenancy.QueryParameter = "TENANTKEY"
	configured, err := arc.NewBuilder(options)
	if err != nil {
		t.Fatal(err)
	}
	if err := queries.Register[builderModel](configured, "Q", queries.Function(func(context.Context, tenantArguments) (builderModel, error) { return builderModel{}, nil })); err != nil {
		t.Fatal(err)
	}
	if _, err := configured.Build(); !errors.As(err, &failure) || failure.Parameter != "Tenant" {
		t.Fatal("the configured tenant query key must be refused, naming the parameter:", err)
	}
}
