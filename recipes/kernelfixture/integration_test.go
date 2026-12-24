//go:build integration

// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package kernelfixture_test

import (
	"context"
	"encoding/json"
	"net/url"
	"testing"
	"time"

	arc "github.com/cratis/arc.go"
	"github.com/cratis/arc.go/commands"
	integration "github.com/cratis/arc.go/integrations/chronicle"
	"github.com/cratis/arc.go/integrations/chronicle/sdk"
	"github.com/cratis/arc.go/recipes/kernelfixture"
	"github.com/cratis/chronicle.go"
	"github.com/cratis/chronicle.go/events"
	"github.com/cratis/chronicle.go/eventsequences"
)

const authors = chronicle.StoreName("authors")

type AuthorRegistered struct {
	Name string `json:"name"`
}

type RegisterAuthor struct {
	ID   integration.EventSourceID `json:"id"`
	Name string                    `json:"name"`
}

func require(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func authorRegistry(t *testing.T) *chronicle.Registry {
	t.Helper()
	registry := chronicle.NewRegistry()
	_, err := chronicle.RegisterEvent[AuthorRegistered](registry)
	require(t, err)
	return registry
}

func authorApp(t *testing.T, client *chronicle.Client) *arc.Application {
	t.Helper()
	builder, err := arc.NewBuilder(arc.Options{Namespace: "Authors"})
	require(t, err)
	adapter, err := sdk.New(client, sdk.Config{Store: authors})
	require(t, err)
	require(t, adapter.Install(builder))
	require(t, commands.Register[RegisterAuthor](builder, commands.Handle(func(c RegisterAuthor, _ context.Context) (AuthorRegistered, error) {
		return AuthorRegistered{Name: c.Name}, nil
	}), commands.WithNoResponse[RegisterAuthor]()))
	app, err := builder.Build()
	require(t, err)
	return app
}

func TestArcCommandAppendsAnEventToTheFixtureKernel(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()

	// recipe:start kernel-fixture
	kernel, err := kernelfixture.Start(ctx)
	require(t, err)
	defer func() {
		// Close bounds its own cleanup, so an expired test context must not cut it short.
		if err := kernel.Close(context.WithoutCancel(ctx)); err != nil {
			t.Error(err)
		}
	}()

	endpoint := url.URL{Scheme: "chronicle", User: url.UserPassword(kernel.Credentials()), Host: kernel.Address()}
	client, err := chronicle.Dial(ctx,
		chronicle.WithConnectionString(endpoint.String()),
		chronicle.WithTLS(kernel.TLSConfig()),
		chronicle.WithRegistry(authorRegistry(t)),
		chronicle.WithAppendOriginResolver(sdk.ResolveAppendOrigin),
		chronicle.WithConnectTimeout(time.Minute))
	require(t, err)
	require(t, kernel.OnClose(client.CloseContext))

	app := authorApp(t, client)
	require(t, app.Start(ctx))
	require(t, kernel.OnClose(app.Shutdown))
	// recipe:end

	result, err := app.Commands().Execute(ctx, RegisterAuthor{ID: "author-1", Name: "Ada"})
	require(t, err)
	if !result.IsSuccess() {
		t.Fatalf("RegisterAuthor was rejected: %+v", result.Details())
	}

	store, err := client.EventStore(ctx, authors)
	require(t, err)
	history, err := store.EventLog().ReadSource(ctx, events.SourceID("author-1"), eventsequences.SourceFilter{})
	require(t, err)
	if len(history) != 1 {
		t.Fatalf("read %d events, want 1", len(history))
	}
	var registered AuthorRegistered
	require(t, json.Unmarshal(history[0].Content, &registered))
	if registered.Name != "Ada" {
		t.Fatalf("read back %+v, want the registered name", registered)
	}
}
