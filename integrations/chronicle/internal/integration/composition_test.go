//go:build integration

// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	arc "github.com/cratis/arc.go"
	"github.com/cratis/arc.go/commands"
	"github.com/cratis/arc.go/concepts"
	"github.com/cratis/arc.go/execution"
	integration "github.com/cratis/arc.go/integrations/chronicle"
	"github.com/cratis/arc.go/integrations/chronicle/sdk"
	"github.com/cratis/chronicle.go"
	"github.com/cratis/chronicle.go/eventsequences"
	"github.com/cratis/chronicle.go/seeding"
	"github.com/cratis/chronicle.go/services"
	di "github.com/cratis/fundamentals.go/dependencyinjection"
	"github.com/cratis/fundamentals.go/dependencyinjection/container"
)

type sharedCompositionCommand struct {
	ID    integration.EventSourceID
	Block bool
}
type sharedCompositionContextKey struct{}
type sharedCompositionCollaborator struct {
	client    *chronicle.Client
	seeds     *atomic.Int32
	disposed  *atomic.Bool
	joined    *atomic.Bool
	resources *atomic.Int32
	opened    *atomic.Int32
}

func (s *sharedCompositionCollaborator) Seed(*seeding.Builder) error { s.seeds.Add(1); return nil }
func (s *sharedCompositionCollaborator) Close() error {
	s.disposed.Store(true)
	if !s.joined.Load() || s.resources.Load() != s.opened.Load() {
		return errors.New("provider disposed before Arc/resource join")
	}
	return nil
}

type sharedCompositionRun struct {
	provider                             di.Provider
	client                               *chronicle.Client
	collaborator                         *sharedCompositionCollaborator
	app                                  *arc.Application
	adapter                              *integration.Integration
	unsubscribe                          func()
	commandDone                          <-chan struct{}
	entered, release                     chan struct{}
	releaseOnce                          sync.Once
	seeds, resourceCloses, resourceOpens atomic.Int32
	providerDisposed, applicationJoined  atomic.Bool
	storeName                            chronicle.StoreName
	cause                                error
	expectedOrigin                       eventsequences.Origin
}

func (state *sharedCompositionRun) unblock() {
	state.releaseOnce.Do(func() { close(state.release) })
}

type sharedCompositionResource struct{ closed *atomic.Int32 }

func (r *sharedCompositionResource) Close() error { r.closed.Add(1); return nil }

type sharedCompositionResolverCall struct {
	origin  eventsequences.Origin
	handled bool
	marker  any
	err     error
}
type sharedCompositionOutcome struct {
	result commands.Result[any]
	err    error
}

func sharedCompositionWait[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case value := <-ch:
		return value
	case <-time.After(10 * time.Second):
		t.Fatal("composition fixture work did not join")
		var zero T
		return zero
	}
}

func TestSharedProviderCommandOriginAndJoinedShutdown(t *testing.T) {
	endpoint := os.Getenv("CHRONICLE_INTEGRATION_CONNECTION_STRING")
	if endpoint == "" {
		t.Fatal("CHRONICLE_INTEGRATION_CONNECTION_STRING is required with -tags=integration")
	}
	t.Log("kernel", os.Getenv("CHRONICLE_INTEGRATION_IMAGE"), os.Getenv("CHRONICLE_INTEGRATION_IMAGE_DIGEST"))
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	preparation, resolverCalls := captureSharedCompositionClient(t, endpoint)
	state := &sharedCompositionRun{}
	state.provider = buildSharedCompositionProvider(t, preparation, state)
	state.release = make(chan struct{})
	// Cleanup follows the same ownership order on every failed assertion. There
	// are no owned observers/producers; the only command producer is joined here.
	t.Cleanup(func() {
		cleanupSharedComposition(t, preparation, state)
	})
	client, err := services.PrepareClient(ctx, preparation, state.provider)
	require(t, err)
	state.client = client
	switch {
	case client != preparation.Client(), state.collaborator == nil, state.collaborator.client != client, state.seeds.Load() != 1:
		t.Fatal("preparation did not use exact shared identities")
	}
	startSharedCompositionApplication(t, ctx, state, resolverCalls)
	checkSharedCompositionImmediateAppend(t, ctx, state, resolverCalls)
	checkSharedCompositionShortDrain(t, ctx, state)
	closeSharedCompositionInOrder(t, ctx, state)
}

func captureSharedCompositionClient(t *testing.T, endpoint string) (*chronicle.ClientPreparation, <-chan sharedCompositionResolverCall) {
	t.Helper()
	registry := chronicle.NewRegistry()
	_, err := chronicle.RegisterEvent[AuthorCreated](registry)
	require(t, err)
	require(t, chronicle.RegisterSeederFactory[*sharedCompositionCollaborator](registry, nil))
	resolverCalls := make(chan sharedCompositionResolverCall, 4)
	// Configure before capture: sdk.New cannot retrofit an immutable client option.
	preparation, err := chronicle.CaptureClient(chronicle.WithRegistry(registry), chronicle.WithConnectionString(endpoint), chronicle.WithDevelopmentDefaults(),
		chronicle.WithAppendOriginResolver(func(callback context.Context) (eventsequences.Origin, bool, error) {
			origin, handled, err := sdk.ResolveAppendOrigin(callback)
			resolverCalls <- sharedCompositionResolverCall{origin, handled, callback.Value(sharedCompositionContextKey{}), err}
			return origin, handled, err
		}))
	require(t, err)
	return preparation, resolverCalls
}

func buildSharedCompositionProvider(t *testing.T, preparation *chronicle.ClientPreparation, state *sharedCompositionRun) di.Provider {
	t.Helper()
	var bindings container.Registry
	require(t, di.BindValue(&bindings, preparation.Client()))
	require(t, di.BindFunc1(&bindings, di.Singleton, func(_ context.Context, client *chronicle.Client) (*sharedCompositionCollaborator, error) {
		if client != preparation.Client() {
			return nil, errors.New("preparation client identity changed")
		}
		state.collaborator = &sharedCompositionCollaborator{client, &state.seeds, &state.providerDisposed, &state.applicationJoined, &state.resourceCloses, &state.resourceOpens}
		return state.collaborator, nil
	}))
	require(t, di.Bind(&bindings, di.Scoped, func(context.Context, di.Resolver) (*sharedCompositionResource, error) {
		state.resourceOpens.Add(1)
		return &sharedCompositionResource{&state.resourceCloses}, nil
	}))
	provider, err := bindings.Build()
	require(t, err)
	return provider
}

func cleanupSharedComposition(t *testing.T, preparation *chronicle.ClientPreparation, state *sharedCompositionRun) {
	t.Helper()
	state.unblock()
	if state.commandDone != nil {
		sharedCompositionWait(t, state.commandDone)
	}
	cleanup, stop := context.WithTimeout(context.Background(), 10*time.Second)
	defer stop()
	if !drainSharedCompositionApplication(t, cleanup, state.app) {
		return
	}
	state.applicationJoined.Store(true)
	closeSharedCompositionOwnerResources(t, cleanup, preparation, state)
}

func startSharedCompositionApplication(t *testing.T, ctx context.Context, state *sharedCompositionRun, resolverCalls <-chan sharedCompositionResolverCall) {
	t.Helper()
	// A unique store prevents collision with other task-owned kernel consumers.
	id, err := concepts.NewUUID()
	require(t, err)
	state.storeName = chronicle.StoreName("arc-go29-" + id.String())
	state.adapter, err = sdk.New(state.client, sdk.Config{Store: state.storeName, OwnClient: false})
	require(t, err)
	builder, err := arc.NewBuilder(arc.Options{ScopeFactory: state.provider, DependencyCatalog: state.provider})
	require(t, err)
	require(t, state.adapter.Install(builder))
	state.cause = errors.New("intentional failure after confirmed immediate persistence")
	state.entered = make(chan struct{})
	registerSharedCompositionCommand(t, builder, state)
	state.app, err = builder.Build()
	require(t, err)
	require(t, state.app.Start(ctx))
	select {
	case call := <-resolverCalls:
		t.Fatal("preparation/Build/Start invoked append resolver", call)
	default:
	}
}

func checkSharedCompositionImmediateAppend(t *testing.T, ctx context.Context, state *sharedCompositionRun, resolverCalls <-chan sharedCompositionResolverCall) {
	t.Helper()
	// Preparation is not Connect, store registration, observer attachment or catch-up.
	require(t, state.client.Connect(ctx))
	store, err := state.client.EventStore(ctx, state.storeName)
	require(t, err)
	notifications := make(chan eventsequences.AppendNotification, 2)
	state.unsubscribe = store.EventLog().OnAppend(func(notification eventsequences.AppendNotification) { notifications <- notification })
	inherited := eventsequences.NewOrigin()
	commandContext := eventsequences.WithOrigin(context.WithValue(ctx, sharedCompositionContextKey{}, "runtime-marker"), inherited)
	result, err := state.app.Commands().Execute(commandContext, sharedCompositionCommand{ID: "root"})
	switch {
	case result.IsSuccess(), !errors.Is(err, state.cause), result.Completion().Disposition != commands.Committed:
		t.Fatal("immediate commitment lost after handler failure", result.Details(), result.Completion(), err)
	}
	checkSharedCompositionAppendNotification(t, state, inherited, notifications, resolverCalls)
	checkSharedCompositionKernelReadback(t, ctx, store)
	select {
	case extra := <-resolverCalls:
		t.Fatal("unexpected additional resolver call", extra)
	default:
	}
	state.unsubscribe()
	state.unsubscribe = nil
}

func checkSharedCompositionShortDrain(t *testing.T, ctx context.Context, state *sharedCompositionRun) {
	t.Helper()
	outcomes := make(chan sharedCompositionOutcome, 1)
	done := make(chan struct{})
	state.commandDone = done
	go func() {
		defer close(done)
		result, err := state.app.Commands().Execute(ctx, sharedCompositionCommand{ID: "blocked", Block: true})
		outcomes <- sharedCompositionOutcome{result, err}
	}()
	sharedCompositionWait(t, state.entered)
	short, stop := context.WithTimeout(ctx, 20*time.Millisecond)
	err := state.app.Shutdown(short)
	stop()
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("short drain claimed completion", err)
	}
	switch {
	case state.providerDisposed.Load(), state.resourceCloses.Load() != 0, state.applicationJoined.Load():
		t.Fatal("timeout disposed live provider resources")
	}
	select {
	case <-done:
		t.Fatal("cancellation falsely joined blocked command")
	default:
	}
	// Retain provider ownership after incomplete shutdown, then release/join work.
	scope, err := state.provider.NewScope(ctx)
	require(t, err)
	require(t, scope.Close(ctx))
	state.unblock()
	sharedCompositionWait(t, done)
	outcome := sharedCompositionWait(t, outcomes)
	if outcome.result.IsSuccess() || !errors.Is(outcome.err, context.Canceled) {
		t.Fatal("canceled admitted command result", outcome.result.Details(), outcome.err)
	}
}

func closeSharedCompositionInOrder(t *testing.T, ctx context.Context, state *sharedCompositionRun) {
	t.Helper()
	require(t, state.app.Shutdown(ctx))
	state.applicationJoined.Store(true)
	if state.resourceCloses.Load() != 1 || state.providerDisposed.Load() {
		t.Fatal("Arc join/resource/provider order", state.resourceCloses.Load(), state.providerDisposed.Load())
	}
	require(t, state.adapter.Close())
	require(t, state.client.CloseContext(ctx))
	require(t, state.provider.Close(ctx))
	if !state.providerDisposed.Load() {
		t.Fatal("provider did not dispose its singleton after joins")
	}
}

func registerSharedCompositionCommand(t *testing.T, builder *arc.Builder, state *sharedCompositionRun) {
	t.Helper()
	require(t, commands.Register[sharedCompositionCommand](builder, commands.Invoke(func(callback context.Context, invocation *commands.Invocation, command sharedCompositionCommand) (commands.NoResponse, error) {
		resolvedClient, err := execution.Resolve[*chronicle.Client](callback, invocation.Scope())
		if err != nil {
			return commands.NoResponse{}, err
		}
		resolvedCollaborator, err := execution.Resolve[*sharedCompositionCollaborator](callback, invocation.Scope())
		if err != nil {
			return commands.NoResponse{}, err
		}
		switch {
		case resolvedClient != state.client, resolvedCollaborator != state.collaborator, resolvedCollaborator.client != state.client:
			return commands.NoResponse{}, errors.New("Arc did not borrow preparation provider/client/collaborator")
		}
		if command.Block {
			return awaitSharedCompositionRelease(callback, invocation, state)
		}
		return appendSharedCompositionEvent(callback, resolvedClient, state)
	}), commands.WithHandlingDependencies[sharedCompositionCommand](di.KeyFor[*chronicle.Client](), di.KeyFor[*sharedCompositionCollaborator](), di.KeyFor[*sharedCompositionResource]())))
}

func awaitSharedCompositionRelease(ctx context.Context, invocation *commands.Invocation, state *sharedCompositionRun) (commands.NoResponse, error) {
	resource, err := execution.Resolve[*sharedCompositionResource](ctx, invocation.Scope())
	if err != nil {
		return commands.NoResponse{}, err
	}
	if resource.closed.Load() != 0 {
		return commands.NoResponse{}, errors.New("resource closed before handler")
	}
	close(state.entered)
	<-state.release // Deliberately ignores cancellation to prove that cancel is not join.
	return commands.NoResponse{}, nil
}

func appendSharedCompositionEvent(ctx context.Context, resolvedClient *chronicle.Client, state *sharedCompositionRun) (commands.NoResponse, error) {
	origin, _, err := sdk.ResolveAppendOrigin(ctx)
	state.expectedOrigin = origin
	if err != nil {
		return commands.NoResponse{}, err
	}
	store, err := resolvedClient.EventStore(ctx, state.storeName)
	if err != nil {
		return commands.NoResponse{}, err
	}
	appendResult, err := store.EventLog().Append(ctx, "immediate", AuthorCreated{Name: "shared-provider"})
	if err != nil {
		return commands.NoResponse{}, err
	}
	if err := appendResult.Err(); err != nil {
		return commands.NoResponse{}, err
	}
	return commands.NoResponse{}, state.cause
}

func drainSharedCompositionApplication(t *testing.T, ctx context.Context, app *arc.Application) bool {
	t.Helper()
	if app != nil {
		if err := app.Shutdown(ctx); err != nil {
			t.Error("Arc drain", err)
			return false
		}
	}
	return true
}

func closeSharedCompositionOwnerResources(t *testing.T, ctx context.Context, preparation *chronicle.ClientPreparation, state *sharedCompositionRun) {
	t.Helper()
	if state.unsubscribe != nil {
		state.unsubscribe()
	} // All synchronous append callbacks are joined with commands.
	if state.adapter != nil {
		if err := state.adapter.Close(); err != nil {
			t.Error("borrowed adapter close", err)
		}
	}
	if err := preparation.Client().CloseContext(ctx); err != nil {
		t.Error("client runtime close/join", err)
		return
	}
	// PrepareClient is synchronous and already joined, including cleanup.
	if err := state.provider.Close(ctx); err != nil {
		t.Error("provider disposal", err)
	}
}

func checkSharedCompositionKernelReadback(t *testing.T, ctx context.Context, store *chronicle.EventStore) {
	t.Helper()
	persisted, err := store.EventLog().ReadSource(ctx, "immediate", eventsequences.SourceFilter{})
	require(t, err)
	if len(persisted) != 1 {
		t.Fatal("failed command's immediate event missing from kernel", persisted)
	}
	var readback AuthorCreated
	require(t, json.Unmarshal(persisted[0].Content, &readback))
	if readback.Name != "shared-provider" || persisted[0].Context.SourceID != "immediate" {
		t.Fatal("kernel readback differs from immediate append", readback, persisted[0].Context)
	}
}

func checkSharedCompositionAppendNotification(t *testing.T, state *sharedCompositionRun, inherited eventsequences.Origin, notifications <-chan eventsequences.AppendNotification, resolverCalls <-chan sharedCompositionResolverCall) {
	t.Helper()
	notification := sharedCompositionWait(t, notifications)
	call := sharedCompositionWait(t, resolverCalls)
	switch {
	case state.expectedOrigin == (eventsequences.Origin{}), state.expectedOrigin == inherited, notification.Origin != state.expectedOrigin, call.origin != state.expectedOrigin, !call.handled, call.err != nil, call.marker != "runtime-marker":
		t.Fatal("captured resolver lost runtime context or exact command attribution", state.expectedOrigin, inherited, notification.Origin, call)
	}
	checkSharedCompositionPersistence(t, notification)
}

func checkSharedCompositionPersistence(t *testing.T, notification eventsequences.AppendNotification) {
	t.Helper()
	switch {
	case notification.Err != nil, notification.Result.Disposition != eventsequences.Committed, len(notification.Events) != 1, notification.Events[0].Position == nil:
		t.Fatal("notification did not confirm persistence", notification)
	}
}
