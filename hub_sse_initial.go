// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package arc

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"unicode/utf8"

	"github.com/cratis/arc.go/internal/streaming"
)

const maxInitialSSESubscriptionBytes = 4 * 1024

type initialSSESubscriptionKey struct{}

func (a *Application) admitInitialSSESubscription(r *http.Request) (*http.Request, int) {
	if r.URL.Path != hubSSEPath || r.Method != http.MethodGet {
		return r, 0
	}
	raw, count := initialSSEParameter(r.URL.RawQuery)
	if count == 0 {
		return r, 0
	}
	// Credentialed GETs are not preflighted. Check the origin before reading
	// the value or letting authentication and tenant/rehearsal admission run.
	if !a.initialSSEOriginAllowed(r) {
		return r, http.StatusForbidden
	}
	if !a.options.Observable.SingleRequestSubscribe || count != 1 {
		return r, http.StatusBadRequest
	}
	control, status := decodeInitialSSESubscription(raw)
	if status != 0 {
		return r, status
	}
	return r.WithContext(context.WithValue(r.Context(), initialSSESubscriptionKey{}, &control)), 0
}

func initialSSEParameter(query string) (raw string, count int) {
	// URL.Query silently drops malformed values. Inspect just the keys here so
	// even a malformed subscribe value is subject to origin admission first.
	for field := range strings.SplitSeq(query, "&") {
		key, value, _ := strings.Cut(field, "=")
		key, _ = url.QueryUnescape(key)
		if key != "subscribe" {
			continue
		}
		if count == 1 {
			return raw, 2
		}
		raw, count = value, 1
	}
	return raw, count
}

func decodeInitialSSESubscription(raw string) (streaming.SSEControl, int) {
	// Even when every byte is percent-escaped, it occupies only three characters.
	if len(raw) > 3*maxInitialSSESubscriptionBytes {
		return streaming.SSEControl{}, http.StatusRequestURITooLong
	}
	encoded, err := url.QueryUnescape(raw)
	if err != nil {
		return streaming.SSEControl{}, http.StatusBadRequest
	}
	if len(encoded) > maxInitialSSESubscriptionBytes {
		return streaming.SSEControl{}, http.StatusRequestURITooLong
	}
	return parseInitialSSEPayload(encoded)
}

func parseInitialSSEPayload(encoded string) (streaming.SSEControl, int) {
	body, err := decodeSSEBase64URL(encoded)
	if err != nil || !utf8.Valid(body) {
		return streaming.SSEControl{}, http.StatusBadRequest
	}
	control, err := streaming.ParseInitialSSESubscription(body)
	if err != nil {
		return streaming.SSEControl{}, http.StatusBadRequest
	}
	return control, 0
}

func decodeSSEBase64URL(encoded string) ([]byte, error) {
	if strings.ContainsAny(encoded, "\r\n") {
		return nil, streaming.ErrControl
	}
	encoding := base64.RawURLEncoding
	if strings.HasSuffix(encoded, "=") {
		encoding = base64.URLEncoding
	}
	return encoding.Strict().DecodeString(encoded)
}

func (a *Application) connectSSEHub(c *hubConnection, initial *streaming.SSEControl) error {
	connected := streaming.Message{
		Type: "Connected", Payload: c.id, KeepAliveIntervalMs: a.options.Observable.KeepAliveInterval.Milliseconds(),
		SupportsSubscriptionRevisions: true, SupportsSingleRequestSubscribe: a.options.Observable.SingleRequestSubscribe,
	}
	if err := a.sendHub(c, nil, connected, false); err != nil {
		return err
	}
	close(c.connected)
	if initial == nil {
		return nil
	}
	if _, err := a.startSSESubscription(c, *initial, c.ctx); err != nil {
		return a.sendInitialSSEAdmissionFailure(c, initial, err)
	}
	return nil
}

func (a *Application) sendInitialSSEAdmissionFailure(c *hubConnection, initial *streaming.SSEControl, err error) error {
	if errors.Is(err, streaming.ErrDraining) {
		return err
	}
	return a.sendHub(c, nil, streaming.Message{Type: "Error", QueryID: initial.QueryID, Revision: initial.Revision, Payload: "Unable to admit observable query subscription."}, false)
}
