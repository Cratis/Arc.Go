// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package sdk

import (
	"encoding/json"
	"errors"
	"reflect"
	"testing"

	integration "github.com/cratis/arc.go/integrations/chronicle"
	"github.com/cratis/chronicle.go"
	"github.com/cratis/chronicle.go/events"
	"github.com/cratis/chronicle.go/serialization"
)

// encoding/json would call UnmarshalJSON, which is not part of the SDK profile,
// and lose the content. Only the SDK plan decodes the declared fields.
type namedEvent struct {
	ExternalID string `json:"external"`
	Name       string
}

func (e *namedEvent) UnmarshalJSON([]byte) error {
	*e = namedEvent{Name: "raw codec"}
	return nil
}

type previousNamedEvent struct {
	ExternalID string `json:"legacyExternal"`
	LegacyName string
}

func (e *previousNamedEvent) UnmarshalJSON([]byte) error {
	*e = previousNamedEvent{LegacyName: "raw codec"}
	return nil
}

func decoderAdapter(t *testing.T) *adapter {
	t.Helper()
	registry := chronicle.NewRegistry()
	current, err := chronicle.RegisterEvent[namedEvent](registry, events.WithID("named"), events.WithGeneration(2))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := chronicle.RegisterEventGeneration[previousNamedEvent](registry, current, 1); err != nil {
		t.Fatal(err)
	}
	client, err := chronicle.NewClient(chronicle.WithRegistry(registry), chronicle.WithNamingPolicy(serialization.LegacyGoCamelCase))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := client.Close(); err != nil {
			t.Error(err)
		}
	})
	catalog, _, err := client.Catalogs("store")
	if err != nil {
		t.Fatal(err)
	}
	return &adapter{events: catalog}
}

func TestReturnedDescriptorUsesFrozenSDKCodec(t *testing.T) {
	a := decoderAdapter(t)
	for _, descriptor := range a.Descriptors() {
		var want any = namedEvent{Name: "current", ExternalID: "external"}
		if descriptor.Identity.Generation == 1 {
			want = previousNamedEvent{LegacyName: "previous", ExternalID: "old-external"}
		}
		sdkDescriptor, ok := a.events.Lookup(want)
		if !ok {
			t.Fatal("fixture descriptor missing")
		}
		// A concrete pointer and a value must use the same registered event shape.
		pointer := reflect.New(reflect.TypeOf(want))
		pointer.Elem().Set(reflect.ValueOf(want))
		for _, value := range []any{want, pointer.Interface()} {
			if err := descriptor.Validate(value); err != nil {
				t.Fatal(err)
			}
			body, err := sdkDescriptor.Marshal(value)
			if err != nil {
				t.Fatal(err)
			}
			assertAdapterCodecRoundTrip(t, descriptor, body, want)
		}
	}
}

func assertAdapterCodecRoundTrip(t *testing.T, descriptor integration.EventDescriptor, body []byte, want any) {
	t.Helper()
	raw := reflect.New(descriptor.Type)
	if err := json.Unmarshal(body, raw.Interface()); err != nil {
		t.Fatal(err)
	}
	if reflect.DeepEqual(raw.Elem().Interface(), want) {
		t.Fatal("fixture no longer demonstrates raw JSON codec loss")
	}
	got, err := descriptor.Decode(body)
	switch {
	case err != nil, !reflect.DeepEqual(got, want), reflect.TypeOf(got) != descriptor.Type:
		t.Fatalf("generation %d decoded %+v, %v; want %+v value", descriptor.Identity.Generation, got, err, want)
	}
}

func TestReturnedDescriptorPreservesSDKDecodeFailure(t *testing.T) {
	a := decoderAdapter(t)
	for _, descriptor := range a.Descriptors() {
		for _, body := range []string{"null", "[]", `{"external":`, `{"external":42,"legacyExternal":42}`, "{} trailing"} {
			got, err := descriptor.Decode([]byte(body))
			if got != nil || !errors.Is(err, chronicle.ErrProtocol) {
				t.Fatalf("generation %d malformed %q = %+v, %v", descriptor.Identity.Generation, body, got, err)
			}
		}
	}
}

var _ integration.EventCatalog = (*adapter)(nil)
