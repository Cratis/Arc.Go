// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package queries

import (
	"errors"
	"reflect"
	"testing"
)

// These tags are malformed on purpose, so the types are built at run time: go vet refuses them in source.
func TestCallerIdentityMarkersLookupNeverReachesAreRefused(t *testing.T) {
	for name, tag := range map[string]string{
		"unquoted value before the query tag": `json:owner query:"callerIdentity=id"`,
		"comma-joined query key":              `json:"owner",query:"callerIdentity=id"`,
		"capitalised query key":               `json:"owner" Query:"callerIdentity=id"`,
		"unterminated query value":            `json:"owner" query:"callerIdentity=id`,
		"query key swallowed by another tag":  `json:"owner" note:"x query:"callerIdentity=id"`,
	} {
		t.Run(name, func(t *testing.T) {
			if got := reflect.StructTag(tag).Get("query"); got != "" {
				t.Fatalf("the binder would read %q; the case must hide the marker from Lookup", got)
			}
			root := reflect.StructOf([]reflect.StructField{{Name: "Owner", Type: reflect.TypeFor[string](), Tag: reflect.StructTag(tag)}})
			var declaration *CallerIdentityError
			if err := findStrayCallerIdentity(root, map[string]bool{}); !errors.As(err, &declaration) || declaration.Parameter != "Owner" {
				t.Fatalf("expected a declaration error naming Owner, got %v", err)
			}
		})
	}
}

func TestOrdinaryStructTagsStayValid(t *testing.T) {
	for _, tag := range []string{``, `json:"owner"`, `json:"owner" query:"default=x"`, `json:"query" bson:"q"`, `query:"callerIdentity=id"  `} {
		if err := validateQueryStructTag(tag); err != nil {
			t.Fatalf("%q: %v", tag, err)
		}
	}
}
