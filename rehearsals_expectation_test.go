// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package arc_test

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	arc "github.com/cratis/arc.go"
	"github.com/cratis/arc.go/auditing"
	"github.com/cratis/arc.go/authentication"
	"github.com/cratis/arc.go/commands"
	"github.com/cratis/arc.go/correlation"
	"github.com/cratis/arc.go/observable"
	"github.com/cratis/arc.go/rehearsals"
)

const expectedRehearsalHeader = "x-cratis-expected-rehearsal"
const expectationCorrelation = "c37b5ab5-7a22-46ad-b617-a785d1e0a477"

type rehearsalExpectationCase struct {
	name        string
	selected    string
	expected    []string
	production  bool
	status      int
	effective   string
	auditAction auditing.Action
}

func TestRehearsalExpectation(t *testing.T) {
	for _, tc := range []rehearsalExpectationCase{
		{name: "no claim", selected: "Staging", status: http.StatusOK, effective: "Staging", auditAction: auditing.NonDefaultContextAccepted},
		{name: "rehearsal matches regardless of case and whitespace", selected: "staging", expected: []string{" \tsTaGiNg\t "}, status: http.StatusOK, effective: "Staging", auditAction: auditing.NonDefaultContextAccepted},
		{name: "production matches", expected: []string{"production"}, status: http.StatusOK, effective: "production"},
		{name: "different rehearsal", selected: "Staging", expected: []string{"Trial"}, status: http.StatusConflict, effective: "Staging"},
		{name: "expects production in a rehearsal", selected: "Staging", expected: []string{"production"}, status: http.StatusConflict, effective: "Staging"},
		{name: "expecting a rehearsal never selects it", expected: []string{"Staging"}, status: http.StatusConflict, effective: "production"},
		{name: "empty value", expected: []string{""}, status: http.StatusConflict, effective: "production"},
		{name: "only whitespace", expected: []string{" \t "}, status: http.StatusConflict, effective: "production"},
		{name: "same rehearsal sent twice", selected: "Staging", expected: []string{"Staging", "Staging"}, status: http.StatusConflict, effective: "Staging"},
		{name: "refused rehearsal takes precedence", selected: "Staging", expected: []string{"Trial"}, production: true, status: http.StatusForbidden, auditAction: auditing.RehearsalSelectionRefused},
	} {
		t.Run(tc.name, func(t *testing.T) {
			audit := &recordedAudit{}
			var handledIn []string
			a := startRehearsalExpectationApp(t, tc.production, audit, &handledIn)

			headers := []string{correlation.DefaultHeader, expectationCorrelation}
			if tc.selected != "" {
				headers = append(headers, rehearsals.Header, tc.selected)
			}
			for _, value := range tc.expected {
				headers = append(headers, expectedRehearsalHeader, value)
			}
			w := send(a, http.MethodPost, "/dock", &rehearser, headers...)
			assertRehearsalExpectationHandled(t, tc, handledIn)
			assertRehearsalExpectationAudit(t, audit, tc.auditAction)
			assertRehearsalExpectationHTTP(t, w, tc)
		})
	}
}

func startRehearsalExpectationApp(t *testing.T, production bool, audit *recordedAudit, handledIn *[]string) *arc.Application {
	t.Helper()
	options := arc.Options{Environment: "Development", Authentication: []authentication.Handler{authentication.HostPrincipal()}, Audit: audit}
	if production {
		options.Environment = "Production"
	}
	b, err := arc.NewBuilder(options)
	if err != nil {
		t.Fatal(err)
	}
	if err := b.WithRehearsal(rehearsals.Definition{Name: "Staging"}); err != nil {
		t.Fatal(err)
	}
	if err := commands.Register[dockVessel](b, commands.Invoke(func(ctx context.Context, _ *commands.Invocation, _ dockVessel) (string, error) {
		rehearsal := rehearsals.FromContext(ctx)
		name := string(rehearsal.Name())
		if rehearsal.IsProduction() {
			name = "production"
		}
		*handledIn = append(*handledIn, name)
		return "docked", nil
	}), commands.WithPath[dockVessel]("/dock")); err != nil {
		t.Fatal(err)
	}
	a, err := buildStarted(t, b)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func assertRehearsalExpectationHandled(t *testing.T, tc rehearsalExpectationCase, handledIn []string) {
	t.Helper()
	var wantHandled []string
	if tc.status == http.StatusOK {
		wantHandled = []string{tc.effective}
	}
	if !slices.Equal(handledIn, wantHandled) {
		t.Errorf("command ran in %v, want %v", handledIn, wantHandled)
	}
}

func assertRehearsalExpectationAudit(t *testing.T, audit *recordedAudit, action auditing.Action) {
	t.Helper()
	var wantAudit []auditing.Action
	if action != 0 {
		wantAudit = []auditing.Action{action}
	}
	if actions := audit.actions(); !slices.Equal(actions, wantAudit) {
		t.Errorf("audit actions = %v, want %v", actions, wantAudit)
	}
}

func assertRehearsalExpectationHTTP(t *testing.T, w *httptest.ResponseRecorder, tc rehearsalExpectationCase) {
	t.Helper()
	if w.Code != tc.status {
		t.Fatalf("status = %d, want %d: %s", w.Code, tc.status, w.Body.String())
	}
	if tc.status != http.StatusOK {
		want := map[string]string{"refusal": "switching-not-allowed"}
		if tc.status == http.StatusConflict {
			want = map[string]string{"refusal": "rehearsal-mismatch", "effective": tc.effective}
		}
		assertExpectationRefusal(t, w.Header(), json.NewDecoder(w.Body), want)
	}
}

func TestRehearsalExpectationRefusesStreamsBeforeOpening(t *testing.T) {
	b, err := arc.NewBuilder(arc.Options{})
	if err != nil {
		t.Fatal(err)
	}
	state, err := observable.NewState(builderModel{Name: "first"}, observable.SubjectOptions[builderModel]{})
	if err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	registerHubState(t, b, state, &calls)
	_, server := startSSEServer(t, b, false)
	for _, tc := range []struct {
		name, path string
		websocket  bool
	}{
		{"hub WebSocket", wsHub, true},
		{"direct WebSocket", "/observe", true},
		{"hub SSE", sseHub, false},
		{"direct SSE", "/observe", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			headers := make(http.Header)
			headers.Set(expectedRehearsalHeader, "Staging")
			headers.Set(correlation.DefaultHeader, expectationCorrelation)
			var response *http.Response
			if tc.websocket {
				_, response = openWireWS(t, server, tc.path, headers)
			} else {
				ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
				defer cancel()
				request := newRehearsalExpectationSSERequest(t, ctx, server.URL+tc.path, headers)
				var err error
				response, err = server.Client().Do(request)
				if err != nil {
					t.Fatal(err)
				}
			}
			defer func() { _ = response.Body.Close() }()
			assertRehearsalExpectationHandshake(t, response, tc.path)
		})
	}
	if calls.Load() != 0 {
		t.Errorf("observable source opened %d times, want none", calls.Load())
	}
}

func newRehearsalExpectationSSERequest(t *testing.T, ctx context.Context, url string, headers http.Header) *http.Request {
	t.Helper()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header = headers
	request.Header.Set("Accept", "text/event-stream")
	return request
}

func assertRehearsalExpectationHandshake(t *testing.T, response *http.Response, path string) {
	t.Helper()
	if response.StatusCode != http.StatusConflict {
		t.Fatalf("handshake status = %d, want 409", response.StatusCode)
	}
	assertExpectationRefusal(t, response.Header, json.NewDecoder(response.Body), map[string]string{"refusal": "rehearsal-mismatch", "effective": "production"})
	if path != "/observe" && response.Header.Get("Cache-Control") != "no-store, private" {
		t.Errorf("hub refusal Cache-Control = %q, want no-store, private", response.Header.Get("Cache-Control"))
	}
}

func assertExpectationRefusal(t *testing.T, header http.Header, body *json.Decoder, want map[string]string) {
	t.Helper()
	var got map[string]string
	if err := body.Decode(&got); err != nil || !maps.Equal(got, want) {
		t.Errorf("refusal = %v, want %v: %v", got, want, err)
	}
	if got := header.Get("Content-Type"); got != "application/json; charset=utf-8" {
		t.Errorf("refusal Content-Type = %q, want application/json; charset=utf-8", got)
	}
	if got := header.Get(correlation.DefaultHeader); got != expectationCorrelation {
		t.Errorf("refusal correlation = %q, want %q", got, expectationCorrelation)
	}
}
