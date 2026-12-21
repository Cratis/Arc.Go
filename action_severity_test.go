// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package arc_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	arc "github.com/cratis/arc.go"
	"github.com/cratis/arc.go/validation"
)

type actionSeverityProfile struct {
	name   string
	strict bool
	ignore string
}

func TestActionHandlerRejectsUnsupportedSeveritiesUnderEveryProfile(t *testing.T) {
	profiles := []actionSeverityProfile{{"default", false, ""}, {"warnings block", true, ""}, {"warnings ignored", true, "true"}}
	for _, profile := range profiles {
		for _, severity := range []validation.Severity{-1, 4, 255} {
			for _, source := range []string{"validator", "action result"} {
				t.Run(profile.name+"/"+source, func(t *testing.T) {
					checkUnsupportedActionSeverity(t, profile, severity, source)
				})
			}
		}
	}
}

func TestActionHandlerValidSeveritiesKeepPolicyPrecedence(t *testing.T) {
	handler, err := arc.NewActionHandler(func(context.Context, actionInput) (arc.ActionResult, error) {
		return arc.ActionResult{Response: "ok"}, nil
	}, arc.ActionOptions[actionInput]{Validate: func(context.Context, actionInput) ([]validation.Result, error) {
		return []validation.Result{{Severity: validation.Information, Message: "info"}, {Severity: validation.Warning, Message: "warn"}, {Severity: validation.Error, Message: "rejected"}}, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	w, result := actionHTTP(t, handler, "/action", `{}`)
	switch {
	case w.Code != http.StatusBadRequest,
		len(result.ValidationResults) != 1,
		result.ValidationResults[0].Message != "rejected":
		t.Fatalf("code=%d result=%+v", w.Code, result)
	}
}

func TestActionHandlerFiltersFindingsReturnedWithInfrastructureError(t *testing.T) {
	for _, strict := range []bool{false, true} {
		handler, err := arc.NewActionHandler(func(context.Context, actionInput) (arc.ActionResult, error) {
			t.Fatal("action executed")
			return arc.ActionResult{}, nil
		}, arc.ActionOptions[actionInput]{TreatWarningsAsErrors: strict, Validate: func(context.Context, actionInput) ([]validation.Result, error) {
			return []validation.Result{{Severity: validation.Warning, Message: "warn"}}, errors.New("secret-infrastructure")
		}})
		if err != nil {
			t.Fatal(err)
		}
		w, result := actionHTTP(t, handler, "/action", `{}`)
		// Infrastructure failure is a 500 when the warning is filtered away; once
		// the policy retains the warning it is a validation response.
		want, findings := http.StatusInternalServerError, 0
		if strict {
			want, findings = http.StatusBadRequest, 1
		}
		switch {
		case w.Code != want,
			len(result.ValidationResults) != findings,
			strings.Contains(w.Body.String(), "secret"):
			t.Fatalf("strict=%v code=%d body=%s", strict, w.Code, w.Body)
		}
	}
}

func checkUnsupportedActionSeverity(t *testing.T, profile actionSeverityProfile, severity validation.Severity, source string) {
	t.Helper()
	actions, raw := 0, 0
	finding := []validation.Result{{Severity: severity, Message: "secret-finding"}}
	options := arc.ActionOptions[actionInput]{TreatWarningsAsErrors: profile.strict}
	if source == "validator" {
		options.Validate = func(context.Context, actionInput) ([]validation.Result, error) { return finding, nil }
	}
	handler, err := arc.NewActionHandler(func(context.Context, actionInput) (arc.ActionResult, error) {
		actions++
		result := arc.ActionResult{Response: "secret-response"}
		if source == "action result" {
			result.ValidationResults = finding
			result.Response = nil
			result.Raw = http.HandlerFunc(func(http.ResponseWriter, *http.Request) { raw++ })
		}
		return result, nil
	}, options)
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodPost, "/action", strings.NewReader(`{}`))
	r.Header.Set("X-Ignore-Warnings", profile.ignore)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	assertUnsupportedSeverityHTTPRefusal(t, w, severity, unsupportedSeverityEffects{source: source, actions: actions, raw: raw})
	_, result := actionHTTP(t, handler, "/action", `{}`)
	switch {
	case result.IsSuccess,
		len(result.Response) != 0 && string(result.Response) != "null":
		t.Fatalf("severity %d produced success: %+v", severity, result)
	}
}

type unsupportedSeverityEffects struct {
	source  string
	actions int
	raw     int
}

func assertUnsupportedSeverityHTTPRefusal(t *testing.T, w *httptest.ResponseRecorder, severity validation.Severity, effects unsupportedSeverityEffects) {
	t.Helper()
	switch {
	case effects.source == "validator" && effects.actions != 0,
		effects.raw != 0,
		w.Code < 400,
		strings.Contains(w.Body.String(), "secret"):
		t.Fatalf("severity %d failed open: actions=%d raw=%d code=%d body=%s", severity, effects.actions, effects.raw, w.Code, w.Body)
	}
}
