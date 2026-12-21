package arc_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"

	arc "github.com/cratis/arc.go"
	"github.com/cratis/arc.go/availability"
	"github.com/cratis/arc.go/commands"
)

type dockVessel struct {
	VesselID string `json:"vesselId"`
}

type payInvoice struct{}

type failingAudiences struct{}

func (failingAudiences) Grants(context.Context, availability.Subject) ([]string, error) {
	return nil, errors.New("the audience store is down")
}

func availableApp(t *testing.T, memory *availability.InMemory, audiences availability.AudienceSource) *arc.Application {
	t.Helper()
	b, err := arc.NewBuilder(arc.Options{
		Namespace: "Fleet.Vessels",
		Availability: &availability.Options{
			Definition: availability.Definition{
				Blocks: map[string]availability.Expression{"Paid": availability.AvailableFor("Plus", "Admin")},
				Parts: map[string][]availability.Expression{
					"Fleet.Vessels.dockVessel": {availability.AvailableFor("Plus")},
					"Fleet.Vessels.payInvoice": {availability.AvailableWith("Paid")},
				},
			},
			AudienceSource:   audiences,
			SuspensionSource: memory,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := commands.Register[dockVessel](b, commands.Invoke(func(context.Context, *commands.Invocation, dockVessel) (string, error) { return "docked", nil }), commands.WithPath[dockVessel]("/dock")); err != nil {
		t.Fatal(err)
	}
	if err := commands.Register[payInvoice](b, commands.Invoke(func(context.Context, *commands.Invocation, payInvoice) (string, error) { return "paid", nil }), commands.WithPath[payInvoice]("/pay")); err != nil {
		t.Fatal(err)
	}
	a, err := buildStarted(t, b)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func post(a *arc.Application, path string) (int, map[string]any) {
	r := httptest.NewRequest("POST", path, strings.NewReader(`{"vesselId":"v1"}`))
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	a.ServeHTTP(w, r)
	var body map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &body)
	return w.Code, body
}

func TestAvailabilityRefusesWhatIsNotOfferedAndOpensWhenGranted(t *testing.T) {
	memory := availability.NewInMemory()
	a := availableApp(t, memory, memory)

	status, body := post(a, "/dock")
	assertAvailabilityDockRefusal(t, status, body)
	memory.GrantToSystem("Plus")
	if status, body = post(a, "/dock"); status != 200 || body["isSuccess"] != true {
		t.Fatal(status, body)
	}
}

func assertAvailabilityDockRefusal(t *testing.T, status int, body map[string]any) {
	t.Helper()
	if status != 403 || body["isAuthorized"] != false {
		t.Fatal(status, body)
	}
	if body["authorizationFailureReason"] != "NotAvailable" {
		t.Fatal(status, body)
	}
}

func TestAvailabilitySuspendedWinsOverGatesAndNamedBlocksAreDecided(t *testing.T) {
	memory := availability.NewInMemory()
	a := availableApp(t, memory, memory)
	if status, _ := post(a, "/pay"); status != 403 {
		t.Fatal(status)
	}
	memory.GrantToSystem("Admin")
	if status, _ := post(a, "/pay"); status != 200 {
		t.Fatal(status)
	}
	memory.Suspend("Fleet.Vessels.payInvoice")
	if status, body := post(a, "/pay"); status != 403 || body["authorizationFailureReason"] != "Suspended" {
		t.Fatal(status, body)
	}
	memory.Resume("Fleet.Vessels.payInvoice")
	if status, _ := post(a, "/pay"); status != 200 {
		t.Fatal(status)
	}
}

func TestAvailabilityThatCannotBeDecidedIsRetryableAndNeverADenial(t *testing.T) {
	memory := availability.NewInMemory()
	a := availableApp(t, memory, failingAudiences{})
	status, body := post(a, "/dock")
	assertAvailabilityRetryableResponse(t, status, body)
}

func assertAvailabilityRetryableResponse(t *testing.T, status int, body map[string]any) {
	t.Helper()
	if status != 503 || body["isRetryable"] != true {
		t.Fatal(status, body)
	}
	if body["isAuthorized"] != true || body["isSuccess"] != false {
		t.Fatal(status, body)
	}
}

func TestAvailabilityEndpointListsWhatIsNotAvailableAndFollowsTheAudiences(t *testing.T) {
	memory := availability.NewInMemory()
	a := availableApp(t, memory, memory)
	ask := func() []string {
		w := httptest.NewRecorder()
		a.ServeHTTP(w, httptest.NewRequest("GET", availability.Path+"?waitForFirstResult=true", nil))
		if w.Code != 200 {
			t.Fatal(w.Code, w.Body.String())
		}
		var envelope struct {
			Data availability.AvailableParts `json:"data"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &envelope); err != nil {
			t.Fatal(err, w.Body.String())
		}
		names := []string{}
		for _, part := range envelope.Data.Unavailable {
			names = append(names, part.Name+":"+part.Reason)
		}
		return names
	}
	if got := strings.Join(ask(), ","); got != "Fleet.Vessels.dockVessel:NotAvailable,Fleet.Vessels.payInvoice:NotAvailable" {
		t.Fatal(got)
	}
	memory.GrantToSystem("Plus")
	if got := ask(); len(got) != 0 {
		t.Fatal(got)
	}
}

func TestAvailabilityTreeNamesEveryPartAsTheServerReportsIt(t *testing.T) {
	memory := availability.NewInMemory()
	a := availableApp(t, memory, memory)
	tree, err := a.Availability().Tree()
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"export const availability = {", "dockVessel: 'Fleet.Vessels.dockVessel'", "payInvoice: 'Fleet.Vessels.payInvoice'", "} as const;"} {
		if !strings.Contains(tree, want) {
			t.Fatalf("missing %q in\n%s", want, tree)
		}
	}
	if strings.Contains(tree, "AvailableParts") {
		t.Fatal("the availability query lists itself:\n" + tree)
	}
}

func TestAnApplicationWithoutAvailabilityOffersEverything(t *testing.T) {
	b, err := arc.NewBuilder(arc.Options{Namespace: "Fleet.Vessels"})
	if err != nil {
		t.Fatal(err)
	}
	if err := commands.Register[dockVessel](b, commands.Invoke(func(context.Context, *commands.Invocation, dockVessel) (string, error) { return "docked", nil }), commands.WithPath[dockVessel]("/dock")); err != nil {
		t.Fatal(err)
	}
	a, err := buildStarted(t, b)
	if err != nil {
		t.Fatal(err)
	}
	if a.Availability() != nil {
		t.Fatal("availability is on")
	}
	if status, _ := post(a, "/dock"); status != 200 {
		t.Fatal(status)
	}
	w := httptest.NewRecorder()
	a.ServeHTTP(w, httptest.NewRequest("GET", availability.Path, nil))
	if w.Code != 404 {
		t.Fatal(w.Code)
	}
}
