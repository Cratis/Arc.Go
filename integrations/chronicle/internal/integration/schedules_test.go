//go:build integration

// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package integration_test

import (
	"context"
	"testing"
	"time"

	arc "github.com/cratis/arc.go"
	"github.com/cratis/arc.go/commands"
	integration "github.com/cratis/arc.go/integrations/chronicle"
	"github.com/cratis/arc.go/integrations/chronicle/sdk"
	"github.com/cratis/chronicle.go"
)

type TrialGranted struct {
	Days int `json:"days"`
}
type TrialExpired struct {
	Reason string `json:"reason"`
}
type GrantTrial struct {
	ID integration.EventSourceID `json:"id"`
}

func TestAScheduleCommitsWithTheEventsAndTheKernelAppendsItWhenDue(t *testing.T) {
	client, store, ctx := clientFor(t, func(registry *chronicle.Registry) {
		_, err := chronicle.RegisterEvent[TrialGranted](registry)
		require(t, err)
		_, err = chronicle.RegisterEvent[TrialExpired](registry)
		require(t, err)
	})
	builder, err := arc.NewBuilder(arc.Options{Namespace: "Trials"})
	require(t, err)
	adapter, err := sdk.New(client, sdk.Config{Store: store})
	require(t, err)
	require(t, adapter.Install(builder))
	require(t, commands.Register[GrantTrial](builder, commands.Handle(func(c GrantTrial, _ context.Context) (integration.EventBatch, error) {
		return integration.EventsWithSchedules(
			[]integration.EventValue{integration.EventForSource(c.ID, TrialGranted{Days: 1})},
			integration.ScheduleForSource("trial:"+string(c.ID), time.Now().Add(4*time.Second), c.ID, TrialExpired{Reason: "ended"})), nil
	}), commands.WithNoResponse[GrantTrial]()))
	app, err := builder.Build()
	require(t, err)
	require(t, app.Start(t.Context()))
	t.Cleanup(func() {
		stop, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		require(t, app.Shutdown(stop))
	})

	result, err := app.Commands().Execute(ctx, GrantTrial{ID: "vessel-1"})
	require(t, err)
	if !result.IsSuccess() {
		t.Fatal(result.Details())
	}
	if got := history(t, ctx, client, store, "Default", "vessel-1"); len(got) != 1 {
		t.Fatalf("only the granted event is appended at once: %d", len(got))
	}

	// The kernel appends the scheduled event, with nobody calling Arc.
	deadline := time.Now().Add(60 * time.Second)
	for len(history(t, ctx, client, store, "Default", "vessel-1")) != 2 {
		if time.Now().After(deadline) {
			t.Fatal("the scheduled event was never appended")
		}
		time.Sleep(500 * time.Millisecond)
	}
}
