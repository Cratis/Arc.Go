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
	"github.com/cratis/arc.go/queries"
)

const maxInitialSSESubscriptionBytes = 4 * 1024

type initialSSESubscriptionKey struct{}

// initialSSECallerIdentity defers strict parsing of an identity-bound request until after authentication.
// The origin, encoded size and unambiguous query name have already been checked.
type initialSSECallerIdentity struct {
	body         []byte
	registration queries.Registration
}

func (a *Application) admitInitialSSESubscription(r *http.Request) (*http.Request, *initialSSECallerIdentity, int) {
	if r.URL.Path != hubSSEPath || r.Method != http.MethodGet {
		return r, nil, 0
	}
	raw, count := initialSSEParameter(r.URL.RawQuery)
	if count == 0 {
		return r, nil, 0
	}
	// Credentialed GETs are not preflighted. Check the origin before reading
	// the value or letting authentication and tenant/rehearsal admission run.
	if !a.initialSSEOriginAllowed(r) {
		return r, nil, http.StatusForbidden
	}
	if !a.options.Observable.SingleRequestSubscribe || count != 1 {
		return r, nil, http.StatusBadRequest
	}
	body, status := decodeInitialSSESubscription(raw)
	if status != 0 {
		return r, nil, status
	}
	return a.prepareInitialSSEPayload(r, body)
}

func (a *Application) prepareInitialSSEPayload(r *http.Request, body []byte) (*http.Request, *initialSSECallerIdentity, int) {
	if registration, requires := a.hubCallerIdentityQuery(body, "request"); requires {
		return r, &initialSSECallerIdentity{body: body, registration: registration}, 0
	}
	r, status := parseInitialSSEPayload(r, body)
	return r, nil, status
}

func (initial *initialSSECallerIdentity) admit(r *http.Request) (*http.Request, int) {
	if initial == nil {
		return r, 0
	}
	if !initial.registration.CallerIdentityAvailable(r.Context()) {
		// No connection exists yet, so refuse via HTTP rather than a hub frame.
		return r, http.StatusForbidden
	}
	return parseInitialSSEPayload(r, initial.registration.StripCallerIdentityJSON(initial.body, "request", "arguments"))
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

func decodeInitialSSESubscription(raw string) ([]byte, int) {
	// Even when every byte is percent-escaped, it occupies only three characters.
	if len(raw) > 3*maxInitialSSESubscriptionBytes {
		return nil, http.StatusRequestURITooLong
	}
	encoded, err := url.QueryUnescape(raw)
	if err != nil {
		return nil, http.StatusBadRequest
	}
	if len(encoded) > maxInitialSSESubscriptionBytes {
		return nil, http.StatusRequestURITooLong
	}
	body, err := decodeSSEBase64URL(encoded)
	if err != nil || !utf8.Valid(body) {
		return nil, http.StatusBadRequest
	}
	return body, 0
}

func parseInitialSSEPayload(r *http.Request, body []byte) (*http.Request, int) {
	control, err := streaming.ParseInitialSSESubscription(body)
	if err != nil {
		return r, http.StatusBadRequest
	}
	return r.WithContext(context.WithValue(r.Context(), initialSSESubscriptionKey{}, &control)), 0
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
