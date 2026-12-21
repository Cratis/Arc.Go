// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package httpconformance

import (
	"fmt"
	"slices"
	"testing"
)

type performerReadiness struct {
	Name               string `json:"name"`
	FullyQualifiedName string `json:"fullyQualifiedName"`
	Path               string `json:"path"`
}
type endpointReadiness struct {
	Name   string `json:"name"`
	Path   string `json:"path"`
	Method string `json:"method"`
}
type fixtureActivation struct {
	Performers []performerReadiness `json:"performers"`
	Endpoints  []endpointReadiness  `json:"endpoints"`
}

func expectedActivation() fixtureActivation {
	var result fixtureActivation
	for _, query := range []struct{ name, path string }{{"Plain", "/api/plain"}, {"Renderable", "/api/renderable"}, {"Filter", "/api/filter"}, {"Failing", "/api/failing"}} {
		name := "HttpConformance.Row." + query.name
		result.Performers = append(result.Performers, performerReadiness{query.name, name, query.path})
		result.Endpoints = append(result.Endpoints, endpointReadiness{"Execute" + name, query.path, "GET"}, endpointReadiness{"Query" + name, query.path, "QUERY"})
	}
	return result
}

func validateActivation(got *fixtureActivation) error {
	want := expectedActivation()
	switch {
	case got == nil, len(got.Performers) != 4, len(got.Endpoints) != 8:
		return fmt.Errorf("readiness requires exactly four Row performers and eight GET/QUERY endpoints")
	}
	if performer, missing := firstMissingReadinessMapping(got.Performers, want.Performers); missing {
		return fmt.Errorf("missing, duplicate or wrong readiness performer %+v", performer)
	}
	if endpoint, missing := firstMissingReadinessMapping(got.Endpoints, want.Endpoints); missing {
		return fmt.Errorf("missing, duplicate or wrong readiness endpoint %+v", endpoint)
	}
	return nil
}

func firstMissingReadinessMapping[T comparable](actual, expected []T) (T, bool) {
	for _, want := range expected {
		if countReadinessMapping(actual, want) != 1 {
			return want, true
		}
	}
	var none T
	return none, false
}

func countReadinessMapping[T comparable](mappings []T, want T) int {
	count := 0
	for _, mapping := range mappings {
		if mapping == want {
			count++
		}
	}
	return count
}

func TestActivationReadinessRejectsIncompleteDuplicateAndWrongMappings(t *testing.T) {
	valid := expectedActivation()
	if err := validateActivation(&valid); err != nil {
		t.Fatal(err)
	}
	for _, defect := range []struct {
		name  string
		alter func(*fixtureActivation)
	}{
		{"absent", nil},
		{"missing-performer", func(got *fixtureActivation) { got.Performers = got.Performers[1:] }},
		{"missing-query", func(got *fixtureActivation) { got.Endpoints = append(got.Endpoints[:1], got.Endpoints[2:]...) }},
		{"duplicate-performer", func(got *fixtureActivation) { got.Performers[0] = got.Performers[1] }},
		{"duplicate-endpoint", func(got *fixtureActivation) { got.Endpoints[0] = got.Endpoints[1] }},
		{"wrong-path", func(got *fixtureActivation) { got.Endpoints[0].Path = "/api/wrong" }},
		{"wrong-method", func(got *fixtureActivation) { got.Endpoints[1].Method = "GET" }},
		{"wrong-name", func(got *fixtureActivation) { got.Endpoints[0].Name = "ExecuteWrong.Row.Plain" }},
	} {
		t.Run(defect.name, func(t *testing.T) {
			got := fixtureActivation{slices.Clone(valid.Performers), slices.Clone(valid.Endpoints)}
			if defect.alter == nil {
				if validateActivation(nil) == nil {
					t.Fatal("absent activation admitted")
				}
				return
			}
			defect.alter(&got)
			if validateActivation(&got) == nil {
				t.Fatal("invalid activation admitted")
			}
		})
	}
}
