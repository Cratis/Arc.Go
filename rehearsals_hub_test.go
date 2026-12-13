// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package arc

import (
	"testing"

	"github.com/cratis/arc.go/rehearsals"
)

func TestHubSubscriptionsRunInTheRehearsalOfTheirRequest(t *testing.T) {
	set, err := rehearsals.NewSet(rehearsals.Definition{Name: "Staging"})
	if err != nil {
		t.Fatal(err)
	}
	request, err := set.Enter(t.Context(), "Staging")
	if err != nil {
		t.Fatal(err)
	}
	if got := rehearsals.FromContext(hubSubscriptionContext(t.Context(), request, "")); got.Name() != "Staging" {
		t.Fatal(got)
	}
	if got, present := rehearsals.ContextFrom(hubSubscriptionContext(t.Context(), t.Context(), "")); present {
		t.Fatal("a subscription without a rehearsal runs in production", got)
	}
}
