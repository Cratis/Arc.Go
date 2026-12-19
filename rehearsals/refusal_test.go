// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package rehearsals_test

import (
	"testing"

	"github.com/cratis/arc.go/rehearsals"
)

func TestRefusalNamesAndWireForms(t *testing.T) {
	for _, tc := range []struct {
		refusal    rehearsals.Refusal
		name, wire string
	}{
		{rehearsals.Accepted, "Accepted", ""},
		{rehearsals.Malformed, "Malformed", "undeclared"},
		{rehearsals.Undeclared, "Undeclared", "undeclared"},
		{rehearsals.SwitchingNotAllowed, "SwitchingNotAllowed", "switching-not-allowed"},
		{rehearsals.NotPermitted, "NotPermitted", "forbidden"},
		{rehearsals.NotAvailable, "NotAvailable", "not-available"},
		{rehearsals.Refusal(200), "Accepted", "forbidden"},
	} {
		if got := tc.refusal.String(); got != tc.name {
			t.Errorf("%d String() = %q, want %q", tc.refusal, got, tc.name)
		}
		if got := tc.refusal.Wire(); got != tc.wire {
			t.Errorf("%d Wire() = %q, want %q", tc.refusal, got, tc.wire)
		}
	}
}
