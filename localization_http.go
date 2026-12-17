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

func (l *requestLocalization) selectLanguage(r *http.Request, maxQueryBytes int, stream bool) string {
	var query url.Values
	if (stream || slices.Contains(l.providers, QueryString)) && len(r.URL.RawQuery) <= maxQueryBytes {
		values, err := url.ParseQuery(r.URL.RawQuery)
		if err == nil {
			query = values
		}
	}
	if stream {
		if match := l.policy.Match(singleQueryValue(query, uiLanguageHint)); match != "" {
			return match
		}
	}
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
		if strings.EqualFold(name, key) {
			if found || len(values) != 1 {
				return ""
			}
			value, found = values[0], true
		}
	}
	return value
}

func readCultureCookie(lines []string) string {
	var value string
	found := false
	for _, line := range lines {
		for part := range strings.FieldsFuncSeq(line, func(r rune) bool { return r == ';' || r == ',' }) {
			name, raw, ok := strings.Cut(part, "=")
			if !ok || !strings.EqualFold(strings.TrimSpace(name), cultureCookie) {
				continue
			}
			if found {
				return ""
			}
			value, found = strings.TrimSpace(raw), true
		}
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
	culture, ui, separated := strings.Cut(value, "|")
	culture, hasCulture := strings.CutPrefix(culture, "c=")
	ui, hasUI := strings.CutPrefix(ui, "uic=")
	if !separated || !hasCulture || !hasUI || strings.ContainsAny(culture, `="`) || strings.ContainsAny(ui, `|="`) {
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
	if r.Method != http.MethodGet || strings.EqualFold(r.URL.Path, hubSSEPath+"/subscribe") || strings.EqualFold(r.URL.Path, hubSSEPath+"/unsubscribe") {
		return false
	}
	if strings.EqualFold(r.URL.Path, hubSSEPath) || websockettransport.IsUpgrade(r) {
		return true
	}
	for _, line := range headerValues(r.Header, "Accept") {
		for item := range strings.SplitSeq(line, ",") {
			media, params, err := mime.ParseMediaType(item)
			if err != nil || media != "text/event-stream" {
				continue
			}
			if quality, ok := params["q"]; !ok || localization.Quality("q="+quality) > 0 {
				return true
			}
		}
	}
	return false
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
