package availability_test

import (
	"context"
	"errors"
	"testing"

	"github.com/cratis/arc.go/availability"
)

func decide(t *testing.T, gates []availability.Expression, environment availability.Environment) (availability.Decision, error) {
	t.Helper()
	return availability.Decide(context.Background(), availability.Part{Name: "A.Dock", Module: "A", Gates: gates}, environment)
}

func held(names ...string) func(context.Context) ([]string, error) {
	return func(context.Context) ([]string, error) { return append([]string{}, names...), nil }
}

func TestAudiencesThatCannotBeDecidedNeverOpenAGate(t *testing.T) {
	for _, gate := range []availability.Expression{availability.AvailableFor("Plus"), availability.AvailableNot("Trial")} {
		decision, err := decide(t, []availability.Expression{gate}, availability.Environment{Audiences: func(context.Context) ([]string, error) { return nil, nil }})
		if err != nil || decision.Available || decision.Reason() != availability.ReasonNotAvailable {
			t.Fatal(gate, decision, err)
		}
	}
}

func TestAnAudienceSourceThatFailsIsAFailureAndNotADenial(t *testing.T) {
	_, err := decide(t, []availability.Expression{availability.AvailableFor("Plus")}, availability.Environment{
		Audiences: func(context.Context) ([]string, error) { return nil, errors.New("down") },
	})
	var failure *availability.Failure
	if !errors.As(err, &failure) {
		t.Fatal(err)
	}
}

func TestBlocksThatRefertoEachOtherAreAFailure(t *testing.T) {
	_, err := decide(t, []availability.Expression{availability.AvailableWith("A")}, availability.Environment{Blocks: map[string]availability.Expression{
		"A": availability.AvailableWith("B"), "B": availability.AvailableWith("A"),
	}})
	var failure *availability.Failure
	if !errors.As(err, &failure) {
		t.Fatal(err)
	}
}

func TestStackedGatesAllHaveToHold(t *testing.T) {
	gates := []availability.Expression{availability.AvailableFor("Plus"), availability.AvailableNot("Trial")}
	for audiences, want := range map[string]bool{"Plus": true, "Plus,Trial": false, "Trial": false} {
		names := []string{}
		for _, name := range []string{"Plus", "Trial"} {
			if contains(audiences, name) {
				names = append(names, name)
			}
		}
		decision, err := decide(t, gates, availability.Environment{Audiences: held(names...)})
		if err != nil || decision.Available != want {
			t.Fatal(audiences, decision, err)
		}
	}
}

func contains(list, name string) bool {
	for i := 0; i+len(name) <= len(list); i++ {
		if list[i:i+len(name)] == name {
			return true
		}
	}
	return false
}

func TestAConditionReadsTheArgumentsAndAnAbsentValueDenies(t *testing.T) {
	gate := availability.AvailableWhen("arguments.vesselId", availability.Equal, "v1")
	for arguments, want := range map[string]bool{"v1": true, "v2": false} {
		decision, err := decide(t, []availability.Expression{gate}, availability.Environment{Ambient: map[string]any{"arguments": map[string]any{"vesselId": arguments}}})
		if err != nil || decision.Available != want {
			t.Fatal(arguments, decision, err)
		}
	}
	decision, _ := decide(t, []availability.Expression{gate}, availability.Environment{})
	if decision.Available {
		t.Fatal("an absent value opened the gate")
	}
}

func TestASuspendedPathCoversWholeSegmentsOnly(t *testing.T) {
	part := availability.Part{Name: "Fleet.Vessels.Dock.DockVessel", Module: "Fleet", Feature: "Vessels", Slice: "Dock"}
	for suspended, want := range map[string]bool{"Fleet/Vessels": true, "Fleet": true, "Fleet/Vess": false, "Fleet.Vessels.Dock.DockVessel": true} {
		decision, err := availability.Decide(context.Background(), part, availability.Environment{Suspended: []string{suspended}})
		if err != nil || decision.Suspended != want {
			t.Fatal(suspended, decision, err)
		}
	}
}
