// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package arc

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cratis/arc.go/internal/streaming"
	"github.com/cratis/arc.go/metadata"
	"github.com/cratis/arc.go/observable"
	"github.com/cratis/arc.go/queries"
)

func TestHubDropsPendingIdentityDenialAfterRevisionReplacement(t *testing.T) {
	for _, transport := range []string{"SSE", "WebSocket"} {
		t.Run(transport, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				a, names := pendingDenialApplication(t)
				frames := httptest.NewRecorder()
				c := pendingDenialConnection(t, a, transport, frames)

				subscribePendingDenial(t, a, c, names["Denied"], 1, http.StatusForbidden)
				// The unstarted writer holds the denial before its write-time ownership check.
				synctest.Wait()
				if c.writer.RetainedBytes() == 0 {
					t.Fatal("the denial did not reach the writer")
				}
				subscribePendingDenial(t, a, c, names["Allowed"], 2, http.StatusOK)

				go func() { _ = c.writer.Run() }()
				synctest.Wait()
				// Decoding exactly one frame also rejects a denial before or after the new result.
				body := bytes.TrimSpace(bytes.TrimPrefix(frames.Body.Bytes(), []byte("data: ")))
				var message streaming.Message
				if err := json.Unmarshal(body, &message); err != nil {
					t.Fatalf("got %q, want exactly one hub frame: %v", body, err)
				}
				if message.Type != "QueryResult" || message.QueryID != "q" || message.Revision == nil || *message.Revision != 2 {
					t.Fatalf("got %s, want only the revision 2 result for q", body)
				}
			})
		})
	}
}

type pendingDenialModel struct {
	Name string `json:"name"`
}

type pendingDenialArguments struct {
	Owner string `query:"callerIdentity=id"`
}

func pendingDenialApplication(t *testing.T) (*Application, map[string]string) {
	t.Helper()
	b, err := NewBuilder(Options{Observable: ObservableOptions{AnonymousOwner: func(context.Context, *http.Request) (string, error) {
		return "test owner", nil
	}}})
	if err != nil {
		t.Fatal(err)
	}
	state, err := observable.NewState(pendingDenialModel{Name: "current"}, observable.SubjectOptions[pendingDenialModel]{})
	if err != nil {
		t.Fatal(err)
	}
	if err := queries.RegisterObservable[pendingDenialModel](b, "Allowed", queries.Function(func(context.Context, queries.NoArguments) (observable.Source[pendingDenialModel], error) {
		return state, nil
	})); err != nil {
		t.Fatal(err)
	}
	if err := queries.RegisterObservable[pendingDenialModel](b, "Denied", queries.Function(func(context.Context, pendingDenialArguments) (observable.Source[pendingDenialModel], error) {
		return state, nil
	}), queries.WithAuthorization[pendingDenialArguments](metadata.Authorization{AllowAnonymous: true})); err != nil {
		t.Fatal(err)
	}
	a, err := b.Build()
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := a.Shutdown(context.WithoutCancel(t.Context())); err != nil {
			t.Error(err)
		}
	})
	names := make(map[string]string)
	for _, q := range a.Catalog().Queries {
		names[q.Name] = q.Identity()
	}
	return a, names
}

type pendingDenialSSERecorder struct{ *httptest.ResponseRecorder }

func (pendingDenialSSERecorder) SetWriteDeadline(time.Time) error { return nil }

func pendingDenialConnection(t *testing.T, a *Application, transport string, frames *httptest.ResponseRecorder) *hubConnection {
	t.Helper()
	var c *hubConnection
	var err error
	if transport == "WebSocket" {
		c, err = a.newWebSocketHub(httptest.NewRequestWithContext(t.Context(), "GET", hubWSPath, nil))
		if err != nil {
			t.Fatal(err)
		}
		c.writer, err = a.websocketWriter(c, func(_ context.Context, body []byte) error {
			_, err := frames.Write(body)
			return err
		}, false)
	} else {
		r := httptest.NewRequestWithContext(t.Context(), "GET", hubSSEPath, nil)
		id := "test-connection"
		owner, _, ownerErr := a.hubOwner(r, id, true)
		if ownerErr != nil {
			t.Fatal(ownerErr)
		}
		sse, writerErr := streaming.NewSSEWriter(pendingDenialSSERecorder{frames}, r.ProtoMajor, a.options.Observable.WriteTimeout)
		if writerErr != nil {
			t.Fatal(writerErr)
		}
		ctx, cancel := context.WithCancel(r.Context())
		t.Cleanup(cancel)
		c, err = a.newSSEHubConnection(r, ctx, cancel, id, owner, sse)
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.cancel)
	if err := a.registerHub(c); err != nil {
		t.Fatal(err)
	}
	close(c.connected) // start from an established connection, after Connected has been acknowledged
	return c
}

func subscribePendingDenial(t *testing.T, a *Application, c *hubConnection, query string, revision, status int) {
	t.Helper()
	if c.websocket {
		body := fmt.Appendf(nil, `{"type":"Subscribe","queryId":"q","revision":%d,"payload":{"queryName":%q}}`, revision, query)
		if err := a.handleWebSocketControl(c, body, true); err != nil {
			t.Fatal(err)
		}
		return
	}
	body := fmt.Sprintf(`{"connectionId":%q,"queryId":"q","revision":%d,"request":{"queryName":%q}}`, c.id, revision, query)
	r := httptest.NewRequestWithContext(t.Context(), "POST", hubSSEPath+"/subscribe", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	a.hubSSEControl(response, r, true)
	if response.Code != status {
		t.Fatalf("subscribe revision %d got status %d, want %d", revision, response.Code, status)
	}
}
