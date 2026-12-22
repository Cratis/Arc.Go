// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package arc_test

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	arc "github.com/cratis/arc.go"
	"github.com/cratis/arc.go/commands"
	"github.com/cratis/arc.go/observable"
	"github.com/cratis/arc.go/queries"
	"github.com/cratis/arc.go/validation"
)

func TestLocalizedJSONQueryBindsHintWithMixedAccept(t *testing.T) {
	b, err := arc.NewBuilder(arc.Options{Localization: &arc.LocalizationOptions{Languages: []string{"en", "fr", "nb"}, Default: "en"}})
	if err != nil {
		t.Fatal(err)
	}
	type input struct{ Hint string }
	if err := queries.Register[builderModel](b, "ReadLanguage",
		queries.Function(func(ctx context.Context, in input) ([]builderModel, error) {
			return []builderModel{{Name: arc.UILanguage(ctx) + ":" + in.Hint}}, nil
		}),
		queries.WithArguments(queries.BindArgument("_cratisUiCulture", func(in *input, value string) { in.Hint = value }, queries.ArgumentOptions[string]{})),
		queries.WithPath[input]("/read-language"),
	); err != nil {
		t.Fatal(err)
	}
	a, err := buildStarted(t, b)
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodGet, "/read-language?_cratisUiCulture=fr", nil)
	r.Header.Set("Accept", "application/json, text/event-stream")
	r.Header.Set("Accept-Language", "nb")
	w := httptest.NewRecorder()
	a.ServeHTTP(w, r)
	if w.Code != http.StatusOK || w.Header().Get("Content-Language") != "nb" {
		t.Fatalf("JSON response: %d %v", w.Code, w.Header())
	}
	checkLocalizedJSONData(t, w.Body.Bytes())
}

func checkLocalizedJSONData(t *testing.T, body []byte) {
	t.Helper()
	var payload struct{ Data []builderModel }
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(payload.Data, []builderModel{{Name: "nb:fr"}}) {
		t.Fatalf("JSON data: %+v", payload.Data)
	}
}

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
	switch {
	case response.StatusCode != 200, response.Header.Get("Content-Language") != "fr", response.Header.Get("Vary") != "Accept-Language":
		t.Fatalf("SSE response: %d %v", response.StatusCode, response.Header)
	}
	checkLocalizedSSEData(t, response.Body)
}

func checkLocalizedSSEData(t *testing.T, body io.Reader) {
	t.Helper()
	var payload struct{ Data []builderModel }
	frame := readSSEFrame(t, bufio.NewReader(body))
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
	type commandFindingCase struct {
		name, body, reason, detail string
		args                       map[string]any
	}
	for _, tc := range []commandFindingCase{
		{"required", `{}`, "rule", "Required", map[string]any{"field": "name"}},
		{"malformed", `null`, "malformedRequest", "Arc.CommandBody", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checkLocalizedCommandFinding(t, a, tc.body, findingDescriptor{reason: tc.reason, detail: tc.detail, args: tc.args})
		})
	}
}

func checkLocalizedCommandFinding(t *testing.T, a *arc.Application, body string, want findingDescriptor) {
	r := httptest.NewRequest(http.MethodPost, "/localize-command", strings.NewReader(body))
	r.Header.Set("Accept-Language", "fr")
	w := httptest.NewRecorder()
	a.ServeHTTP(w, r)
	var result struct{ ValidationResults []validation.Result }
	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	switch {
	case w.Code != 400, w.Result().Header.Get("Content-Language") != "fr", len(result.ValidationResults) != 1:
		t.Fatalf("status %d, header %v, findings %+v", w.Code, w.Result().Header, result.ValidationResults)
	}
	finding := result.ValidationResults[0]
	switch {
	case string(finding.Reason) != want.reason, finding.ReasonDetail == nil, *finding.ReasonDetail != want.detail,
		!maps.Equal(finding.MessageArguments, want.args), finding.Message == "":
		t.Fatalf("finding: %+v", finding)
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
	c.control(t, "/subscribe", hubTestControl{queryID: "localized", revision: 1, request: hubQueryRequest(a), headers: http.Header{"Accept-Language": {"en"}}, status: http.StatusOK})
	message := readSSEResult(t, c.reader)
	if message["type"] != "QueryResult" || message["payload"].(map[string]any)["data"].(map[string]any)["name"] != "fr" {
		t.Fatalf("subscription result: %v", message)
	}
}

func TestLocalizationDescriptorsRespectHostAcrossTransports(t *testing.T) {
	for _, localized := range []bool{false, true} {
		name := "unconfigured"
		var options arc.Options
		if localized {
			name = "localized"
			options.Localization = &arc.LocalizationOptions{Languages: []string{"en"}, Default: "en"}
		}
		t.Run(name, func(t *testing.T) {
			a, server := startSSEServer(t, descriptorTestBuilder(t, options), false)
			t.Run("HTTP required", func(t *testing.T) {
				w := httptest.NewRecorder()
				a.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/descriptor-command", strings.NewReader(`{}`)))
				assertFindingDescriptor(t, w.Code, w.Body, findingDescriptor{reason: "rule", detail: "Required", localized: localized})
			})
			t.Run("SSE argument admission", func(t *testing.T) {
				response := openSSE(t, server, http.MethodGet, "/descriptor-query?number=wrong", "")
				assertFindingDescriptor(t, response.StatusCode, response.Body, findingDescriptor{reason: "malformedRequest", detail: "Arc.ArgumentType", localized: localized})
			})
			t.Run("WebSocket paging admission", func(t *testing.T) {
				_, response := openWireWS(t, server, "/descriptor-query?page=-1&pageSize=2", nil)
				defer func() { _ = response.Body.Close() }()
				assertFindingDescriptor(t, response.StatusCode, response.Body, findingDescriptor{reason: "rule", detail: "Arc.PageMin", localized: localized})
			})
			t.Run("in-process paging", func(t *testing.T) {
				checkInProcessPagingDescriptor(t, a, localized)
			})
		})
	}
}

func checkInProcessPagingDescriptor(t *testing.T, a *arc.Application, localized bool) {
	query := descriptorQueryName(a)
	request := queries.NewRequest(queries.Arguments{}, queries.Parameters{Paging: queries.Paging{Page: -1, Size: 2, IsPaged: true}})
	// An explicit language is not a substitute for host opt-in.
	result, err := a.Queries().Perform(arc.WithUILanguage(t.Context(), "en"), query, request)
	findings := result.Details().ValidationResults
	if err != nil || len(findings) != 1 {
		t.Fatalf("paging: %v, %v", findings, err)
	}
	finding := findings[0]
	if !localized && hasPagingDescriptor(finding) {
		t.Fatalf("unconfigured paging finding changed: %+v", finding)
	}
	if localized && !hasLocalizedPagingRule(finding) {
		t.Fatalf("localized paging finding: %+v", finding)
	}
}

func descriptorQueryName(a *arc.Application) queries.FullyQualifiedQueryName {
	var query queries.FullyQualifiedQueryName
	for _, e := range a.Endpoints() {
		if e.Path == "/descriptor-query" {
			query = queries.FullyQualifiedQueryName(e.Identity)
		}
	}
	return query
}

func descriptorTestBuilder(t *testing.T, options arc.Options) *arc.Builder {
	t.Helper()
	b, err := arc.NewBuilder(options)
	if err != nil {
		t.Fatal(err)
	}
	if err := commands.Register[httpCommand](b, commands.Invoke(func(context.Context, *commands.Invocation, httpCommand) (int, error) {
		return 1, nil
	}), commands.WithPath[httpCommand]("/descriptor-command")); err != nil {
		t.Fatal(err)
	}
	type input struct{ Number int }
	if err := queries.RegisterObservable[builderModel](b, "ObserveDescriptorTests",
		queries.Function(func(context.Context, input) (observable.Source[[]builderModel], error) {
			return observable.NewState([]builderModel{}, observable.SubjectOptions[[]builderModel]{})
		}),
		queries.WithArguments(queries.BindArgument("number", func(in *input, value int) { in.Number = value }, queries.ArgumentOptions[int]{})),
		queries.WithPath[input]("/descriptor-query"),
	); err != nil {
		t.Fatal(err)
	}
	return b
}

type findingDescriptor struct {
	reason, detail string
	args           map[string]any
	localized      bool
}

func assertFindingDescriptor(t *testing.T, status int, body io.Reader, want findingDescriptor) {
	t.Helper()
	var envelope struct{ ValidationResults []map[string]any }
	if err := json.NewDecoder(body).Decode(&envelope); err != nil {
		t.Fatalf("status %d: %v", status, err)
	}
	if status != http.StatusBadRequest || len(envelope.ValidationResults) != 1 {
		t.Fatalf("status %d, findings %v", status, envelope.ValidationResults)
	}
	finding := envelope.ValidationResults[0]
	if finding["reason"] != want.reason {
		t.Fatalf("finding reason: %v", finding)
	}
	gotDetail, hasDetail := finding["reasonDetail"]
	_, hasArgs := finding["messageArguments"]
	switch {
	case hasDetail != want.localized, hasArgs != want.localized, want.localized && gotDetail != want.detail:
		t.Fatalf("finding descriptor: %v, want %q when localized=%t", finding, want.detail, want.localized)
	}
}

func hasPagingDescriptor(finding validation.Result) bool {
	return finding.Reason != "" || finding.ReasonDetail != nil || finding.MessageArguments != nil
}

func hasLocalizedPagingRule(finding validation.Result) bool {
	return finding.Reason == validation.Rule && finding.ReasonDetail != nil && *finding.ReasonDetail == "Arc.PageMin"
}
