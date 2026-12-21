// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package validation_test

import (
	"encoding/json"
	"maps"
	"math"
	"strings"
	"testing"

	"github.com/cratis/arc.go/validation"
)

func TestNilStateOmittedAndOpenReasonsRoundTrip(t *testing.T) {
	var state *int
	result := validation.Result{State: state, Reason: "futureReason"}
	data, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	switch {
	case strings.Contains(string(data), `"state"`),
		strings.Contains(string(data), `"reasonDetail"`),
		strings.Contains(string(data), `"messageArguments"`):
		t.Fatalf("nil properties emitted: %s", data)
	}
	var decoded validation.Result
	if err = json.Unmarshal(data, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.Reason != "futureReason" || decoded.Members == nil {
		t.Fatalf("round trip = %#v", decoded)
	}
	result.State = make(chan int)
	if _, err = json.Marshal(result); err == nil {
		t.Fatal("unsupported state silently serialized")
	}
}

func TestMessageArgumentsCarryOnlySafeScalars(t *testing.T) {
	type privateString string
	result := validation.Result{MessageArguments: map[string]any{
		"field": "name", "flag": false, "min": int64(0), "fraction": 2.5, "max": uint64(1<<53 - 1),
		"large": uint64(1 << 53), "nan": math.NaN(), "inf": math.Inf(1), "null": nil,
		"nested": map[string]any{"field": "no"}, "list": []int{0}, "private": privateString("never copied"),
	}}
	cloned := result.Clone()
	result.MessageArguments["field"] = "after clone"
	wire, err := json.Marshal(cloned)
	if err != nil {
		t.Fatal(err)
	}
	var decoded validation.Result
	if err := json.Unmarshal(wire, &decoded); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"field": "name", "flag": false, "min": float64(0), "fraction": 2.5, "max": float64(1<<53 - 1)}
	if !maps.Equal(decoded.MessageArguments, want) {
		t.Fatalf("got %v, want %v", decoded.MessageArguments, want)
	}
}
