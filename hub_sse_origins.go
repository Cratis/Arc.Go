// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package arc

import (
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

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
	return origin == initialSSERequestOrigin(r)
}

func initialSSERequestOrigin(r *http.Request) string {
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	return normalizeInitialSSEOrigin(scheme + "://" + r.Host)
}

func hasCrossSiteFetchToken(header http.Header) bool {
	for _, value := range headerValues(header, "Sec-Fetch-Site") {
		if isCrossSiteFetchValue(value) {
			return true
		}
	}
	return false
}

func isCrossSiteFetchValue(value string) bool {
	for token := range strings.SplitSeq(value, ",") {
		if strings.EqualFold(strings.TrimSpace(token), "cross-site") {
			return true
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
	if err != nil || !isInitialSSEOriginURL(u) {
		return ""
	}
	return canonicalInitialSSEOrigin(u)
}

func isInitialSSEOriginURL(u *url.URL) bool {
	return u.User == nil && u.Path == ""
}

func canonicalInitialSSEOrigin(u *url.URL) string {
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
	if !isHTTPOriginScheme(u.Scheme) || strings.HasSuffix(u.Host, ":") {
		return ""
	}
	if port := u.Port(); port != "" {
		return canonicalOriginPort(port)
	}
	if u.Scheme == "https" {
		return "443"
	}
	return "80"
}

func isHTTPOriginScheme(scheme string) bool {
	return scheme == "http" || scheme == "https"
}

func canonicalOriginPort(port string) string {
	number, err := strconv.ParseUint(port, 10, 16)
	if err != nil {
		return ""
	}
	return strconv.FormatUint(number, 10)
}
