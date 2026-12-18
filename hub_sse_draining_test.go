// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package arc

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cratis/arc.go/internal/streaming"
)

func TestSSEInitialSubscriptionClosesStreamWhenHubDrains(t *testing.T) {
	b, err := NewBuilder(Options{Observable: ObservableOptions{SingleRequestSubscribe: true}})
	if err != nil {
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
		ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), 5*time.Second)
		defer cancel()
		if err := a.Shutdown(ctx); err != nil {
			t.Error(err)
		}
	})

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	payload := base64.RawURLEncoding.EncodeToString([]byte(`{"queryId":"q","request":{"queryName":"Observe"}}`))
	r := httptest.NewRequestWithContext(ctx, http.MethodGet, hubSSEPath+"?subscribe="+payload, nil)
	w := &sseDrainResponse{ResponseRecorder: httptest.NewRecorder(), onFirstWrite: func() {
		// Close admission as Connected is written, before shutdown cancels the connection.
		a.hubs.mu.Lock()
		a.hubs.draining = true
		a.hubs.mu.Unlock()
	}}
	a.ServeHTTP(w, r)

	assertOnlySSEConnected(t, w.ResponseRecorder)
	if err := ctx.Err(); err != nil {
		t.Fatalf("stream did not close before request cancellation: %v", err)
	}
}

func assertOnlySSEConnected(t *testing.T, w *httptest.ResponseRecorder) {
	t.Helper()
	if w.Code != http.StatusOK {
		t.Fatal(w.Code)
	}
	frame, remaining, complete := strings.Cut(w.Body.String(), "\n\n")
	if !complete || remaining != "" {
		t.Fatalf("expected one SSE frame, got %q", w.Body.String())
	}
	var connected streaming.Message
	if err := json.Unmarshal([]byte(strings.TrimPrefix(frame, "data: ")), &connected); err != nil {
		t.Fatal(err)
	}
	if connected.Type != "Connected" {
		t.Fatal(connected)
	}
}

type sseDrainResponse struct {
	*httptest.ResponseRecorder
	onFirstWrite func()
}

func (*sseDrainResponse) SetWriteDeadline(time.Time) error { return nil }

func (w *sseDrainResponse) Write(body []byte) (int, error) {
	if w.onFirstWrite != nil {
		w.onFirstWrite()
		w.onFirstWrite = nil
	}
	return w.ResponseRecorder.Write(body)
}
