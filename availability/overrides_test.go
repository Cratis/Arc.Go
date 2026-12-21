// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package availability_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/cratis/arc.go/availability"
	"github.com/cratis/arc.go/rehearsals"
)

// The published v1 vector, shared by every Arc and by Lens.
func publishedManifest() availability.OverrideManifest {
	return availability.NewOverrideManifest([]string{"Preview", "Plus"}, []string{"Fleet/Billing", "Fleet", "Fleet"})
}

func TestThePublishedOverrideVector(t *testing.T) {
	manifest := publishedManifest()
	if !slices.Equal(manifest.Entries, []string{"audience:Plus", "audience:Preview", "part:Fleet", "part:Fleet/Billing"}) || manifest.Version != "69cd5d8b63aa83f5" {
		t.Fatal(manifest)
	}
	text := availability.EncodeOverrides(manifest, map[string]availability.Switch{"audience:Plus": availability.SwitchOn, "part:Fleet/Billing": availability.SwitchOff})
	if text != "v1.69cd5d8b63aa83f5.gQ" {
		t.Fatal(text)
	}
	overrides, err := availability.DecodeOverrides(text, manifest)
	switch {
	case err != nil, !slices.Equal(overrides.EnabledAudiences, []string{"Plus"}), !slices.Equal(overrides.DisabledPaths, []string{"Fleet/Billing"}),
		len(overrides.DisabledAudiences) != 0, len(overrides.EnabledPaths) != 0:
		t.Fatal(overrides, err)
	}
	if text := availability.EncodeOverrides(manifest, nil); text != "v1.69cd5d8b63aa83f5." {
		t.Fatal("trailing zero bytes are left out", text)
	}
}

func TestDecodingOverridesIsStrict(t *testing.T) {
	manifest := publishedManifest()
	for text, want := range map[string]error{
		"":                         availability.ErrOverridesMalformed,
		"v1.69cd5d8b63aa83f5":      availability.ErrOverridesMalformed,
		"v2.69cd5d8b63aa83f5.gQ":   availability.ErrOverridesUnsupportedEncoding,
		"v1.69CD5D8B63AA83F5.gQ":   availability.ErrOverridesMalformed,
		"v1.0123456789abcdef.gQ":   availability.ErrOverridesManifestVersionMismatch,
		"v1.69cd5d8b63aa83f5.gQ==": availability.ErrOverridesMalformed,
		"v1.69cd5d8b63aa83f5.gR":   availability.ErrOverridesMalformed,
		"v1.69cd5d8b63aa83f5.g\nQ": availability.ErrOverridesMalformed,
		"v1.69cd5d8b63aa83f5.gQA":  availability.ErrOverridesMalformed,
		"v1.69cd5d8b63aa83f5.Aw":   availability.ErrOverridesUnassignedSwitchValue,
		"v1.69cd5d8b63aa83f5." + strings.Repeat("A", 16400): availability.ErrOverridesMalformed,
	} {
		if _, err := availability.DecodeOverrides(text, manifest); !errors.Is(err, want) {
			t.Errorf("%.40q: %v, want %v", text, err, want)
		}
	}
	small := availability.NewOverrideManifest([]string{"Plus"}, nil)
	if _, err := availability.DecodeOverrides("v1."+small.Version+".BA", small); !errors.Is(err, availability.ErrOverridesMalformed) {
		t.Fatal("bits beyond the entries are refused", err)
	}
}

func TestThePermissionLimitsTheOverrides(t *testing.T) {
	overrides := availability.Overrides{EnabledAudiences: []string{"Plus"}, DisabledAudiences: []string{"Preview"}, EnabledPaths: []string{"Fleet"}, DisabledPaths: []string{"Fleet/Billing"}}
	widened := overrides.PermittedBy(rehearsals.PermissionWiden)
	switch {
	case len(widened.EnabledAudiences) != 1, len(widened.EnabledPaths) != 1, len(widened.DisabledPaths) != 1:
		t.Fatal(widened)
	}
	narrowed := overrides.PermittedBy(rehearsals.PermissionNarrow)
	switch {
	case len(narrowed.EnabledAudiences) != 0, len(narrowed.EnabledPaths) != 0,
		!slices.Equal(narrowed.DisabledAudiences, []string{"Preview"}), !slices.Equal(narrowed.DisabledPaths, []string{"Fleet/Billing"}):
		t.Fatal(narrowed)
	}
	if none := overrides.PermittedBy(rehearsals.PermissionNone); !none.IsEmpty() || none.EnabledAudiences == nil {
		t.Fatal(none)
	}
}

func TestLayersApplyAfterSuspensionsAndBeforeGates(t *testing.T) {
	billing := availability.Part{Name: "Fleet.Billing.Invoices.PayInvoice", Module: "Fleet", Feature: "Billing", Slice: "Invoices", Gates: []availability.Expression{availability.AvailableFor("Plus")}}
	type overrideLayerCase struct {
		name        string
		environment availability.Environment
		available   bool
		suspended   bool
		causes      []string
	}
	cases := []overrideLayerCase{
		{name: "the gate closes without the audience", environment: availability.Environment{Audiences: held()}},
		{name: "a preset grant opens the gate", environment: availability.Environment{Audiences: held(), Grants: []string{"Plus"}}, available: true},
		{name: "an enabled audience opens the gate", environment: availability.Environment{Audiences: held(), Overrides: availability.Overrides{EnabledAudiences: []string{"Plus"}}}, available: true},
		{name: "a disabled audience wins over a real grant", environment: availability.Environment{Audiences: held("Plus"), Overrides: availability.Overrides{DisabledAudiences: []string{"Plus"}}}},
		{name: "an enabled path opens whatever the gates say", environment: availability.Environment{Audiences: held(), Overrides: availability.Overrides{EnabledPaths: []string{"Fleet"}}}, available: true},
		{name: "a disabled path wins over an enabled one", environment: availability.Environment{Audiences: held("Plus"), Overrides: availability.Overrides{EnabledPaths: []string{"Fleet"}, DisabledPaths: []string{"Fleet/Billing"}}},
			causes: []string{availability.SwitchedOff}},
		{name: "a path covers whole segments only", environment: availability.Environment{Audiences: held(), Overrides: availability.Overrides{EnabledPaths: []string{"Fleet/Bill"}}}},
		{name: "a suspension is never overridable", environment: availability.Environment{Audiences: held("Plus"), Suspended: []string{"Fleet/Billing"}, Overrides: availability.Overrides{EnabledPaths: []string{"Fleet"}}},
			suspended: true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			decision, err := availability.Decide(t.Context(), billing, c.environment)
			switch {
			case err != nil, decision.Available != c.available, decision.Suspended != c.suspended,
				c.causes != nil && !slices.Equal(decision.Causes, c.causes):
				t.Fatal(decision, err)
			}
		})
	}
}
