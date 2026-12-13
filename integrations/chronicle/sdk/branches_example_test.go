// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package sdk_test

import (
	"context"
	"time"

	arc "github.com/cratis/arc.go"
	"github.com/cratis/arc.go/integrations/chronicle/sdk"
	"github.com/cratis/chronicle.go"
	"github.com/cratis/chronicle.go/branches"
)

type changePrice struct {
	ProductID string  `json:"productId"`
	Price     float64 `json:"price"`
}

// ExampleNewBranches starts a branch for a simulation and runs an Arc command in it. The command
// appends to the branch; production does not change until the branch is merged. It is compiled,
// not run: it needs a kernel.
func ExampleNewBranches() {
	simulate := func(ctx context.Context, client *chronicle.Client, config sdk.Config, app *arc.Application, simulationID string) error {
		simulations, err := sdk.NewBranches(client, config, app.Rehearsals())
		if err != nil {
			return err
		}
		lease := branches.Lease{Duration: 4 * time.Hour, GracePeriod: 24 * time.Hour}
		simulation, err := simulations.Start(ctx, "Simulation", branches.ID(simulationID), lease, "pricing")
		if err != nil {
			return err
		}
		inSimulation, err := simulation.Enter(ctx)
		if err != nil {
			return err
		}
		_, err = app.Commands().Execute(inSimulation, changePrice{ProductID: "p-1", Price: 9.5})
		return err
	}
	_ = simulate
}
