// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package arc_test

import (
	"net/http"
	"strings"
	"testing"

	arc "github.com/cratis/arc.go"
	"github.com/cratis/arc.go/availability"
	"github.com/cratis/arc.go/identity"
	"github.com/cratis/arc.go/queries"
)

// suspendedHarness suspends both queries, so any caller that reaches availability is told so; an
// unidentified caller must be refused for its identity first, on every path.
func suspendedHarness(t *testing.T) *callerHarness {
	t.Helper()
	memory := availability.NewInMemory()
	memory.Suspend("Fleet.builderModel.Mine")
	memory.Suspend("Fleet.builderModel.Watch")
	return newCallerHarnessWith(t, arc.Options{
		Namespace:     "Fleet",
		RequireTenant: true,
		Availability: &availability.Options{
			Definition:       availability.Definition{Parts: map[string][]availability.Expression{}},
			AudienceSource:   failingAudiences{},
			SuspensionSource: memory,
		},
	})
}

const invalidTenant = "bad\xfftenant"

func TestCallerIdentityIsCheckedBeforeTenancyAndAvailabilityOnEveryEarlyPath(t *testing.T) {
	t.Run("in-process perform", func(t *testing.T) {
		h := suspendedHarness(t)
		name := queries.FullyQualifiedQueryName(h.identity("Mine"))
		request := queries.NewRequest(queries.Arguments{}, queries.Parameters{})
		result, err := h.app.Queries().Perform(t.Context(), name, request)
		if err != nil || result.Details().Authorized || result.Details().AuthorizationFailureReason != "" || h.calls.Load() != 0 {
			t.Fatal("unidentified:", result.Details(), err)
		}
		identified := identity.WithPrincipal(t.Context(), identity.NewPrincipal(identity.PrincipalData{AuthenticationType: "test", Claims: []identity.Claim{{Type: "sub", Value: "u1"}, {Type: "preferred_username", Value: "ada"}}}))
		result, err = h.app.Queries().Perform(identified, name, request)
		if result.IsSuccess() || h.calls.Load() != 0 {
			t.Fatal("the gates must still apply to an identified caller:", result.Details(), err)
		}
	})
	t.Run("in-process observable open", func(t *testing.T) {
		h := suspendedHarness(t)
		pipeline, ok := h.app.Queries().(queries.ObservablePipeline)
		if !ok {
			t.Fatal("no observable pipeline")
		}
		observation, result, err := pipeline.Open(t.Context(), queries.FullyQualifiedQueryName(h.identity("Watch")), queries.NewRequest(queries.Arguments{}, queries.Parameters{}))
		if observation != nil || err != nil || result.Details().Authorized || result.Details().AuthorizationFailureReason != "" || h.calls.Load() != 0 {
			t.Fatal(observation, result.Details(), err)
		}
	})
	t.Run("HTTP", func(t *testing.T) {
		h := suspendedHarness(t)
		headers := http.Header{"X-Cratis-Tenant-Id": {invalidTenant}}
		if status, body := h.do(t, "GET", "/mine", "", headers); status != 403 || strings.Contains(body, "Suspended") || h.calls.Load() != 0 {
			t.Fatal(status, body)
		}
	})
	t.Run("direct SSE", func(t *testing.T) {
		h := suspendedHarness(t)
		if status, _ := h.sse(t, "/watch", http.Header{"X-Cratis-Tenant-Id": {invalidTenant}}); status != 403 || h.calls.Load() != 0 {
			t.Fatal(status, h.calls.Load())
		}
	})
	t.Run("direct WebSocket upgrade", func(t *testing.T) {
		h := suspendedHarness(t)
		_, response := openWireWS(t, h.server, "/watch", http.Header{"X-Cratis-Tenant-Id": {invalidTenant}})
		_ = response.Body.Close()
		if response.StatusCode != 403 || h.calls.Load() != 0 {
			t.Fatal(response.StatusCode, h.calls.Load())
		}
	})
	t.Run("SSE hub", func(t *testing.T) {
		h := suspendedHarness(t)
		c := openTestHub(t, h.server, nil)
		request := map[string]any{"queryName": h.identity("Watch"), "transferMode": "full"}
		c.control(t, "/subscribe", "q", 1, request, nil, 403)
		if message := readSSEResult(t, c.reader); message["type"] != "Unauthorized" || h.calls.Load() != 0 {
			t.Fatal(message)
		}
	})
	t.Run("WebSocket hub", func(t *testing.T) {
		h := suspendedHarness(t)
		client, response := openWireWS(t, h.server, wsHub, nil)
		if response.StatusCode != 101 {
			t.Fatal(response.StatusCode)
		}
		client.message(t)
		client.send(t, map[string]any{"type": "Subscribe", "queryId": "q", "payload": map[string]any{"queryName": h.identity("Watch"), "transferMode": "full"}})
		if message := client.message(t); message["type"] != "Unauthorized" || message["queryId"] != "q" || h.calls.Load() != 0 {
			t.Fatal(message)
		}
	})
}

func TestAnonymousSSEHubSubscribeIsUnauthorizedBeforeTenantAndRehearsalAndEchoesTheRevision(t *testing.T) {
	for _, tc := range []struct {
		name    string
		headers http.Header
	}{
		{"invalid tenant", http.Header{"X-Cratis-Tenant-Id": {invalidTenant}}},
		{"conflicting rehearsal", http.Header{"X-Cratis-Rehearsal": {"dev"}, "X-Cratis-Expected-Rehearsal": {"other"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := suspendedHarness(t)
			c := openTestHub(t, h.server, nil)
			request := map[string]any{"queryName": h.identity("Watch"), "transferMode": "full"}
			c.control(t, "/subscribe", "q", 7, request, tc.headers, 403)
			if tc.name == "invalid tenant" {
				return // no owner can be proven for an unresolvable tenant: refused 403, never 400
			}
			message := readSSEResult(t, c.reader)
			if message["type"] != "Unauthorized" || message["queryId"] != "q" || message["revision"] != float64(7) || h.calls.Load() != 0 {
				t.Fatal(message)
			}
		})
	}
}

func TestWebSocketHubUnauthorizedEchoesTheRevision(t *testing.T) {
	h := newCallerHarness(t)
	client, response := openWireWS(t, h.server, wsHub, nil)
	if response.StatusCode != 101 {
		t.Fatal(response.StatusCode)
	}
	client.message(t)
	client.send(t, map[string]any{"type": "Subscribe", "queryId": "q", "revision": 9, "payload": map[string]any{"queryName": h.identity("Watch"), "transferMode": "full"}})
	if message := client.message(t); message["type"] != "Unauthorized" || message["revision"] != float64(9) {
		t.Fatal(message)
	}
}
