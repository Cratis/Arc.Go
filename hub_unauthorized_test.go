// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package arc_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	arc "github.com/cratis/arc.go"
	"github.com/cratis/arc.go/metadata"
	"github.com/cratis/arc.go/observable"
	"github.com/cratis/arc.go/queries"
)

func TestHubUnauthorizedRevisionAdmission(t *testing.T) {
	for _, transport := range []string{"SSE", "WebSocket"} {
		t.Run(transport, func(t *testing.T) {
			for _, tc := range []struct {
				name     string
				revision int
			}{
				{"equal revision", 2},
				{"stale revision", 1},
			} {
				t.Run(tc.name, func(t *testing.T) {
					h := openUnauthorizedHub(t, transport, nil)
					h.subscribe(2, h.allowed, http.StatusOK)
					requireUnauthorizedHubFrame(t, h.read(), "QueryResult", 2)

					h.subscribe(tc.revision, h.denied, http.StatusOK)
					h.barrier()
					publishLiveDenialHubUpdate(t, h.state, "still live")
					message := h.read()
					requireUnauthorizedHubFrame(t, message, "QueryResult", 2)
					if got := message["payload"].(map[string]any)["data"].(map[string]any)["name"]; got != "still live" {
						t.Fatalf("got %v, want update from the live subscription", got)
					}
				})
			}
			t.Run("newer denial replaces an in-flight replacement", func(t *testing.T) {
				pending := &pendingHubReplacement{reading: make(chan struct{}), closed: make(chan struct{})}
				h := openUnauthorizedHub(t, transport, pending)
				h.subscribe(1, h.allowed, http.StatusOK)
				requireUnauthorizedHubFrame(t, h.read(), "QueryResult", 1)
				h.subscribe(2, h.pending, http.StatusOK)
				awaitHubReplacement(t, pending.reading, "replacement to await its first result")

				h.subscribe(3, h.denied, http.StatusForbidden)
				message := h.read()
				requireUnauthorizedHubFrame(t, message, "Unauthorized", 3)
				if _, hasPayload := message["payload"]; hasPayload {
					t.Fatalf("Unauthorized has a payload: %v", message)
				}
				awaitHubReplacement(t, pending.closed, "denial to close the superseded subscription")

				// The denied revision remains a tombstone; only a newer subscribe can revive this ID.
				h.subscribe(3, h.allowed, http.StatusOK)
				h.barrier()
				h.subscribe(4, h.allowed, http.StatusOK)
				requireUnauthorizedHubFrame(t, h.read(), "QueryResult", 4)
			})
		})
	}
}

func TestHubIdentityDeniedSubscribeRejectsMalformedRevision(t *testing.T) {
	for _, transport := range []string{"SSE", "WebSocket"} {
		t.Run(transport, func(t *testing.T) {
			for _, tc := range []struct {
				name     string
				revision json.Number
			}{
				{"zero", "0"},
				{"exponent", "1e0"},
			} {
				t.Run(tc.name, func(t *testing.T) {
					h := openUnauthorizedHub(t, transport, nil)
					delete(h.denied, "arguments") // only the revision is malformed
					h.subscribe(tc.revision, h.denied, http.StatusBadRequest)
					if transport == "WebSocket" {
						flags, body, err := h.readWireFrame()
						if !errors.Is(err, io.EOF) || flags != 0 || len(body) != 0 {
							t.Fatalf("got WebSocket frame %x %q or read error %v, want EOF without a frame", flags, body, err)
						}
						return
					}
					// The rejected POST emits no frame and does not claim the ID or close the stream.
					h.subscribe(1, h.allowed, http.StatusOK)
					requireUnauthorizedHubFrame(t, h.read(), "QueryResult", 1)
				})
			}
		})
	}
}

type pendingHubReplacement struct{ reading, closed chan struct{} }

func (p *pendingHubReplacement) Open(context.Context) (observable.Stream[builderModel], error) {
	return p, nil
}

func (p *pendingHubReplacement) Next(ctx context.Context) (builderModel, error) {
	close(p.reading)
	<-ctx.Done()
	return builderModel{}, ctx.Err()
}

func (p *pendingHubReplacement) Close(context.Context) error {
	close(p.closed)
	return nil
}

func awaitHubReplacement(t *testing.T, done <-chan struct{}, waitingFor string) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for %s", waitingFor)
	}
}

type unauthorizedHubTest struct {
	subscribe                func(any, map[string]any, int)
	read                     func() map[string]any
	readWireFrame            func() (byte, []byte, error)
	barrier                  func()
	allowed, denied, pending map[string]any
	state                    *observable.State[builderModel]
}

func openUnauthorizedHub(t *testing.T, transport string, pending *pendingHubReplacement) unauthorizedHubTest {
	t.Helper()
	b, err := arc.NewBuilder(arc.Options{})
	if err != nil {
		t.Fatal(err)
	}
	state, err := observable.NewState(builderModel{Name: "initial"}, observable.SubjectOptions[builderModel]{})
	if err != nil {
		t.Fatal(err)
	}
	registerUnauthorizedHubQueries(t, b, state, pending)
	a, server := startSSEServer(t, b, false)
	h := openUnauthorizedHubTransport(t, transport, server)
	h.state = state
	for _, q := range a.Catalog().Queries {
		request := map[string]any{"queryName": q.Identity(), "transferMode": "full"}
		switch q.Name {
		case "Observe":
			h.allowed = request
		case "IdentityRequired":
			request["arguments"] = map[string]any{"search": 42} // not a wire argument value
			h.denied = request
		case "Pending":
			h.pending = request
		}
	}
	return h
}

func registerUnauthorizedHubQueries(t *testing.T, b *arc.Builder, state *observable.State[builderModel], pending *pendingHubReplacement) {
	t.Helper()
	registerHubState(t, b, state, nil)
	if err := queries.RegisterObservable[builderModel](b, "IdentityRequired", queries.Function(func(context.Context, callerArguments) (observable.Source[builderModel], error) {
		return state, nil
	}), queries.WithAuthorization[callerArguments](metadata.Authorization{AllowAnonymous: true})); err != nil {
		t.Fatal(err)
	}
	if pending == nil {
		return
	}
	if err := queries.RegisterObservable[builderModel](b, "Pending", queries.Function(func(context.Context, queries.NoArguments) (observable.Source[builderModel], error) {
		return pending, nil
	})); err != nil {
		t.Fatal(err)
	}
}

func openUnauthorizedHubTransport(t *testing.T, transport string, server *httptest.Server) unauthorizedHubTest {
	t.Helper()
	if transport == "SSE" {
		client := openTestHub(t, server, nil)
		return unauthorizedHubTest{
			subscribe: func(revision any, request map[string]any, status int) {
				client.control(t, "/subscribe", hubTestControl{queryID: "q", revision: revision, request: request, status: status})
			},
			read:    func() map[string]any { return readSSEResult(t, client.reader) },
			barrier: func() {}, // the POST response acknowledges the control
		}
	}
	client, response := openWireWS(t, server, wsHub, nil)
	if response.StatusCode != http.StatusSwitchingProtocols {
		t.Fatal(response.StatusCode)
	}
	client.message(t) // Connected
	return unauthorizedHubTest{
		subscribe: func(revision any, request map[string]any, _ int) {
			client.send(t, map[string]any{"type": "Subscribe", "queryId": "q", "revision": revision, "payload": request})
		},
		read:          func() map[string]any { return client.message(t) },
		readWireFrame: func() (byte, []byte, error) { return client.readWireWSFrame(t) },
		barrier: func() {
			client.send(t, map[string]any{"type": "Ping", "timestamp": 123})
			if message := client.message(t); message["type"] != "Pong" || message["timestamp"] != float64(123) {
				t.Fatalf("got %v, want Pong after a no-op subscribe", message)
			}
		},
	}
}

func requireUnauthorizedHubFrame(t *testing.T, message map[string]any, kind string, revision int) {
	t.Helper()
	if message["type"] != kind {
		t.Fatalf("got %v, want %s", message, kind)
	}
	if message["queryId"] != "q" || message["revision"] != float64(revision) {
		t.Fatalf("got %v, want frame for q revision %d", message, revision)
	}
}
