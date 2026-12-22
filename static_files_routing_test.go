// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package arc_test

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	arc "github.com/cratis/arc.go"
	"github.com/cratis/arc.go/authentication"
	"github.com/cratis/arc.go/authorization"
	"github.com/cratis/arc.go/metadata"
	"github.com/cratis/arc.go/queries"
)

func TestStaticSiteNarrowEligibilityAndMethodsDoNotOpenFiles(t *testing.T) {
	tracked := &staticWitnessFS{base: embeddedStaticSite(t)}
	host := newStaticSiteHost(t, tracked, arc.Options{}, nil)
	for _, target := range []string{"/assets/app.js", "/", "/app/tasks"} {
		for _, method := range []string{"POST", "QUERY", "OPTIONS", "DELETE"} {
			reply := host.request(t, method, target)
			assertStaticSiteReply(t, reply, 405)
			if reply.header.Get("Allow") != "GET, HEAD" {
				t.Fatal(method, target, reply.header)
			}
		}
	}
	for _, target := range []string{"/app/missing.js", "/unrelated", "/other.html", "/app/tasks.v1", "/assets", "/assets/", "/app/", "/assets/.secret", "/assets/private/.secret", "/api", "/api/unknown", "/API/unknown"} {
		for _, method := range []string{"GET", "POST"} {
			assertStaticSiteReply(t, host.request(t, method, target), 404)
		}
	}
	switch names, closes := tracked.snapshot(); {
	case len(names) != 0, closes != 0:
		t.Fatalf("ineligible/method rejection touched FS: %v %d", names, closes)
	}
}

func registerStaticSiteQuery(t *testing.T, builder *arc.Builder, name, target string, declaration metadata.Authorization, callback func(context.Context, queries.NoArguments) (siteMessage, error)) {
	t.Helper()
	if err := queries.Register[siteMessage](builder, name, queries.Function(callback),
		queries.WithPath[queries.NoArguments](target), queries.WithAuthorization[queries.NoArguments](declaration)); err != nil {
		t.Fatal(err)
	}
}

type staticSiteQueryCase struct {
	method, target string
	status         int
}

func TestStaticSiteArcQuerySuccessRedactedFailureDenialAnd405BypassSiteCallback(t *testing.T) {
	tracked := &staticWitnessFS{base: embeddedStaticSite(t)}
	host := newStaticSiteHost(t, tracked, arc.Options{}, func(builder *arc.Builder) {
		for i, target := range []string{"/api/site-message", "/assets/app.js", "/app/tasks"} {
			registerStaticSiteQuery(t, builder, "Success"+strconv.Itoa(i), target, metadata.Authorization{AllowAnonymous: true},
				func(context.Context, queries.NoArguments) (siteMessage, error) {
					return siteMessage{Message: "Arc query"}, nil
				})
		}
		registerStaticSiteQuery(t, builder, "Failed", "/assets/failed.js", metadata.Authorization{AllowAnonymous: true},
			func(context.Context, queries.NoArguments) (siteMessage, error) {
				return siteMessage{}, errors.New("private failure")
			})
		registerStaticSiteQuery(t, builder, "Denied", "/assets/denied.js", metadata.Authorization{},
			func(context.Context, queries.NoArguments) (siteMessage, error) {
				return siteMessage{Message: "must not execute"}, nil
			})
	})
	for _, tc := range []staticSiteQueryCase{
		{"GET", "/api/site-message", 200}, {"QUERY", "/api/site-message", 200},
		{"GET", "/assets/app.js", 200}, {"HEAD", "/assets/app.js", 200}, {"QUERY", "/assets/app.js", 200},
		{"GET", "/app/tasks", 200}, {"GET", "/assets/failed.js", 500}, {"GET", "/assets/denied.js", 403},
		{"POST", "/assets/app.js", 405}, {"OPTIONS", "/assets/app.js", 405}, {"DELETE", "/assets/app.js", 405},
	} {
		assertStaticQueryBypassesSite(t, host, tc)
	}
	if host.entered.Load() != 0 {
		t.Fatal("Arc route entered the site callback", host.entered.Load())
	}
	if names, _ := tracked.snapshot(); len(names) != 0 {
		t.Fatal("Arc route accessed FS", names)
	}
}

func assertStaticQueryBypassesSite(t *testing.T, host *staticSiteHost, tc staticSiteQueryCase) {
	t.Helper()
	reply := host.request(t, tc.method, tc.target)
	wantCache := ""
	if tc.method == "QUERY" {
		wantCache = "no-store" // Native Arc QUERY behavior, not the site's header.
	}
	switch {
	case reply.status != tc.status, reply.readErr != nil, reply.header.Get("Cache-Control") != wantCache, reply.exposesSiteContent():
		t.Fatalf("%+v: %+v", tc, reply)
	}
	if tc.expectsQueryBody() && !strings.Contains(reply.body, "Arc query") {
		t.Fatal("query did not execute", reply.body)
	}
	if tc.status == 405 && reply.header.Get("Allow") != "GET, HEAD, QUERY" {
		t.Fatal(reply.header)
	}
}

func (tc staticSiteQueryCase) expectsQueryBody() bool {
	return tc.method == "GET" && tc.status == 200
}

func TestStaticSiteReservedMappedUnmappedDisabledAndMixedCaseBypassSiteCallback(t *testing.T) {
	for _, development := range []bool{false, true} {
		for _, disabled := range []bool{false, true} {
			t.Run(strconv.FormatBool(development)+"/disabled="+strconv.FormatBool(disabled), func(t *testing.T) {
				assertReservedStaticPathsBypassSite(t, development, disabled)
			})
		}
	}
}

func assertReservedStaticPathsBypassSite(t *testing.T, development, disabled bool) {
	t.Helper()
	options := arc.Options{}
	if development {
		options.Environment = "Development"
	}
	if disabled {
		enabled := false
		options.Introspection.Enabled = &enabled
	}
	tracked := &staticWitnessFS{base: embeddedStaticSite(t)}
	host := newStaticSiteHost(t, tracked, options, nil)
	assertStaticReservedReplies(t, host, development && !disabled)
	if host.entered.Load() != 0 {
		t.Fatal("reserved path entered site callback")
	}
	if names, _ := tracked.snapshot(); len(names) != 0 {
		t.Fatal(names)
	}
}

func assertStaticReservedReplies(t *testing.T, host *staticSiteHost, introspection bool) {
	t.Helper()
	for _, target := range []string{"/.cratis/me", "/.cratis/commands", "/.cratis/queries", "/.cratis/unknown", "/.CRATIS/me", "/.CrAtIs/unknown", "/.cratis"} {
		reply := host.request(t, "GET", target)
		want := staticReservedStatus(target, introspection)
		switch {
		case reply.status != want, reply.readErr != nil, strings.Contains(reply.body, "Arc static shell"), reply.header.Get("Cache-Control") == "no-store":
			t.Fatal(target, reply)
		}
	}
}

func staticReservedStatus(target string, introspection bool) int {
	switch target {
	case "/.cratis/me":
		return 401
	case "/.cratis/commands", "/.cratis/queries":
		if introspection {
			return 200
		}
	}
	return 404
}

func TestStaticSiteCanonicalRejectionsNeverAccessOutsideOrInsideFS(t *testing.T) {
	tracked := &staticWitnessFS{base: embeddedStaticSite(t)}
	host := newStaticSiteHost(t, tracked, arc.Options{}, nil)
	for _, target := range []string{"/assets/../index.html", "/assets/./app.js", "//assets/app.js", "/assets//app.js", "/assets/..\\outside.js", "/assets/%2e%2e/outside.js", "/assets/%2Foutside.js", "/assets/%5coutside.js", "/assets/%61pp.js", "/assets/%252e%252e/outside.js", "/assets/%252Foutside.js"} {
		t.Run(target, func(t *testing.T) {
			reply := host.request(t, "GET", target)
			want := 400 // Existing Arc canonical-path rejection is authoritative.
			if strings.Contains(target, "%25") {
				want = 404 // Never double-unescape the residual percent spelling.
			}
			switch {
			case reply.status != want, reply.readErr != nil, reply.header.Get("Location") != "", strings.Contains(reply.body, "Arc static shell"):
				t.Fatal(reply)
			}
		})
	}
	switch names, closes := tracked.snapshot(); {
	case len(names) != 0, closes != 0:
		t.Fatalf("unsafe path opened FS names=%v closed=%d", names, closes)
	}
}

func TestStaticSiteAnonymousPublicContentTerminalCredentialsAndNoImplicitRawAuthorization(t *testing.T) {
	fallback := metadata.Authorization{Requirements: []metadata.AuthorizationRequirement{{Roles: []string{"SiteReader"}}}}
	tracked := &staticWitnessFS{base: embeddedStaticSite(t)}
	var rescueCalls atomic.Int64
	host := newStaticSiteHost(t, tracked, arc.Options{
		Authorization: authorization.Options{Fallback: &fallback},
		Authentication: []authentication.Handler{
			authentication.HandlerFunc(func(_ context.Context, request *http.Request) (authentication.Result, error) {
				if request.Header.Get("Authorization") != "" {
					return authentication.Failed("private failure"), nil
				}
				return authentication.Anonymous(), nil
			}),
			authentication.HandlerFunc(func(context.Context, *http.Request) (authentication.Result, error) {
				rescueCalls.Add(1)
				return authentication.Anonymous(), nil
			}),
		},
	}, func(builder *arc.Builder) {
		registerStaticSiteQuery(t, builder, "Private", "/api/private", metadata.Authorization{},
			func(context.Context, queries.NoArguments) (siteMessage, error) {
				return siteMessage{}, errors.New("must not execute")
			})
	})
	assertStaticSiteReply(t, host.request(t, "GET", "/assets/site.css"), 200)
	before := host.entered.Load()
	namesBefore, _ := tracked.snapshot()
	rescuesBefore := rescueCalls.Load()
	reply := host.request(t, "GET", "/assets/site.css", http.Header{"Authorization": {"invalid test credentials"}})
	switch {
	case reply.status != 401, reply.readErr != nil, reply.body != "", reply.header.Get("Cache-Control") == "no-store", host.entered.Load() != before, rescueCalls.Load() != rescuesBefore:
		t.Fatal("terminal rejection reached site or rescue", reply)
	}
	if names, _ := tracked.snapshot(); !slices.Equal(names, namesBefore) {
		t.Fatal("credential rejection touched FS", names)
	}
	reply = host.request(t, "GET", "/api/private")
	switch {
	case reply.status != 403, reply.header.Get("Cache-Control") == "no-store", host.entered.Load() != before:
		t.Fatal("query authorization/cache isolation", reply)
	}
}
