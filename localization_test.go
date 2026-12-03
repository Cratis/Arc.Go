// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package arc_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	arc "github.com/cratis/arc.go"
)

func localizedHandler(t *testing.T, options *arc.LocalizationOptions, handler http.HandlerFunc) *arc.Application {
	t.Helper()
	b, err := arc.NewBuilder(arc.Options{Localization: options})
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Handle("/localized", handler); err != nil {
		t.Fatal(err)
	}
	a, err := buildStarted(t, b)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func TestLocalizationIsOptInAndRequestScoped(t *testing.T) {
	handler := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Vary", "Origin")
		w.Header().Set("X-Observed-Language", arc.UILanguage(r.Context()))
		w.WriteHeader(http.StatusBadRequest)
	}
	app := localizedHandler(t, &arc.LocalizationOptions{Languages: []string{"en", "fr"}, Default: "en"}, handler)
	plain := localizedHandler(t, nil, handler)
	for _, tc := range []struct {
		name, tag, want, vary string
		app                   *arc.Application
	}{
		{"plain", "fr", "", "Origin", plain},
		{"English", "en", "en", "Origin, Accept-Language", app},
		{"French", "fr", "fr", "Origin, Accept-Language", app},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			for range 32 {
				w := httptest.NewRecorder()
				r := httptest.NewRequest(http.MethodGet, "/localized?_cratisUiCulture=en", nil)
				r.Header.Set("Accept-Language", tc.tag)
				tc.app.ServeHTTP(w, r)
				h := w.Result().Header
				if w.Code != http.StatusBadRequest || h.Get("Content-Language") != tc.want || h.Get("X-Observed-Language") != tc.want || h.Get("Vary") != tc.vary {
					t.Fatalf("status/headers: %d %v", w.Code, h)
				}
			}
		})
	}
}

func TestLocalizationRejectsInvalidPolicy(t *testing.T) {
	for _, tc := range []struct {
		name    string
		options arc.LocalizationOptions
	}{
		{"no languages", arc.LocalizationOptions{}},
		{"duplicate", arc.LocalizationOptions{Languages: []string{"en", "EN"}, Default: "en"}},
		{"extension", arc.LocalizationOptions{Languages: []string{"en-u-nu-latn"}, Default: "en"}},
		{"bad tag", arc.LocalizationOptions{Languages: []string{"en_US"}, Default: "en_US"}},
		{"unsupported default", arc.LocalizationOptions{Languages: []string{"en"}, Default: "fr"}},
		{"unknown provider", arc.LocalizationOptions{Languages: []string{"en"}, Default: "en", Providers: []arc.LocalizationProvider{"Browser"}}},
		{"duplicate provider", arc.LocalizationOptions{Languages: []string{"en"}, Default: "en", Providers: []arc.LocalizationProvider{arc.Cookie, arc.Cookie}}},
		{"empty providers", arc.LocalizationOptions{Languages: []string{"en"}, Default: "en", Providers: []arc.LocalizationProvider{}}},
		{"alias cycle", arc.LocalizationOptions{Languages: []string{"en"}, Default: "en", Aliases: map[string]string{"no": "nb", "nb": "no"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := arc.NewBuilder(arc.Options{Localization: &tc.options}); !errors.Is(err, arc.ErrInvalidOptions) {
				t.Fatalf("invalid policy: %v", err)
			}
		})
	}
}

func TestCatalogRendersForTwoRecipientsOutsideARequest(t *testing.T) {
	b, err := arc.NewBuilder(arc.Options{Localization: &arc.LocalizationOptions{
		Languages: []string{"en", "fr", "fr-CA"}, Default: "en", Aliases: map[string]string{"no": "fr"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	catalog := arc.MessageCatalog{"en": {"notice": "Saved", "default-only": "Default"}, "fr": {"notice": "Enregistré"}, "fr-CA": {"other": "Autre"}}
	if err := b.AddCatalog(catalog); err != nil {
		t.Fatal(err)
	}
	catalog["en"]["notice"] = "mutated"
	if err := b.AddCatalog(arc.MessageCatalog{"FR": {"notice": "duplicate"}, "en": {"new": "not registered"}}); !errors.Is(err, arc.ErrInvalidOptions) {
		t.Fatalf("duplicate registration: %v", err)
	}
	a, err := b.Build()
	if err != nil {
		t.Fatal(err)
	}
	if err := b.AddCatalog(nil); !errors.Is(err, arc.ErrFrozen) {
		t.Fatalf("after Build: %v", err)
	}
	parent := t.Context()
	for _, tc := range []struct{ tag, id, want string }{
		{"en", "notice", "Saved"}, {"fr", "notice", "Enregistré"}, {"fr-CA", "notice", "Enregistré"},
		{"fr-CA", "other", "Autre"}, {"fr-CA", "default-only", "Default"}, {"no", "notice", "Enregistré"}, {"", "notice", "Saved"},
	} {
		ctx := arc.WithUILanguage(parent, tc.tag)
		if got, ok := a.Message(ctx, tc.id); !ok || got != tc.want || arc.UILanguage(parent) != "" {
			t.Fatalf("recipient %q: %q (found %t), parent %q", tc.tag, got, ok, arc.UILanguage(parent))
		}
	}
	if _, ok := a.Message(parent, "new"); ok {
		t.Fatal("partially applied rejected catalog")
	}
}

func TestWebSocketUpgradeSendsLocalizedHeaders(t *testing.T) {
	b, err := arc.NewBuilder(arc.Options{Localization: &arc.LocalizationOptions{
		Languages: []string{"en", "fr"}, Default: "en", Providers: []arc.LocalizationProvider{arc.AcceptLanguage, arc.Cookie},
	}})
	if err != nil {
		t.Fatal(err)
	}
	_, server := startSSEServer(t, b, false)
	_, response := openWireWS(t, server, wsHub+"?_cratisUiCulture=fr", http.Header{"Accept-Language": {"en"}})
	vary := strings.FieldsFunc(strings.Join(response.Header.Values("Vary"), ","), func(c rune) bool { return c == ',' || c == ' ' })
	if response.StatusCode != http.StatusSwitchingProtocols || response.Header.Get("Content-Language") != "fr" ||
		!slices.Contains(vary, "Accept-Language") || !slices.Contains(vary, "Cookie") ||
		response.Header.Get("Cache-Control") != "no-store, private" {
		t.Fatalf("upgrade: %d %v", response.StatusCode, response.Header)
	}
}
