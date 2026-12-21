// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package arc_test

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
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
)

const sseHub = "/.cratis/queries/sse"

type hubTestClient struct {
	client   *http.Client
	server   *httptest.Server
	response *http.Response
	reader   *bufio.Reader
	id       string
}

func openTestHub(t *testing.T, server *httptest.Server, headers http.Header) *hubTestClient {
	t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	client := *server.Client()
	client.Jar = jar
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	t.Cleanup(cancel)
	r, err := http.NewRequestWithContext(ctx, "GET", server.URL+sseHub, nil)
	if err != nil {
		t.Fatal(err)
	}
	r.Header = headers.Clone()
	response, err := client.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := response.Body.Close(); err != nil {
			t.Error(err)
		}
	})
	if response.StatusCode != 200 {
		t.Fatal(response.StatusCode)
	}
	reader := bufio.NewReader(response.Body)
	return &hubTestClient{client: &client, server: server, response: response, reader: reader, id: readTestHubConnectionID(t, reader)}
}

func readTestHubConnectionID(t *testing.T, reader *bufio.Reader) string {
	t.Helper()
	message := readSSEResult(t, reader)
	id, ok := message["payload"].(string)
	if !ok || id == "" {
		t.Fatal(message)
	}
	if message["type"] != "Connected" || message["supportsSubscriptionRevisions"] != true {
		t.Fatal(message)
	}
	if message["keepAliveIntervalMs"] != float64(30000) {
		t.Fatal(message)
	}
	return id
}

type hubTestPost struct {
	body    string
	headers http.Header
	status  int
}

func postHub(t *testing.T, client *http.Client, url string, post hubTestPost) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	r, err := http.NewRequestWithContext(ctx, "POST", url, strings.NewReader(post.body))
	if err != nil {
		t.Fatal(err)
	}
	r.Header = post.headers.Clone()
	if r.Header == nil {
		r.Header = http.Header{}
	}
	r.Header.Set("Content-Type", "application/json")
	response, err := client.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := response.Body.Close(); err != nil {
			t.Error(err)
		}
	}()
	data, err := io.ReadAll(response.Body)
	switch {
	case err != nil, response.StatusCode != post.status, len(data) != 0:
		t.Fatalf("status/body = %d/%q, want %d/empty: %v", response.StatusCode, data, post.status, err)
	}
}

type hubTestControl struct {
	queryID  string
	revision int
	request  any
	headers  http.Header
	status   int
}

func (c *hubTestClient) control(t *testing.T, path string, control hubTestControl) {
	t.Helper()
	body, err := json.Marshal(map[string]any{"connectionId": c.id, "queryId": control.queryID, "revision": control.revision, "request": control.request})
	if err != nil {
		t.Fatal(err)
	}
	postHub(t, c.client, c.server.URL+sseHub+path, hubTestPost{body: string(body), headers: control.headers, status: control.status})
}

func registerHubState(t *testing.T, b *arc.Builder, state observable.Source[builderModel], calls *atomic.Int32) {
	t.Helper()
	registerHubTestQuery(t, b, hubTestQuery{queryName: "Observe", state: state, calls: calls, option: queries.WithPath[queries.NoArguments]("/observe")})
}

type hubTestQuery struct {
	queryName string
	state     observable.Source[builderModel]
	calls     *atomic.Int32
	option    queries.Option[queries.NoArguments]
}

func registerHubTestQuery(t *testing.T, b *arc.Builder, q hubTestQuery) {
	t.Helper()
	if err := queries.RegisterObservable[builderModel](b, q.queryName, queries.Function(func(context.Context, queries.NoArguments) (observable.Source[builderModel], error) {
		if q.calls != nil {
			q.calls.Add(1)
		}
		return q.state, nil
	}), q.option); err != nil {
		t.Fatal(err)
	}
}

func hubQueryRequest(a *arc.Application) map[string]any {
	return map[string]any{"queryName": a.Catalog().Queries[0].Identity(), "transferMode": "full"}
}

func TestSSEHubConnectedControlsAndEqualRevisionUnsubscribe(t *testing.T) {
	for _, http2 := range []bool{false, true} {
		t.Run(map[bool]string{false: "http1", true: "http2"}[http2], func(t *testing.T) {
			b, err := arc.NewBuilder(arc.Options{})
			if err != nil {
				t.Fatal(err)
			}
			state, err := observable.NewState(builderModel{Name: "first"}, observable.SubjectOptions[builderModel]{})
			if err != nil {
				t.Fatal(err)
			}
			var calls atomic.Int32
			registerHubState(t, b, state, &calls)
			a, server := startSSEServer(t, b, http2)
			c := openTestHub(t, server, nil)
			assertAnonymousHubStream(t, c, http2)
			assertHubRevisionControls(t, c, hubQueryRequest(a), &calls)
			assertHubRejectsOtherConnection(t, server, c)
		})
	}
}

func assertAnonymousHubStream(t *testing.T, c *hubTestClient, http2 bool) {
	t.Helper()
	h := c.response.Header
	if h.Get("Content-Length") != "" || h.Get("Content-Type") != "text/event-stream; charset=utf-8" {
		t.Fatal(h)
	}
	if http2 && h.Get("Connection") != "" {
		t.Fatal(h)
	}
	assertHubCookieSecurity(t, c, http2)
}

func assertHubCookieSecurity(t *testing.T, c *hubTestClient, http2 bool) {
	t.Helper()
	cookies := c.response.Cookies()
	if len(cookies) != 1 {
		t.Fatal(cookies)
	}
	cookie := cookies[0]
	if !cookie.HttpOnly || cookie.SameSite != http.SameSiteStrictMode {
		t.Fatal(cookies)
	}
	if cookie.Path != sseHub || cookie.Secure != http2 {
		t.Fatal(cookies)
	}
	if cookie.Value == c.id || cookie.MaxAge <= 0 {
		t.Fatal(cookies)
	}
}

func assertHubResultIdentity(t *testing.T, message map[string]any, kind, queryID string) {
	t.Helper()
	if message["type"] != kind || message["queryId"] != queryID {
		t.Fatal(message)
	}
}

func assertHubRevisionControls(t *testing.T, c *hubTestClient, request map[string]any, calls *atomic.Int32) {
	t.Helper()
	c.control(t, "/subscribe", hubTestControl{queryID: "q1", revision: 1, request: request, status: 200})
	message := readSSEResult(t, c.reader)
	assertHubResultIdentity(t, message, "QueryResult", "q1")
	if message["revision"] != float64(1) || message["payload"].(map[string]any)["data"].(map[string]any)["name"] != "first" {
		t.Fatal(message)
	}
	c.control(t, "/subscribe", hubTestControl{queryID: "q1", revision: 1, request: request, status: 200})
	c.control(t, "/unsubscribe", hubTestControl{queryID: "q1", revision: 1, status: 200})
	c.control(t, "/subscribe", hubTestControl{queryID: "q1", revision: 1, request: request, status: 200})
	if calls.Load() != 1 {
		t.Fatal("stale control activated", calls.Load())
	}
	c.control(t, "/subscribe", hubTestControl{queryID: "q1", revision: 2, request: request, status: 200})
	message = readSSEResult(t, c.reader)
	if message["revision"] != float64(2) || calls.Load() != 2 {
		t.Fatal(message, calls.Load())
	}
}

func assertHubRejectsOtherConnection(t *testing.T, server *httptest.Server, c *hubTestClient) {
	t.Helper()
	// A separate physical connection has distinct anonymous evidence, even
	// when first opened in parallel with an empty cookie jar.
	other := openTestHub(t, server, nil)
	body := `{"connectionId":"` + c.id + `","queryId":"q1","revision":2}`
	postHub(t, other.client, server.URL+sseHub+"/unsubscribe", hubTestPost{body: body, status: 404})
	postHub(t, server.Client(), server.URL+sseHub+"/unsubscribe", hubTestPost{body: body, status: 404})
	c.control(t, "/unsubscribe", hubTestControl{queryID: "q1", revision: 2, status: 200})
}

func TestSSEHubOwnershipIncludesVerifiedSubjectAuthStateAndTenant(t *testing.T) {
	auth := authentication.HandlerFunc(func(_ context.Context, r *http.Request) (authentication.Result, error) {
		if r.Header.Get("Test-User") == "" {
			return authentication.Anonymous(), nil
		}
		return authentication.Authenticated(identity.NewPrincipal(identity.PrincipalData{ID: r.Header.Get("Test-User"), AuthenticationType: "verified"}))
	})
	b, err := arc.NewBuilder(arc.Options{Authentication: []authentication.Handler{auth}})
	if err != nil {
		t.Fatal(err)
	}
	state, err := observable.NewPendingState(observable.SubjectOptions[builderModel]{})
	if err != nil {
		t.Fatal(err)
	}
	registerHubState(t, b, state, nil)
	a, server := startSSEServer(t, b, false)
	headers := http.Header{"Test-User": {"alice"}, "X-Cratis-Tenant-Id": {"tenant-a"}}
	c := openTestHub(t, server, headers)
	if len(c.response.Cookies()) != 0 {
		t.Fatal("authenticated owner needs no evidence cookie")
	}
	for _, h := range []http.Header{nil, {"Test-User": {"bob"}, "X-Cratis-Tenant-Id": {"tenant-a"}}, {"Test-User": {"alice"}, "X-Cratis-Tenant-Id": {"tenant-b"}}} {
		c.control(t, "/subscribe", hubTestControl{queryID: "q", revision: 1, request: hubQueryRequest(a), headers: h, status: 404})
	}
	c.control(t, "/subscribe", hubTestControl{queryID: "q", revision: 1, request: hubQueryRequest(a), headers: headers, status: 200})
}

func TestSSEHubRejectsOriginsMalformedControlsAndOversizeWithoutBodies(t *testing.T) {
	b, err := arc.NewBuilder(arc.Options{HTTP: arc.HTTPOptions{MaxBodyBytes: 512}, Observable: arc.ObservableOptions{AllowedOrigins: []string{"https://allowed.example"}}})
	if err != nil {
		t.Fatal(err)
	}
	state, err := observable.NewPendingState(observable.SubjectOptions[builderModel]{})
	if err != nil {
		t.Fatal(err)
	}
	registerHubState(t, b, state, nil)
	a, server := startSSEServer(t, b, false)
	c := openTestHub(t, server, nil)
	for _, origin := range []string{"null", "https://evil.example", server.URL + "/path", ""} {
		c.control(t, "/subscribe", hubTestControl{queryID: "q", revision: 1, request: hubQueryRequest(a), headers: http.Header{"Origin": {origin}}, status: 403})
	}
	c.control(t, "/subscribe", hubTestControl{queryID: "q", revision: 1, request: hubQueryRequest(a), headers: http.Header{"Origin": {server.URL}}, status: 200})
	c.control(t, "/subscribe", hubTestControl{queryID: "q2", revision: 1, request: hubQueryRequest(a), headers: http.Header{"Origin": {"https://allowed.example"}}, status: 200})
	for _, body := range []string{`{`, `null`, `{}`, `{"connectionId":"` + c.id + `","queryId":"q","revision":1e0}`, `{"connectionId":"` + c.id + `","queryId":"q","revision":1,"Revision":null}`} {
		postHub(t, c.client, server.URL+sseHub+"/unsubscribe", hubTestPost{body: body, status: 400})
	}
	postHub(t, c.client, server.URL+sseHub+"/subscribe", hubTestPost{body: strings.Repeat("x", 513), status: 413})
	assertHubHeadProbe(t, server)
}

func assertHubHeadProbe(t *testing.T, server *httptest.Server) {
	t.Helper()
	// HEAD probes never allocate a connection or ownership cookie.
	r, err := http.NewRequestWithContext(t.Context(), "HEAD", server.URL+sseHub, nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := server.Client().Do(r)
	if err != nil {
		t.Fatal(err)
	}
	if err := response.Body.Close(); err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != 200 || len(response.Cookies()) != 0 {
		t.Fatal(response.StatusCode, response.Cookies())
	}
}

func TestSSEHubCreationDenialIs401AndDoesNotKillOtherSubscription(t *testing.T) {
	b, err := arc.NewBuilder(arc.Options{})
	if err != nil {
		t.Fatal(err)
	}
	state, err := observable.NewState(builderModel{Name: "allowed"}, observable.SubjectOptions[builderModel]{})
	if err != nil {
		t.Fatal(err)
	}
	registerHubState(t, b, state, nil)
	var deniedCalls atomic.Int32
	registerDeniedHubState(t, b, state, &deniedCalls)
	a, server := startSSEServer(t, b, false)
	c := openTestHub(t, server, nil)
	var allowed, denied string
	for _, q := range a.Catalog().Queries {
		if q.Name == "Denied" {
			denied = q.Identity()
		} else {
			allowed = q.Identity()
		}
	}
	c.control(t, "/subscribe", hubTestControl{queryID: "deny", revision: 1, request: map[string]any{"queryName": denied, "transferMode": "full"}, status: 401})
	message := readSSEResult(t, c.reader)
	assertHubResultIdentity(t, message, "Unauthorized", "deny")
	if message["payload"] != nil || deniedCalls.Load() != 0 {
		t.Fatal(message, deniedCalls.Load())
	}
	c.control(t, "/subscribe", hubTestControl{queryID: "allow", revision: 1, request: map[string]any{"queryName": allowed, "transferMode": "full"}, status: 200})
	assertHubResultIdentity(t, readSSEResult(t, c.reader), "QueryResult", "allow")
	c.control(t, "/subscribe", hubTestControl{queryID: "unknown", revision: 1, request: map[string]any{"queryName": "not.a.query", "transferMode": "full"}, status: 200})
	assertHubResultIdentity(t, readSSEResult(t, c.reader), "Error", "unknown")
}

func registerDeniedHubState(t *testing.T, b *arc.Builder, state observable.Source[builderModel], deniedCalls *atomic.Int32) {
	t.Helper()
	registerHubTestQuery(t, b, hubTestQuery{queryName: "Denied", state: state, calls: deniedCalls, option: queries.WithAuthorization[queries.NoArguments](metadata.Authorization{})})
}

func TestSSEHubRespondsNoStorePrivate(t *testing.T) {
	b, err := arc.NewBuilder(arc.Options{})
	if err != nil {
		t.Fatal(err)
	}
	_, server := startSSEServer(t, b, false)
	c := openTestHub(t, server, nil)
	if got := c.response.Header.Get("Cache-Control"); got != "no-store, private" {
		t.Fatalf("hub Cache-Control = %q", got)
	}
}
