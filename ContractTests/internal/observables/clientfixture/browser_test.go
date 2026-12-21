// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package clientfixture_test

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/cratis/arc.go/ContractTests/internal/observables/clientfixture"
)

const browserHubPath = "/.cratis/queries/sse"

func TestBrowserModeRequiresAssets(t *testing.T) {
	if fixture, err := clientfixture.NewBrowser(nil); fixture != nil || err == nil {
		t.Fatal("missing browser assets must not silently select the Node owner")
	}
}

func TestBrowserModeServesSameHostAssetsAndGeneratedQueries(t *testing.T) {
	fixture := newBrowserFixture(t)
	origin, _ := serveBrowserFixture(t, fixture)
	client := browserFixtureClient(t, false)
	for _, tc := range []struct {
		path string
		want string
	}{
		{"/fixture/browser/", "<main>fixture</main>"},
		{"/fixture/browser/app.js", "export const fixture = true;"},
	} {
		response := sendBrowserFixtureRequest(t, client, browserRequest{method: http.MethodGet, target: origin + tc.path})
		body, err := io.ReadAll(response.Body)
		closeBrowserBody(t, response)
		switch {
		case err != nil, response.StatusCode != http.StatusOK, string(body) != tc.want:
			t.Fatalf("asset %s: status=%d body=%q error=%v", tc.path, response.StatusCode, body, err)
		}
	}
	if got := fixture.Signals(); got != (clientfixture.Signals{}) {
		t.Fatalf("asset reads activated a source: %+v", got)
	}
	assertBrowserGeneratedSnapshot(t, client, origin)
}

func assertBrowserGeneratedSnapshot(t *testing.T, client *http.Client, origin string) {
	t.Helper()
	response := sendBrowserFixtureRequest(t, client, browserRequest{method: http.MethodGet, target: origin + "/items?group=alpha"})
	var result struct {
		IsSuccess bool                 `json:"isSuccess"`
		Data      []clientfixture.Item `json:"data"`
	}
	err := json.NewDecoder(response.Body).Decode(&result)
	closeBrowserBody(t, response)
	switch {
	case err != nil, response.StatusCode != http.StatusOK, !result.IsSuccess, len(result.Data) != 2, result.Data[0].CreatedAt.IsZero():
		t.Fatalf("generated snapshot missing: status=%d result=%+v error=%v", response.StatusCode, result, err)
	}
}

type browserFixtureOwners struct {
	owner, foreign, missing *http.Client
}

// This is a native HTTP fixture regression, not a browser/CORS/React DOM witness.
func TestBrowserModeUsesIsolatedCookieOwnersAndJoinsSources(t *testing.T) {
	fixture := newBrowserFixture(t)
	origin, stop := serveBrowserFixture(t, fixture)
	clients := browserFixtureOwners{
		owner:   browserFixtureClient(t, true),
		foreign: browserFixtureClient(t, true),
		missing: browserFixtureClient(t, false),
	}
	owner, foreign, missing := clients.owner, clients.foreign, clients.missing
	first := openBrowserFixtureHub(t, owner, origin)
	second := openBrowserFixtureHub(t, foreign, origin)
	assertBrowserOwnershipCookies(t, owner, origin, [2]*browserFixtureHub{first, second})
	request := map[string]any{"queryName": fixture.Names["All"], "arguments": map[string]string{"group": "alpha"}, "transferMode": "full"}
	control := map[string]any{"connectionId": first.id, "queryId": "owned", "revision": 1, "request": request}
	for _, c := range []*http.Client{missing, foreign} {
		assertBrowserFixtureControl(t, c, browserControlRequest{origin: origin, path: "/subscribe", control: control, requestOrigin: origin, want: http.StatusNotFound})
	}
	assertBrowserForeignOriginsRejected(t, clients, origin, control)
	if got := fixture.Signals(); got != (clientfixture.Signals{}) {
		t.Fatalf("rejected controls activated dependencies: %+v", got)
	}
	assertBrowserFixtureControl(t, owner, browserControlRequest{origin: origin, path: "/subscribe", control: control, requestOrigin: origin, want: http.StatusOK})
	frame := first.read(t)
	if frame.Type != "QueryResult" || frame.QueryID != "owned" {
		t.Fatalf("missing owned result: type=%q query=%q", frame.Type, frame.QueryID)
	}
	waitBrowserFixture(t, owner, origin, "event=open&count=1")
	unsubscribeOwnedBrowserFixture(t, fixture, clients, browserFixtureSubscription{origin: origin, control: control})

	// Leave an accepted source active so host shutdown, not test-client cleanup,
	// must close and dispose it. Both physical SSE connections also remain open.
	control["revision"] = 2
	assertBrowserFixtureControl(t, owner, browserControlRequest{origin: origin, path: "/subscribe", control: control, requestOrigin: origin, want: http.StatusOK})
	if frame := first.read(t); frame.Type != "QueryResult" {
		t.Fatalf("replacement source did not deliver: %q", frame.Type)
	}
	waitBrowserFixture(t, owner, origin, "event=open&count=2")
	stop()
	assertBrowserFixtureJoined(t, fixture, first, second)
}

func assertBrowserFixtureJoined(t *testing.T, fixture *clientfixture.Fixture, hubs ...*browserFixtureHub) {
	t.Helper()
	for _, hub := range hubs {
		if hub.scanner.Scan() || hub.scanner.Err() != nil {
			t.Fatalf("hub did not terminate cleanly on joined shutdown: %v", hub.scanner.Err())
		}
	}
	if got := fixture.Signals(); got != (clientfixture.Signals{Resolve: 2, Factory: 2, Open: 2, Close: 2, Dispose: 2}) {
		t.Fatalf("joined shutdown lifecycle: %+v", got)
	}
}

type browserFixtureSubscription struct {
	origin  string
	control map[string]any
}

func unsubscribeOwnedBrowserFixture(t *testing.T, fixture *clientfixture.Fixture, clients browserFixtureOwners, subscription browserFixtureSubscription) {
	t.Helper()
	before := fixture.Signals()
	for _, c := range []*http.Client{clients.missing, clients.foreign} {
		assertBrowserFixtureControl(t, c, browserControlRequest{origin: subscription.origin, path: "/unsubscribe", control: subscription.control, requestOrigin: subscription.origin, want: http.StatusNotFound})
	}
	if got := fixture.Signals(); got != before {
		t.Fatalf("foreign unsubscribe changed lifecycle: before=%+v after=%+v", before, got)
	}
	assertBrowserFixtureControl(t, clients.owner, browserControlRequest{origin: subscription.origin, path: "/unsubscribe", control: subscription.control, requestOrigin: subscription.origin, want: http.StatusOK})
	waitBrowserFixture(t, clients.owner, subscription.origin, "event=close&count=1")
	waitBrowserFixture(t, clients.owner, subscription.origin, "event=dispose&count=1")
}

func assertBrowserForeignOriginsRejected(t *testing.T, clients browserFixtureOwners, origin string, control map[string]any) {
	t.Helper()
	for _, badOrigin := range []string{"http://foreign.invalid", "null"} {
		assertBrowserFixtureControl(t, clients.owner, browserControlRequest{origin: origin, path: "/subscribe", control: control, requestOrigin: badOrigin, want: http.StatusForbidden})
		response := sendBrowserFixtureRequest(t, clients.missing, browserRequest{method: http.MethodGet, target: origin + browserHubPath, origin: badOrigin})
		closeBrowserBody(t, response)
		switch {
		case response.StatusCode != http.StatusForbidden, len(response.Cookies()) != 0, response.Header.Get("Access-Control-Allow-Origin") != "":
			t.Fatal("foreign Origin opened a hub or received CORS permission")
		}
	}
}

func assertBrowserOwnershipCookies(t *testing.T, owner *http.Client, assetOrigin string, hubs [2]*browserFixtureHub) {
	t.Helper()
	first, second := hubs[0], hubs[1]
	cookies := first.response.Cookies()
	otherCookies := second.response.Cookies()
	if len(cookies) != 1 || len(otherCookies) != 1 {
		t.Fatal("browser mode did not issue one ownership cookie per connection")
	}
	cookie := cookies[0]
	switch {
	case cookie.Name != "cratis-observable-"+first.id, !cookie.HttpOnly, cookie.SameSite != http.SameSiteStrictMode, cookie.Path != browserHubPath, cookie.Secure, cookie.MaxAge <= 0:
		t.Fatal("unexpected HTTP-loopback ownership cookie attributes")
	}
	switch {
	case cookie.Value == "", cookie.Value == first.id, cookie.Value == otherCookies[0].Value, first.id == second.id:
		t.Fatal("ownership evidence is not distinct from connection IDs and other owners")
	}
	assetURL, err := url.Parse(assetOrigin + "/fixture/browser/")
	if err != nil {
		t.Fatal(err)
	}
	if len(owner.Jar.Cookies(assetURL)) != 0 {
		t.Fatal("hub ownership cookie escaped its path onto browser assets")
	}
}

func TestNodeModeRetainsExplicitAnonymousOwner(t *testing.T) {
	fixture, err := clientfixture.NewMode(true)
	if err != nil {
		t.Fatal(err)
	}
	origin, _ := serveBrowserFixture(t, fixture)
	client := browserFixtureClient(t, false)
	hub := openBrowserFixtureHub(t, client, origin)
	if len(hub.response.Cookies()) != 0 {
		t.Fatal("Node mode unexpectedly requires cookie ownership")
	}
	control := map[string]any{"connectionId": hub.id, "queryId": "node", "revision": 1, "request": map[string]any{"queryName": fixture.Names["All"], "arguments": map[string]string{"group": "alpha"}}}
	assertBrowserFixtureControl(t, client, browserControlRequest{origin: origin, path: "/subscribe", control: control, requestOrigin: origin, want: http.StatusOK})
	if frame := hub.read(t); frame.Type != "QueryResult" {
		t.Fatalf("Node mode no longer accepts cookieless controls: %q", frame.Type)
	}
}

func newBrowserFixture(t *testing.T) *clientfixture.Fixture {
	t.Helper()
	fixture, err := clientfixture.NewBrowser(fstest.MapFS{
		"index.html": {Data: []byte("<main>fixture</main>")},
		"app.js":     {Data: []byte("export const fixture = true;")},
	})
	if err != nil {
		t.Fatal(err)
	}
	return fixture
}

func serveBrowserFixture(t *testing.T, fixture *clientfixture.Fixture) (string, func()) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- fixture.App.Serve(ctx, listener) }()
	stop := sync.OnceFunc(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("fixture Serve: %v", err)
			}
		case <-time.After(7 * time.Second):
			t.Error("fixture Serve did not join")
		}
	})
	t.Cleanup(stop)
	return "http://" + listener.Addr().String(), stop
}

func browserFixtureClient(t *testing.T, cookies bool) *http.Client {
	t.Helper()
	client := &http.Client{Timeout: 10 * time.Second, Transport: http.DefaultTransport.(*http.Transport).Clone()}
	if cookies {
		jar, err := cookiejar.New(nil)
		if err != nil {
			t.Fatal(err)
		}
		client.Jar = jar
	}
	t.Cleanup(client.CloseIdleConnections)
	return client
}

func browserFixtureRequest(t *testing.T, client *http.Client, method, target, body, origin string) *http.Response {
	t.Helper()
	return sendBrowserFixtureRequest(t, client, browserRequest{method: method, target: target, body: body, origin: origin})
}

type browserRequest struct {
	method, target, body, origin string
}

func sendBrowserFixtureRequest(t *testing.T, client *http.Client, spec browserRequest) *http.Response {
	t.Helper()
	r, err := http.NewRequestWithContext(t.Context(), spec.method, spec.target, strings.NewReader(spec.body))
	if err != nil {
		t.Fatal(err)
	}
	if spec.origin != "" {
		r.Header.Set("Origin", spec.origin)
	}
	if spec.method == http.MethodPost {
		r.Header.Set("Content-Type", "application/json")
	}
	response, err := client.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	return response
}

func closeBrowserBody(t *testing.T, response *http.Response) {
	t.Helper()
	if err := response.Body.Close(); err != nil {
		t.Error(err)
	}
}

type browserFixtureFrame struct {
	Type    string          `json:"type"`
	QueryID string          `json:"queryId"`
	Payload json.RawMessage `json:"payload"`
}

type browserFixtureHub struct {
	response *http.Response
	scanner  *bufio.Scanner
	id       string
}

func openBrowserFixtureHub(t *testing.T, client *http.Client, origin string) *browserFixtureHub {
	t.Helper()
	response := sendBrowserFixtureRequest(t, client, browserRequest{method: http.MethodGet, target: origin + browserHubPath, origin: origin})
	t.Cleanup(func() { closeBrowserBody(t, response) })
	if response.StatusCode != http.StatusOK || !strings.HasPrefix(response.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("hub opening status=%d", response.StatusCode)
	}
	hub := &browserFixtureHub{response: response, scanner: bufio.NewScanner(response.Body)}
	frame := hub.read(t)
	switch err := json.Unmarshal(frame.Payload, &hub.id); {
	case err != nil, frame.Type != "Connected", hub.id == "":
		t.Fatalf("missing Connected frame: type=%q error=%v", frame.Type, err)
	}
	return hub
}

func (hub *browserFixtureHub) read(t *testing.T) browserFixtureFrame {
	t.Helper()
	for hub.scanner.Scan() {
		if data, ok := strings.CutPrefix(hub.scanner.Text(), "data: "); ok {
			var frame browserFixtureFrame
			if err := json.Unmarshal([]byte(data), &frame); err != nil {
				t.Fatal(err)
			}
			// Consume the event delimiter too, so the EOF assertion detects any
			// actual trailing frame rather than an unread empty line.
			if !hub.scanner.Scan() || hub.scanner.Text() != "" {
				t.Fatal("missing SSE event delimiter")
			}
			return frame
		}
	}
	t.Fatalf("hub ended before a frame: %v", hub.scanner.Err())
	return browserFixtureFrame{}
}

func postBrowserFixtureControl(t *testing.T, client *http.Client, origin, path string, control map[string]any, requestOrigin string, want int) {
	t.Helper()
	assertBrowserFixtureControl(t, client, browserControlRequest{origin: origin, path: path, control: control, requestOrigin: requestOrigin, want: want})
}

type browserControlRequest struct {
	origin, path, requestOrigin string
	control                     map[string]any
	want                        int
}

func assertBrowserFixtureControl(t *testing.T, client *http.Client, spec browserControlRequest) {
	t.Helper()
	body, err := json.Marshal(spec.control)
	if err != nil {
		t.Fatal(err)
	}
	response := sendBrowserFixtureRequest(t, client, browserRequest{method: http.MethodPost, target: spec.origin + browserHubPath + spec.path, body: string(body), origin: spec.requestOrigin})
	defer closeBrowserBody(t, response)
	data, err := io.ReadAll(response.Body)
	switch {
	case err != nil, response.StatusCode != spec.want, len(data) != 0, response.Header.Get("Access-Control-Allow-Origin") != "":
		t.Fatalf("control %s: status=%d want=%d bodyLength=%d error=%v", spec.path, response.StatusCode, spec.want, len(data), err)
	}
}

func waitBrowserFixture(t *testing.T, client *http.Client, origin, condition string) {
	t.Helper()
	response := sendBrowserFixtureRequest(t, client, browserRequest{method: http.MethodGet, target: origin + "/fixture/wait?" + condition})
	defer closeBrowserBody(t, response)
	if response.StatusCode != http.StatusNoContent {
		t.Fatalf("fixture condition %s not reached: status=%d", condition, response.StatusCode)
	}
}
