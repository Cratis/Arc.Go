//go:build integration

// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package integration_test

import (
	"context"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	arc "github.com/cratis/arc.go"
	"github.com/cratis/arc.go/commands"
	"github.com/cratis/arc.go/concepts"
	"github.com/cratis/arc.go/identity"
	integration "github.com/cratis/arc.go/integrations/chronicle"
	"github.com/cratis/arc.go/integrations/chronicle/sdk"
	"github.com/cratis/chronicle.go"
	"github.com/cratis/chronicle.go/events"
	"github.com/cratis/chronicle.go/eventsequences"
	"github.com/cratis/chronicle.go/observation"
	"github.com/cratis/chronicle.go/reactors"
)

const redeliveryNamespace chronicle.Namespace = "TenantA"

const redeliverySource = "request"

// redeliveryFixture runs one Arc application whose reactor commands target a
// unique Chronicle store, and joins it exactly once.
type redeliveryFixture struct {
	t           *testing.T
	ctx         context.Context
	client      *chronicle.Client
	storeName   chronicle.StoreName
	state       *redeliveryState
	app         *arc.Application
	adapter     *integration.Integration
	store       *chronicle.EventStore
	request     eventsequences.AppendResult
	failOnce    sync.Once
	recoverOnce sync.Once
	joined      bool
}

func startRedeliveryFixture(t *testing.T) *redeliveryFixture {
	t.Helper()
	id, err := concepts.NewUUID()
	require(t, err)
	// Keep the composed store+namespace database name within MongoDB's 63 bytes.
	f := &redeliveryFixture{t: t, storeName: chronicle.StoreName("arc-rd-" + id.String()), state: newRedeliveryState()}
	principal := identity.System("automation")
	bridge, err := integration.NewReactorCommands(integration.ReactorCommandOptions{
		Store: integration.StoreName(f.storeName), Principal: &principal, Replay: integration.LiveOnly})
	require(t, err)
	effects, err := sdk.CommandEffects(bridge, reflect.TypeFor[redeliveryCommand]())
	require(t, err)
	f.client, _, f.ctx = clientFor(t, f.register(effects), f.storeName)
	f.startApplication(bridge)
	t.Cleanup(f.join)
	f.store, err = f.client.EventStore(f.ctx, f.storeName, chronicle.WithNamespace(redeliveryNamespace))
	require(t, err)
	return f
}

func (f *redeliveryFixture) register(effects reactors.SideEffectHandler) func(*chronicle.Registry) {
	return func(registry *chronicle.Registry) {
		_, err := chronicle.RegisterEvent[RedeliveryRequested](registry)
		require(f.t, err)
		_, err = chronicle.RegisterEvent[RedeliveryRecorded](registry)
		require(f.t, err)
		require(f.t, chronicle.RegisterReactorSideEffectHandler(registry, effects))
		require(f.t, chronicle.RegisterReactor[*redeliveryReactor](registry, func() *redeliveryReactor {
			f.state.opened.Add(1)
			return &redeliveryReactor{state: f.state}
		}, reactors.WithID(redeliveryObserver), reactors.OnceOnly()))
	}
}

func (f *redeliveryFixture) startApplication(bridge *integration.ReactorCommands) {
	t := f.t
	t.Helper()
	builder, err := arc.NewBuilder(arc.Options{})
	require(t, err)
	f.adapter, err = sdk.New(f.client, sdk.Config{Store: f.storeName})
	require(t, err)
	require(t, f.adapter.Install(builder))
	require(t, commands.Register[redeliveryCommand](builder, commands.Handle(f.state.handle), commands.WithNoResponse[redeliveryCommand]()))
	f.app, err = builder.Build()
	require(t, err)
	require(t, bridge.Bind(f.app))
	require(t, f.app.Start(f.ctx))
}

// fail releases the first gate attempt, which rejects the delivery.
func (f *redeliveryFixture) fail() { f.failOnce.Do(func() { close(f.state.fail) }) }

// recoverDelivery releases the redelivered gate attempt, which succeeds.
func (f *redeliveryFixture) recoverDelivery() { f.recoverOnce.Do(func() { close(f.state.recover) }) }

// join releases both gates, stops the observer, drains Arc and closes the
// borrowed adapter, once.
func (f *redeliveryFixture) join() {
	f.t.Helper()
	if f.joined {
		return
	}
	f.fail()
	f.recoverDelivery()
	cleanup, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if !f.drain(cleanup) {
		return
	}
	f.joined = true
	if !f.state.released() {
		f.t.Error("reactor/command resources remained after join", f.state.active.Load(), f.state.opened.Load(), f.state.closed.Load())
	}
}

func (f *redeliveryFixture) drain(ctx context.Context) bool {
	f.t.Helper()
	// Stop/join the observer producer before closing its borrowed Arc target.
	if f.store != nil {
		if err := f.store.UnregisterReactor(ctx, redeliveryObserver); err != nil {
			f.t.Error("reactor did not join", err)
			return false
		}
	}
	if err := f.app.Shutdown(ctx); err != nil {
		f.t.Error("Arc did not drain", err)
		return false
	}
	if err := f.adapter.Close(); err != nil {
		f.t.Error("borrowed adapter close", err)
	}
	return true
}

func (f *redeliveryFixture) appendRequest() {
	t := f.t
	t.Helper()
	request, err := f.store.EventLog().Append(f.ctx, redeliverySource, RedeliveryRequested{Name: "Ada"})
	require(t, err)
	require(t, request.Err())
	if request.Position == nil {
		t.Fatal("request append omitted position")
	}
	f.request = request
}

func (f *redeliveryFixture) history(namespace chronicle.Namespace) []events.Appended {
	f.t.Helper()
	return history(f.t, f.ctx, f.client, f.storeName, namespace, redeliverySource)
}

func (f *redeliveryFixture) assertHistoryLength(expected int, description string) {
	f.t.Helper()
	if records := f.history(redeliveryNamespace); len(records) != expected {
		f.t.Fatalf("%s: %d records", description, len(records))
	}
}

func (f *redeliveryFixture) observer() *observation.Information {
	f.t.Helper()
	info, err := f.store.Observers().Get(f.ctx, redeliveryObserver, events.EventLog)
	require(f.t, err)
	return info
}

func (f *redeliveryFixture) assertNotAcknowledged() {
	f.t.Helper()
	info := f.observer()
	blocked := info != nil && info.IsSubscribed() && info.LastHandled() == events.Unavailable
	if !blocked {
		f.t.Fatalf("blocked input must remain unacknowledged, observer = %+v", info)
	}
}

func (f *redeliveryFixture) failedPartitions() []observation.FailedPartition {
	f.t.Helper()
	partitions, err := f.store.Observers().FailedPartitions(f.ctx, redeliveryObserver)
	require(f.t, err)
	return partitions
}

func (f *redeliveryFixture) awaitFailedPartition() {
	f.t.Helper()
	awaitRedeliveryState(f.t, f.ctx, "failed partition recorded", func() bool {
		partitions := f.failedPartitions()
		index := slices.IndexFunc(partitions, func(partition observation.FailedPartition) bool {
			return partition.Partition() == redeliverySource && !partition.IsResolved()
		})
		return index >= 0 && f.identifiesOriginalDelivery(partitions[index])
	})
}

func (f *redeliveryFixture) identifiesOriginalDelivery(partition observation.FailedPartition) bool {
	f.t.Helper()
	attempts := partition.Attempts()
	if len(attempts) == 0 || attempts[0].Position() != *f.request.Position {
		f.t.Fatal("failure did not identify original delivery", attempts)
	}
	return true
}
