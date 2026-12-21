// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package websockettransport

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

func TestCloseBudgetInterruptsUnresponsivePeerAndJoins(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	accepted := make(chan struct{})
	closeNow := make(chan struct{})
	joined := make(chan error, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := Accept(w, r, 64)
		if err != nil {
			joined <- err
			return
		}
		close(accepted)
		<-closeNow
		budget, stop := context.WithTimeout(ctx, 20*time.Millisecond)
		defer stop()
		joined <- c.Close(budget)
	}))
	defer server.Close()
	client, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(server.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = client.CloseNow() }()
	<-accepted
	close(closeNow)
	// Deliberately do not read: the peer never processes or acknowledges Close.
	select {
	case err := <-joined:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("close = %v", err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
}

func TestCompleteTextMessagesAndBinaryRejection(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	joined := make(chan error, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := Accept(w, r, 64)
		if err != nil {
			joined <- err
			return
		}
		defer func() { _ = c.Abort() }()
		body, err := c.Read(ctx)
		if err == nil {
			err = c.Write(ctx, body)
		}
		if err == nil {
			_, err = c.Read(ctx)
		}
		joined <- err
	}))
	defer server.Close()
	client, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(server.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = client.CloseNow() }()
	sendWebsocketTextThenBinary(t, ctx, client)
	select {
	case err := <-joined:
		if !errors.Is(err, ErrMessageType) {
			t.Fatalf("binary error = %v", err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
}

func sendWebsocketTextThenBinary(t *testing.T, ctx context.Context, client *websocket.Conn) {
	t.Helper()
	if err := client.Write(ctx, websocket.MessageText, []byte(`{"type":"Ping","timestamp":1}`)); err != nil {
		t.Fatal(err)
	}
	kind, body, err := client.Read(ctx)
	switch {
	case err != nil, kind != websocket.MessageText, string(body) != `{"type":"Ping","timestamp":1}`:
		t.Fatalf("read = %s, %v", body, err)
	}
	if err := client.Write(ctx, websocket.MessageBinary, []byte{1}); err != nil {
		t.Fatal(err)
	}
}
