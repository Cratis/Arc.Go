// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package arc_test

import (
	"bufio"
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	arc "github.com/cratis/arc.go"
	"github.com/cratis/arc.go/commands"
	"github.com/cratis/arc.go/observable"
	"github.com/cratis/arc.go/queries"
	"github.com/cratis/arc.go/validation"
)

func TestLocalizedDirectSSEDoesNotBindHandshakeHint(t *testing.T) {
	b, err := arc.NewBuilder(arc.Options{Localization: &arc.LocalizationOptions{Languages: []string{"en", "fr"}, Default: "en"}})
	if err != nil {
		t.Fatal(err)
	}
	type input struct{ Hint string }
	if err := queries.RegisterObservable[builderModel](b, "ObserveLanguage",
		queries.Function(func(ctx context.Context, in input) (observable.Source[[]builderModel], error) {
			return observable.NewState([]builderModel{{Name: arc.UILanguage(ctx) + ":" + in.Hint}}, observable.SubjectOptions[[]builderModel]{})
		}),
		queries.WithArguments(queries.BindArgument("_cratisUiCulture", func(in *input, value string) { in.Hint = value }, queries.ArgumentOptions[string]{})),
		queries.WithPath[input]("/observe-language"),
	); err != nil {
		t.Fatal(err)
	}
	_, server := startSSEServer(t, b, false)
	response := openSSE(t, server, http.MethodGet, "/observe-language?_cratisUiCulture=fr", "")
	if response.StatusCode != 200 || response.Header.Get("Content-Language") != "fr" || response.Header.Get("Vary") != "Accept-Language" {
		t.Fatalf("SSE response: %d %v", response.StatusCode, response.Header)
	}
	var payload struct{ Data []builderModel }
	frame := readSSEFrame(t, bufio.NewReader(response.Body))
	if err := json.Unmarshal([]byte(strings.TrimSpace(strings.TrimPrefix(frame, "data: "))), &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Data) != 1 || payload.Data[0].Name != "fr:" {
		t.Fatalf("SSE data: %+v", payload.Data)
	}
}

func TestFrameworkCommandFindingsCarryLocalizationDescriptors(t *testing.T) {
	b, err := arc.NewBuilder(arc.Options{Localization: &arc.LocalizationOptions{Languages: []string{"en", "fr"}, Default: "en"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := commands.Register[httpCommand](b, commands.Invoke(func(context.Context, *commands.Invocation, httpCommand) (int, error) {
		return 1, nil
	}), commands.WithPath[httpCommand]("/localize-command")); err != nil {
		t.Fatal(err)
	}
	a, err := buildStarted(t, b)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, body, reason, detail string
		args                       map[string]any
	}{
		{"required", `{}`, "rule", "Required", map[string]any{"field": "name"}},
		{"malformed", `null`, "malformedRequest", "Arc.CommandBody", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPost, "/localize-command", strings.NewReader(tc.body))
			r.Header.Set("Accept-Language", "fr")
			w := httptest.NewRecorder()
			a.ServeHTTP(w, r)
			var result struct{ ValidationResults []validation.Result }
			if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
				t.Fatal(err)
			}
			if w.Code != 400 || w.Result().Header.Get("Content-Language") != "fr" || len(result.ValidationResults) != 1 {
				t.Fatalf("status %d, header %v, findings %+v", w.Code, w.Result().Header, result.ValidationResults)
			}
			finding := result.ValidationResults[0]
			if string(finding.Reason) != tc.reason || finding.ReasonDetail == nil || *finding.ReasonDetail != tc.detail ||
				!maps.Equal(finding.MessageArguments, tc.args) || finding.Message == "" {
				t.Fatalf("finding: %+v", finding)
			}
		})
	}
}

func TestSSEHubUsesConnectionLanguageForSubscriptions(t *testing.T) {
	b, err := arc.NewBuilder(arc.Options{Localization: &arc.LocalizationOptions{Languages: []string{"en", "fr"}, Default: "en"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := queries.RegisterObservable[builderModel](b, "ObserveLanguage",
		queries.Function(func(ctx context.Context, _ queries.NoArguments) (observable.Source[builderModel], error) {
			return observable.NewState(builderModel{Name: arc.UILanguage(ctx)}, observable.SubjectOptions[builderModel]{})
		}), queries.WithPath[queries.NoArguments]("/observe-language")); err != nil {
		t.Fatal(err)
	}
	a, server := startSSEServer(t, b, false)
	c := openTestHub(t, server, http.Header{"Accept-Language": {"fr"}})
	if c.response.Header.Get("Content-Language") != "fr" {
		t.Fatalf("SSE headers: %v", c.response.Header)
	}
	c.control(t, "/subscribe", "localized", 1, hubQueryRequest(a), http.Header{"Accept-Language": {"en"}}, http.StatusOK)
	message := readSSEResult(t, c.reader)
	if message["type"] != "QueryResult" || message["payload"].(map[string]any)["data"].(map[string]any)["name"] != "fr" {
		t.Fatalf("subscription result: %v", message)
	}
}
