// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package arc_test

import (
	"context"
	"fmt"
	"net/http/httptest"

	arc "github.com/cratis/arc.go"
	"github.com/cratis/arc.go/authorization"
	"github.com/cratis/arc.go/rehearsals"
)

type partnerClient struct{ baseURL string }

func ExampleBuilder_WithRehearsal() {
	builder, err := arc.NewBuilder(arc.Options{
		Environment: "Development",
		RehearsalConfiguration: rehearsals.NewConfiguration(map[string]string{
			"PartnerApi:BaseUrl":                    "https://api.partner.com",
			"rehearsals:Staging:PartnerApi:BaseUrl": "https://sandbox.partner.com",
		}),
	})
	if err != nil {
		panic(err)
	}
	// Outside Development, a caller selects Staging when the application allows rehearsal
	// switching and the caller satisfies the RehearsalUsers policy.
	if err := builder.Policies().Register("RehearsalUsers", authorization.PolicyFunc(func(_ context.Context, value authorization.Context) (authorization.Decision, error) {
		if value.Principal.HasRole("Tester") || value.Principal.HasRole("Developer") {
			return authorization.Allow(), nil
		}
		return authorization.Deny("not a rehearsal user"), nil
	}), authorization.PolicyOptions{}); err != nil {
		panic(err)
	}
	if err := builder.WithRehearsal(rehearsals.Definition{
		Name:        "Staging",
		Description: "Against partners' test systems",
		Grants:      []string{"Preview"},
		Suspends:    []string{"Payments/Settlement"},
		Access:      rehearsals.Gates{Authorize: "RehearsalUsers"},
		Overrides:   rehearsals.Overrides{Permission: rehearsals.PermissionNarrow, Gates: rehearsals.Gates{Authorize: "RehearsalUsers"}},
	}); err != nil {
		panic(err)
	}
	partners, err := arc.PerRehearsal(builder, "PartnerApi", func(_ context.Context, _ rehearsals.Name, section rehearsals.Section) (*partnerClient, error) {
		url, _ := section.Value("BaseUrl")
		return &partnerClient{baseURL: url}, nil
	})
	if err != nil {
		panic(err)
	}
	app, err := builder.Build()
	if err != nil {
		panic(err)
	}
	if err := app.Start(context.Background()); err != nil {
		panic(err)
	}
	defer func() { _ = app.Shutdown(context.Background()) }()

	// A Development host accepts the header as sent.
	request := httptest.NewRequest("GET", "/.cratis/rehearsals", nil)
	request.Header.Set(rehearsals.Header, "Staging")
	response := httptest.NewRecorder()
	app.ServeHTTP(response, request)
	fmt.Println(response.Code, response.Body.String())

	// Work outside a request enters the rehearsal explicitly.
	ctx, _ := app.Rehearsals().Enter(context.Background(), "Staging")
	staging, _ := partners.Current(ctx)
	production, _ := partners.Current(context.Background())
	fmt.Println(staging.baseURL)
	fmt.Println(production.baseURL)
	// Output:
	// 200 [{"access":"selectable","description":"Against partners' test systems","grants":["Preview"],"name":"Staging","suspends":["Payments/Settlement"]}]
	// https://sandbox.partner.com
	// https://api.partner.com
}
