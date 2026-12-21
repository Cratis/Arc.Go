// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package arc

import (
	"mime"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/cratis/arc.go/internal/localization"
	"github.com/cratis/arc.go/internal/websockettransport"
	"github.com/cratis/arc.go/queries"
)

const uiLanguageHint = "_cratisUiCulture"
const cultureCookie = ".AspNetCore.Culture"

func (a *Application) selectLanguage(r *http.Request) string {
	stream := a.localizationHandshake(r)
	query := a.localizationQuery(r, stream)
	l := a.localization
	if stream {
		if match := l.policy.Match(singleQueryValue(query, uiLanguageHint)); match != "" {
			return match
		}
	}
	return l.selectProviderLanguage(r, query)
}

func (a *Application) localizationQuery(r *http.Request, stream bool) url.Values {
	if !stream && !slices.Contains(a.localization.providers, QueryString) {
		return nil
	}
	if len(r.URL.RawQuery) > a.options.HTTP.MaxQueryBytes {
		return nil
	}
	values, err := url.ParseQuery(a.localizationRawQuery(r))
	if err != nil {
		return nil
	}
	return values
}

func (a *Application) localizationRawQuery(r *http.Request) string {
	// Only direct query routes know the query at language selection time.
	endpoint, matched := a.routeTable[r.URL.Path][r.Method]
	switch {
	case !matched, endpoint.Method == http.MethodPost, strings.HasPrefix(endpoint.Identity, "/.cratis/"):
		return r.URL.RawQuery
	}
	registration, _ := a.queries.Lookup(queries.FullyQualifiedQueryName(endpoint.Identity))
	return registration.StripCallerIdentityRawQuery(r.URL.RawQuery)
}

func (l *requestLocalization) selectProviderLanguage(r *http.Request, query url.Values) string {
	fallback := l.policy.Default
	for _, provider := range l.providers {
		var match string
		switch provider {
		case AcceptLanguage:
			match, fallback = l.policy.AcceptLanguage(headerValues(r.Header, "Accept-Language"))
		case QueryString:
			match = l.policy.Match(singleQueryValue(query, "ui-culture"))
		case Cookie:
			match = l.policy.Match(readCultureCookie(headerValues(r.Header, "Cookie")))
		}
		if match != "" {
			return match
		}
	}
	return fallback
}

func singleQueryValue(query url.Values, key string) string {
	var value string
	found := false
	for name, values := range query {
		if !strings.EqualFold(name, key) {
			continue
		}
		if found || len(values) != 1 {
			return ""
		}
		value, found = values[0], true
	}
	return value
}

func readCultureCookie(lines []string) string {
	value, ok := cultureCookieValue(lines)
	if !ok {
		return ""
	}
	if unquoted, ok := strings.CutPrefix(value, `"`); ok {
		var closed bool
		value, closed = strings.CutSuffix(unquoted, `"`)
		if !closed {
			return ""
		}
	}
	value, err := url.PathUnescape(value)
	if err != nil {
		return ""
	}
	return parseCultureCookie(value)
}

func cultureCookieValue(lines []string) (string, bool) {
	var value string
	found := false
	for _, line := range lines {
		for part := range strings.FieldsFuncSeq(line, func(r rune) bool { return r == ';' || r == ',' }) {
			name, raw, ok := strings.Cut(part, "=")
			if !ok || !strings.EqualFold(strings.TrimSpace(name), cultureCookie) {
				continue
			}
			if found {
				return "", false
			}
			value, found = strings.TrimSpace(raw), true
		}
	}
	return value, found
}

func parseCultureCookie(value string) string {
	culture, ui, separated := strings.Cut(value, "|")
	if !separated {
		return ""
	}
	culture, hasCulture := strings.CutPrefix(culture, "c=")
	if !hasCulture || strings.ContainsAny(culture, `="`) {
		return ""
	}
	ui, hasUI := strings.CutPrefix(ui, "uic=")
	if !hasUI || strings.ContainsAny(ui, `|="`) {
		return ""
	}
	if ui != "" {
		return ui
	}
	return culture
}

func (a *Application) localizationHandshake(r *http.Request) bool {
	if !localizationHandshakeRequested(r) {
		return false
	}
	// Arc query routes know which transport will handle the request.
	if endpoint, matched := a.routeTable[r.URL.Path][r.Method]; matched && !strings.HasPrefix(endpoint.Identity, "/.cratis/") {
		return a.selectDirectQueryTransport(r, queries.FullyQualifiedQueryName(endpoint.Identity)) != queryHTTP
	}
	return true
}

func localizationHandshakeRequested(r *http.Request) bool {
	if r.Method != http.MethodGet || isHubSSESubscriptionPath(r.URL.Path) {
		return false
	}
	if strings.EqualFold(r.URL.Path, hubSSEPath) || websockettransport.IsUpgrade(r) {
		return true
	}
	for _, line := range headerValues(r.Header, "Accept") {
		for item := range strings.SplitSeq(line, ",") {
			if acceptsEventStreamMediaType(item) {
				return true
			}
		}
	}
	return false
}

func isHubSSESubscriptionPath(path string) bool {
	return strings.EqualFold(path, hubSSEPath+"/subscribe") || strings.EqualFold(path, hubSSEPath+"/unsubscribe")
}

func acceptsEventStreamMediaType(item string) bool {
	media, params, err := mime.ParseMediaType(item)
	if err != nil || media != "text/event-stream" {
		return false
	}
	quality, ok := params["q"]
	return !ok || localization.Quality("q="+quality) > 0
}

func (l *requestLocalization) applyHeaders(w http.ResponseWriter, tag string) {
	w.Header().Set("Content-Language", tag)
	if slices.Contains(l.providers, AcceptLanguage) {
		mergeVary(w.Header(), "Accept-Language")
	}
	if slices.Contains(l.providers, Cookie) {
		privateCache(w)
	}
}
