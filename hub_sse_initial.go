// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package arc

import (
	"context"
	"encoding/base64"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strconv"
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
		if errors.Is(err, streaming.ErrDraining) {
			return err
		}
		return a.sendHub(c, nil, streaming.Message{Type: "Error", QueryID: initial.QueryID, Revision: initial.Revision, Payload: "Unable to admit observable query subscription."}, false)
	}
	return nil
}

func normalizeObservableOrigins(options *ObservableOptions) error {
	options.AllowedOrigins = slices.Clone(options.AllowedOrigins)
	options.initialSSEOrigins = nil
	for i, origin := range options.AllowedOrigins {
		if options.SingleRequestSubscribe && strings.TrimSpace(origin) == "*" {
			options.initialSSEOrigins = append(options.initialSSEOrigins, "*")
			continue // Legacy hub requests do not use wildcard admission.
		}
		legacy, err := transportOrigin(origin)
		if err != nil {
			return err
		}
		options.AllowedOrigins[i] = legacy
		if normalized := normalizeInitialSSEOrigin(origin); normalized != "" {
			options.initialSSEOrigins = append(options.initialSSEOrigins, normalized)
		}
	}
	return nil
}

func (a *Application) initialSSEOriginAllowed(r *http.Request) bool {
	origins := headerValues(r.Header, "Origin")
	if len(origins) == 0 {
		return !hasCrossSiteFetchToken(r.Header)
	}
	if len(origins) != 1 || strings.ContainsAny(strings.TrimSpace(origins[0]), ", \t") {
		return false
	}
	allowed := a.options.Observable.initialSSEOrigins
	if slices.Contains(allowed, "*") {
		return true
	}
	origin := normalizeInitialSSEOrigin(origins[0])
	if origin == "" {
		return false
	}
	if slices.Contains(allowed, origin) {
		return true
	}
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	return origin == normalizeInitialSSEOrigin(scheme+"://"+r.Host)
}

func hasCrossSiteFetchToken(header http.Header) bool {
	for _, value := range headerValues(header, "Sec-Fetch-Site") {
		for token := range strings.SplitSeq(value, ",") {
			if strings.EqualFold(strings.TrimSpace(token), "cross-site") {
				return true
			}
		}
	}
	return false
}

var originDNSName = regexp.MustCompile(`^[a-zA-Z0-9_-]+(?:\.[a-zA-Z0-9_-]+)*\.?$`)

func normalizeInitialSSEOrigin(text string) string {
	// Reject even empty queries/fragments, escaping, and coalesced Origin values.
	if strings.ContainsAny(text, "?#%,\\") {
		return ""
	}
	u, err := url.Parse(text)
	if err != nil || u.User != nil || u.Path != "" {
		return ""
	}
	host, port := initialSSEOriginHost(u), effectiveOriginPort(u)
	if host == "" || port == "" {
		return ""
	}
	return u.Scheme + "://" + net.JoinHostPort(host, port)
}

func initialSSEOriginHost(u *url.URL) string {
	host := u.Hostname()
	if !strings.HasPrefix(u.Host, "[") {
		if originDNSName.MatchString(host) {
			return strings.ToLower(host)
		}
		return ""
	}
	ip, err := netip.ParseAddr(host)
	if err != nil || !ip.Is6() {
		return ""
	}
	return ip.String()
}

func effectiveOriginPort(u *url.URL) string {
	if (u.Scheme != "http" && u.Scheme != "https") || strings.HasSuffix(u.Host, ":") {
		return ""
	}
	if port := u.Port(); port != "" {
		number, err := strconv.ParseUint(port, 10, 16)
		if err != nil {
			return ""
		}
		return strconv.FormatUint(number, 10)
	}
	if u.Scheme == "https" {
		return "443"
	}
	return "80"
}
