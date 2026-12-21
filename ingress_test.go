// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package arc_test

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	arc "github.com/cratis/arc.go"
	"github.com/cratis/arc.go/authentication"
	"github.com/cratis/arc.go/commands"
	"github.com/cratis/arc.go/identity"
	"github.com/cratis/arc.go/queries"
	"github.com/cratis/arc.go/rehearsals"
)

func TestTerminalCredentialsAndCorrelation(t *testing.T) {
	b, err := arc.NewBuilder(arc.Options{Authentication: []authentication.Handler{authentication.HandlerFunc(func(context.Context, *http.Request) (authentication.Result, error) {
		return authentication.Failed("SECRET"), nil
	}), authentication.HandlerFunc(func(context.Context, *http.Request) (authentication.Result, error) {
		t.Fatal("nonterminal credentials")
		return authentication.Anonymous(), nil
	})}})
	if err != nil {
		t.Fatal(err)
	}
	if err := commands.Register[builderCommand](b); err != nil {
		t.Fatal(err)
	}
	a, err := buildStarted(t, b)
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("POST", "/api/builder-command", strings.NewReader("{}"))
	r.Header["x-correlation-id"] = []string{"12345678-1234-1234-1234-123456789abc"}
	w := httptest.NewRecorder()
	a.ServeHTTP(w, r)
	switch {
	case w.Code != 401, !strings.Contains(w.Body.String(), w.Header().Get("X-Correlation-ID")), strings.Contains(w.Body.String(), "SECRET"):
		t.Fatal(w.Code, w.Body.String(), w.Header())
	}
	// Trusted ambient principals are ignored without an explicitly registered adapter.
	r = httptest.NewRequest("GET", "/.cratis/me", nil).WithContext(identity.WithPrincipal(t.Context(), identity.System()))
	w = httptest.NewRecorder()
	a.ServeHTTP(w, r)
	if w.Code != 401 || w.Body.Len() != 0 {
		t.Fatal(w.Code, w.Body.String())
	}
}

type unavailableRehearsalPolicy struct{ rehearsals.Policy }

func (unavailableRehearsalPolicy) AccessTo(context.Context, identity.Principal, rehearsals.Definition) (rehearsals.Access, error) {
	return rehearsals.AccessForbidden, errors.New("SECRET policy failure")
}

func TestIngressSetupFailureDoesNotDispatch(t *testing.T) {
	for _, tc := range []struct {
		name         string
		options      arc.Options
		selection    string
		wantEnvelope bool
	}{
		{"receipt clock panics", arc.Options{Clock: func() time.Time { panic("SECRET clock failure") }}, "", false},
		{"rehearsal policy fails", arc.Options{
			Switching:       rehearsals.SwitchingOptions{AllowRehearsalSwitching: true},
			SwitchingPolicy: unavailableRehearsalPolicy{},
		}, "Staging", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := startIngressSetupFailureApp(t, tc.options)
			r := httptest.NewRequest("GET", "/query", nil)
			if tc.selection != "" {
				r.Header.Set(rehearsals.Header, tc.selection)
			}
			w := httptest.NewRecorder()
			a.ServeHTTP(w, r)
			switch {
			case w.Code != http.StatusInternalServerError, (w.Body.Len() != 0) != tc.wantEnvelope, strings.Contains(w.Body.String(), "SECRET"):
				t.Fatal(w.Code, w.Body.String())
			}
		})
	}
}

func startIngressSetupFailureApp(t *testing.T, options arc.Options) *arc.Application {
	t.Helper()
	b, err := arc.NewBuilder(options)
	if err != nil {
		t.Fatal(err)
	}
	if err := b.WithRehearsal(rehearsals.Definition{Name: "Staging"}); err != nil {
		t.Fatal(err)
	}
	if err := queries.Register[builderModel](b, "All", queries.Function(func(context.Context, queries.NoArguments) ([]builderModel, error) {
		t.Fatal("ingress failure dispatched the query")
		return nil, nil
	}), queries.WithPath[queries.NoArguments]("/query")); err != nil {
		t.Fatal(err)
	}
	a, err := buildStarted(t, b)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

type interruptedIngressWriter struct {
	*httptest.ResponseRecorder
	writes int
}

func (w *interruptedIngressWriter) Write([]byte) (int, error) {
	w.writes++
	return 0, errors.New("publication interrupted")
}

func TestIngressPublicationDoesNotRetryInterruptedWrite(t *testing.T) {
	b, err := arc.NewBuilder(arc.Options{Logger: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	if err := queries.Register[builderModel](b, "All", queries.Function(func(context.Context, queries.NoArguments) ([]builderModel, error) {
		return nil, nil
	}), queries.WithPath[queries.NoArguments]("/query")); err != nil {
		t.Fatal(err)
	}
	a, err := buildStarted(t, b)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		method string
		writes int
	}{
		{"GET", 1},
		{"HEAD", 0},
	} {
		t.Run(tc.method, func(t *testing.T) {
			w := &interruptedIngressWriter{ResponseRecorder: httptest.NewRecorder()}
			a.ServeHTTP(w, httptest.NewRequest(tc.method, "/query", nil))
			switch {
			case w.Code != http.StatusOK, w.writes != tc.writes, w.Header().Get("Content-Length") == "":
				t.Fatal(w.Code, w.writes, w.Header())
			}
		})
	}
}
