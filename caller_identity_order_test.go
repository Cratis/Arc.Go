// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package arc_test

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	arc "github.com/cratis/arc.go"
	"github.com/cratis/arc.go/authentication"
	"github.com/cratis/arc.go/availability"
	"github.com/cratis/arc.go/metadata"
	"github.com/cratis/arc.go/queries"
)

func TestCallerIdentityDropsSpoofedKeysUnderBothSpellingsEvenWhenTheyCollide(t *testing.T) {
	for _, tc := range []struct{ name, method, path, body string }{
		{"get", "GET", "/mine?owner=a&OWNER=b&Who=x&WHO_NAME=y&Who_Name=z&search=s", ""},
		{"query body", "QUERY", "/mine", `{"arguments":{"owner":"a","OWNER":"b","Who":"x","who_NAME":"y","search":"s"}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newCallerHarness(t)
			status, body := h.do(t, tc.method, tc.path, tc.body, callerHeaders("u1", "ada", "n"))
			seen := h.seen.Load()
			if status != 200 || dataName(t, body) != "u1|ada" || seen == nil || len(seen.names) != 1 || seen.names[0] != "search" {
				t.Fatal(status, body, seen)
			}
		})
	}
}

func TestCallerIdentityRefusalPrecedesTenantSelectionButIdentifiedCallersStillGetIt(t *testing.T) {
	h := newCallerHarness(t)
	bad := http.Header{"X-Cratis-Tenant-Id": {"bad\xfftenant"}}
	status, body := h.do(t, "GET", "/mine", "", bad)
	if status != 403 || !strings.Contains(body, `"isAuthorized":false`) || h.calls.Load() != 0 {
		t.Fatal("an unidentified caller must be refused before tenant selection:", status, body)
	}
	identified := callerHeaders("u1", "ada", "n")
	identified.Set("X-Cratis-Tenant-Id", "bad\xfftenant")
	if status, body := h.do(t, "GET", "/mine", "", identified); status != 400 {
		t.Fatal("tenant selection must still be validated for an identified caller:", status, body)
	}
}

func TestCallerIdentityRefusalPrecedesAvailability(t *testing.T) {
	b, err := arc.NewBuilder(arc.Options{
		Namespace:      "Fleet",
		Authentication: []authentication.Handler{callerAuthentication()},
		Availability: &availability.Options{
			Definition:       availability.Definition{Parts: map[string][]availability.Expression{"Fleet.builderModel": {availability.AvailableFor("Plus")}, "Fleet.builderModel.Mine": {availability.AvailableFor("Plus")}}},
			AudienceSource:   failingAudiences{},
			SuspensionSource: availability.NewInMemory(),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := queries.Register[builderModel](b, "Mine", queries.Function(func(context.Context, callerArguments) (builderModel, error) { return builderModel{}, nil }), queries.WithPath[callerArguments]("/mine"), queries.WithAuthorization[callerArguments](metadata.Authorization{AllowAnonymous: true})); err != nil {
		t.Fatal(err)
	}
	a, server := startSSEServer(t, b, false)
	h := &callerHarness{server: server, app: a}
	if status, body := h.do(t, "GET", "/mine", "", callerHeaders("u1", "ada", "n")); status != 503 {
		t.Fatal("the gate must apply to an identified caller (retryable):", status, body)
	}
	if status, body := h.do(t, "GET", "/mine", "", nil); status != 403 || !strings.Contains(body, `"isAuthorized":false`) {
		t.Fatal("an unidentified caller must be refused, not told to retry:", status, body)
	}
}

func TestCallerIdentityHubSubscriptionsDoNotCountSpoofedKeysTowardTheArgumentLimit(t *testing.T) {
	h := newCallerHarness(t)
	over := map[string]any{"search": "s"}
	for i := range 200 {
		over[fmt.Sprintf("extra%d", i)] = "x"
	}
	headers := callerHeaders("u1", "ada", "n")

	t.Run("SSE hub", func(t *testing.T) {
		c := openTestHub(t, h.server, headers)
		c.control(t, "/subscribe", hubTestControl{queryID: "over", revision: 1, request: map[string]any{"queryName": h.identity("Watch"), "transferMode": "full", "arguments": over}, headers: headers, status: 400})
		small := spoofedArguments()
		c.control(t, "/subscribe", hubTestControl{queryID: "ok", revision: 1, request: map[string]any{"queryName": h.identity("Watch"), "transferMode": "full", "arguments": small}, headers: headers, status: 200})
		message := readSSEResult(t, c.reader)
		if message["type"] != "QueryResult" || !strings.Contains(toJSON(t, message), `"name":"u1|ada"`) {
			t.Fatal(message)
		}
	})
	t.Run("WebSocket hub", func(t *testing.T) {
		client, response := openWireWS(t, h.server, wsHub, headers)
		if response.StatusCode != 101 {
			t.Fatal(response.StatusCode)
		}
		client.message(t)
		small := spoofedArguments()
		client.send(t, map[string]any{"type": "Subscribe", "queryId": "ok", "payload": map[string]any{"queryName": h.identity("Watch"), "transferMode": "full", "arguments": small}})
		if message := client.message(t); message["type"] != "QueryResult" || !strings.Contains(toJSON(t, message), `"name":"u1|ada"`) {
			t.Fatal(message)
		}
	})
}

func TestCallerIdentityHubRefusesBeforeTheArgumentLimitForAnUnidentifiedCaller(t *testing.T) {
	h := newCallerHarness(t)
	over := map[string]any{}
	for i := range 200 {
		over[fmt.Sprintf("extra%d", i)] = "x"
	}
	request := map[string]any{"queryName": h.identity("Watch"), "transferMode": "full", "arguments": over}
	c := openTestHub(t, h.server, nil)
	c.control(t, "/subscribe", hubTestControl{queryID: "q", revision: 1, request: request, status: 403})
	if message := readSSEResult(t, c.reader); message["type"] != "Unauthorized" || h.calls.Load() != 0 {
		t.Fatal(message, h.calls.Load())
	}
	client, response := openWireWS(t, h.server, wsHub, nil)
	if response.StatusCode != 101 {
		t.Fatal(response.StatusCode)
	}
	client.message(t)
	client.send(t, map[string]any{"type": "Subscribe", "queryId": "q", "payload": request})
	if message := client.message(t); message["type"] != "Unauthorized" || message["queryId"] != "q" || h.calls.Load() != 0 {
		t.Fatal(message, h.calls.Load())
	}
}

// spoofedArguments carries one ordinary argument and 150 case-variants of the identity parameter
// names: over the hub's 128-argument limit (about 160), but all of them dropped before it is applied.
func spoofedArguments() map[string]any {
	arguments := map[string]any{"search": "s"}
	for _, name := range []string{"who_name", "owner"} {
		for mask := 0; mask < 1<<len(name); mask++ {
			variant := []byte(name)
			for i := range variant {
				if mask&(1<<i) != 0 && variant[i] >= 'a' && variant[i] <= 'z' {
					variant[i] -= 'a' - 'A'
				}
			}
			arguments[string(variant)] = "evil"
		}
	}
	return arguments
}
