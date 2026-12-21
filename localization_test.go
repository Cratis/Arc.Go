// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package arc_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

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
	for _, tc := range []localizedRequestCase{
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
				assertLocalizedRequestHeaders(t, w, tc)
			}
		})
	}
}

type localizedRequestCase struct {
	name, tag, want, vary string
	app                   *arc.Application
}

func assertLocalizedRequestHeaders(t *testing.T, w *httptest.ResponseRecorder, tc localizedRequestCase) {
	t.Helper()
	h := w.Result().Header
	switch {
	case w.Code != http.StatusBadRequest, h.Get("Content-Language") != tc.want, h.Get("X-Observed-Language") != tc.want, h.Get("Vary") != tc.vary:
		t.Fatalf("status/headers: %d %v", w.Code, h)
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
	for _, tc := range []recipientCatalogCase{
		{"en", "notice", "Saved"}, {"fr", "notice", "Enregistré"}, {"fr-CA", "notice", "Enregistré"},
		{"fr-CA", "other", "Autre"}, {"fr-CA", "default-only", "Default"}, {"no", "notice", "Enregistré"}, {"", "notice", "Saved"},
	} {
		assertRecipientCatalogMessage(t, parent, a, tc)
	}
	if _, ok := a.Message(parent, "new"); ok {
		t.Fatal("partially applied rejected catalog")
	}
}

type recipientCatalogCase struct{ tag, id, want string }

func assertRecipientCatalogMessage(t *testing.T, parent context.Context, app *arc.Application, tc recipientCatalogCase) {
	t.Helper()
	ctx := arc.WithUILanguage(parent, tc.tag)
	got, ok := app.Message(ctx, tc.id)
	switch {
	case !ok, got != tc.want, arc.UILanguage(parent) != "":
		t.Fatalf("recipient %q: %q (found %t), parent %q", tc.tag, got, ok, arc.UILanguage(parent))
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
	switch {
	case response.StatusCode != http.StatusSwitchingProtocols, response.Header.Get("Content-Language") != "fr",
		!slices.Contains(vary, "Accept-Language"), !slices.Contains(vary, "Cookie"),
		response.Header.Get("Cache-Control") != "no-store, private":
		t.Fatalf("upgrade: %d %v", response.StatusCode, response.Header)
	}
}

func TestLocalizationIsolatesOverlappingRequests(t *testing.T) {
	arrived := make(chan struct{}, 2)
	release := make(chan struct{})
	app := localizedHandler(t, &arc.LocalizationOptions{Languages: []string{"en", "fr"}, Default: "en"}, func(w http.ResponseWriter, r *http.Request) {
		arrived <- struct{}{}
		<-release
		w.Header().Set("X-Observed-Language", arc.UILanguage(r.Context()))
		w.WriteHeader(http.StatusOK)
	})
	results := make(chan [3]string, 2)
	for _, tag := range []string{"en", "fr"} {
		go func() {
			r := httptest.NewRequest(http.MethodGet, "/localized", nil)
			r.Header.Set("Accept-Language", tag)
			w := httptest.NewRecorder()
			app.ServeHTTP(w, r)
			result := w.Result()
			results <- [3]string{tag, result.Header.Get("Content-Language"), result.Header.Get("X-Observed-Language")}
		}()
	}
	timeout := time.NewTimer(5 * time.Second)
	defer timeout.Stop()
	for range 2 {
		select {
		case <-arrived:
		case <-timeout.C:
			close(release)
			t.Fatal("requests did not reach their handlers concurrently")
		}
	}
	close(release)
	for range 2 {
		select {
		case got := <-results:
			assertOverlappingRequestLanguages(t, got)
		case <-timeout.C:
			t.Fatal("requests did not complete")
		}
	}
}

func assertOverlappingRequestLanguages(t *testing.T, got [3]string) {
	t.Helper()
	if got[1] != got[0] || got[2] != got[0] {
		t.Errorf("request, response header, and context tags differ: %v", got)
	}
}
