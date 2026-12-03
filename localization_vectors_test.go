// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package arc_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	arc "github.com/cratis/arc.go"
)

type localizationVector struct {
	arc.LocalizationOptions
	ID, Category, Tag, Header, Transport string
	Cookie, CookieHeader, Query, Expect  string
	LegacyHint                           *string
	Hints                                []string
	PadHeaderToBytes                     int
	InitialHeaders                       map[string]string
	ExpectHeaders                        map[string]*string
}

func TestLocalizationV1Vectors(t *testing.T) {
	const expectedCases = 95
	executed := 0
	for _, file := range []string{"01-concrete-tags.json", "02-accept-language.json", "03-stream-hints.json", "04-cookies.json", "05-response-headers.json"} {
		t.Run(file, func(t *testing.T) {
			body, err := os.ReadFile(filepath.Join("testdata", "localization", "v1", file))
			if err != nil {
				t.Fatal(err)
			}
			var vectors []localizationVector
			decoder := json.NewDecoder(strings.NewReader(string(body)))
			decoder.DisallowUnknownFields()
			if err := decoder.Decode(&vectors); err != nil {
				t.Fatal(err)
			}
			if len(vectors) == 0 {
				t.Fatal("no localization vectors ran")
			}
			for _, vector := range vectors {
				t.Run(vector.ID, func(t *testing.T) {
					executed++
					runLocalizationVector(t, vector)
				})
			}
		})
	}
	if executed != expectedCases {
		t.Errorf("executed %d localization vectors; want %d", executed, expectedCases)
	}
}

func localizationVectorRequest(t *testing.T, v localizationVector) *http.Request {
	t.Helper()
	path, method := "/localized", http.MethodGet
	switch v.Category {
	case "tag":
		v.Transport = "sse"
		v.Hints = []string{v.Tag}
	case "accept-language", "stream", "cookie", "response-headers":
	default:
		t.Fatalf("unknown vector category %q", v.Category)
	}
	switch v.Transport {
	case "sse-hub":
		path = "/.cratis/queries/sse"
	case "sse-control":
		path, method = "/.cratis/queries/sse/unsubscribe", http.MethodPost
	case "sse-control-get":
		path = "/.cratis/queries/sse/subscribe"
	case "", "http", "sse", "ws", "upgrade-header-only":
	default:
		t.Fatalf("unknown vector transport %q", v.Transport)
	}
	values := url.Values{"_cratisUiCulture": v.Hints}
	if v.LegacyHint != nil {
		values.Set("_cratisUiCulture", *v.LegacyHint)
	}
	if v.Query != "" {
		values.Set("ui-culture", v.Query)
	}
	r := httptest.NewRequest(method, path+"?"+values.Encode(), nil)
	switch v.Transport {
	case "sse", "sse-control-get":
		r.Header.Set("Accept", "text/event-stream")
	case "ws":
		r.Header.Set("Connection", "Upgrade")
		r.Header.Set("Upgrade", "websocket")
		r.Header.Set("Sec-WebSocket-Version", "13")
		r.Header.Set("Sec-WebSocket-Key", "dGhlIHNhbXBsZSBub25jZQ==")
	case "upgrade-header-only":
		r.Header.Set("Upgrade", "websocket")
	}
	if v.PadHeaderToBytes > len(v.Header) {
		v.Header += strings.Repeat(" ", v.PadHeaderToBytes-len(v.Header))
	}
	if v.Header != "" {
		r.Header.Set("Accept-Language", v.Header)
	}
	if v.CookieHeader != "" {
		r.Header.Set("Cookie", v.CookieHeader)
	} else if v.Cookie != "" {
		r.AddCookie(&http.Cookie{Name: ".AspNetCore.Culture", Value: v.Cookie})
	}
	return r
}

func runLocalizationVector(t *testing.T, v localizationVector) {
	t.Helper()
	app := localizedHandler(t, &v.LocalizationOptions, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Observed-Language", arc.UILanguage(r.Context()))
		w.WriteHeader(http.StatusOK)
	})
	w := httptest.NewRecorder()
	for name, text := range v.InitialHeaders {
		w.Header().Set(name, text)
	}
	app.ServeHTTP(w, localizationVectorRequest(t, v))
	headers := w.Result().Header
	if got := headers.Get("Content-Language"); got != v.Expect {
		t.Errorf("Content-Language = %q, want %q", got, v.Expect)
	}
	if language := headers.Get("X-Observed-Language"); w.Code == http.StatusOK && language != v.Expect {
		t.Errorf("UILanguage = %q, want %q", language, v.Expect)
	}
	for name, want := range v.ExpectHeaders {
		if want == nil {
			if len(headers.Values(name)) != 0 {
				t.Errorf("%s = %q, want absent", name, headers.Values(name))
			}
		} else if got := headers.Get(name); got != *want {
			t.Errorf("%s = %q, want %q", name, got, *want)
		}
	}
}
