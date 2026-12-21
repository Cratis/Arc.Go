---
title: Queries in Go
description: Define Arc Go queries beside ordinary read-model structs, register typed snapshot methods or functions and execute them without a dependency container.
---

<!-- Copyright (c) Cratis. All rights reserved. -->
<!-- Licensed under the MIT license. See LICENSE file in the project root for full license information. -->

Keep selection logic beside the state it returns. Arc.Go queries belong to an
ordinary read-model struct, with unnamed value-receiver methods standing in for
C# static methods. You can also use explicitly owned top-level functions.

Start with a snapshot, or register an [observable source](observable-queries.md)
when you need live results. HTTP hosting supports both. You can write the observable registration by hand or
let the [generation tools](../generation/index.md) emit adapters for declared
observable sources. Source directives do not register queries at runtime.
No database or dependency-injection container is required.

## Return a first snapshot

Save this complete program in a module that depends on Arc.Go, then run `go run .`.
It prints `Ada`.

```go
package main

import (
    "context"
    "fmt"

    "github.com/cratis/arc.go/metadata"
    "github.com/cratis/arc.go/queries"
)

//arc:readmodel
type Author struct {
    Name string `json:"name"`
}

func (Author) All(context.Context, queries.NoArguments) ([]Author, error) {
    return []Author{{Name: "Ada"}}, nil
}

func run() error {
    var registry queries.Registry
    err := queries.Register[Author](&registry, "All",
        queries.Function(func(ctx context.Context, args queries.NoArguments) ([]Author, error) {
            return Author{}.All(ctx, args)
        }),
        queries.WithAuthorization[queries.NoArguments](metadata.Authorization{AllowAnonymous: true}),
    )
    if err != nil {
        return err
    }
    pipeline, err := registry.Build(queries.PipelineOptions{})
    if err != nil {
        return err
    }
    result, err := queries.Perform[[]Author](context.Background(), pipeline, "Author.All", queries.Request{})
    if err != nil {
        return err
    }
    if !result.IsSuccess() {
        return fmt.Errorf("query failed with status %d", result.StatusCode())
    }
    authors, _ := result.Data()
    fmt.Println(authors[0].Name)
    return nil
}

func main() {
    if err := run(); err != nil {
        panic(err)
    }
}
```

`Register` records the owning model, query identity and typed callback. `Build`
validates the catalog without invoking the callback. `Perform` opens an operation
scope, checks security and validation, and returns a ready result. A successful nil
model is ready-null, not a pending query.

## Parameters from the caller's identity

Tag a `string` field of the query arguments with `query:"callerIdentity=id"` or `query:"callerIdentity=userName"` and Arc fills it from the verified caller, never from the request. A query that scopes data to its owner needs no argument for it, and a caller cannot ask for someone else's data by sending one.

```go
type MyBooks struct {
    Genre string `json:"genre"`
    Owner string `json:"owner" query:"callerIdentity=id"`
    Who   string `json:"who" query:"callerIdentity=userName"`
}
```

| Tag | Value |
| --- | --- |
| `callerIdentity=id` | The `sub` claim of the principal. Never `Principal.ID()`, which an authentication handler may derive from other claims |
| `callerIdentity=userName` | The `preferred_username` claim, else the name of the principal |

- The field is not a query argument: it is not read, validated or required, and is absent from `/.cratis/queries`, the generated proxies and metadata artifacts, and OpenAPI.
- A value sent for it, in any capitalization, in the query string, a `QUERY` body or a hub subscription, is dropped before filters and policies run, under both the declared (Go field name) and the wire (JSON name) spelling, and before any reader validates or counts it. It is not answered with an error. On shared hubs, [localization uses the connection handshake](../core/localization.md), before a subscription's caller-identity fields are known.
- A caller that is not authenticated, or has no such claim or only a blank one, is refused with `403` and `isAuthorized: false` before tenant selection, rehearsal admission, availability and authorization, before the query string, body or arguments are read and before binding. The query does not run. A hub subscription is refused with `403` (SSE hub) and an `Unauthorized` message before its arguments are parsed or counted. HTTP, wait-for-first, SSE, WebSocket and both hubs share this check, and it runs before the availability filter, as on .NET.
- The value is injected exactly as the principal carries it; whitespace only decides whether it is blank, and a blank value counts as missing.
- The tag must be exactly `callerIdentity=id` or `callerIdentity=userName`, with no other option, on a plain `string` field of the arguments type. Any other form, a second declaration under the same name, an ordinary argument with the same name in any capitalization, and a declared or wire name the host reads (`page`, `pageSize`, `sortBy`, `sortDirection`, `waitForFirstResult`, `waitForFirstResultTimeout`, `tenantId` or the configured tenant query parameter, `rehearsal`, the UI culture keys) fail registration or `Build` with an error that names the parameter, and `arc-gen` refuses it. A marker anywhere else in the arguments type, including nested, unexported or collection members, is refused rather than ignored.
- The [JWT bearer recipe](../recipes/jwt.md) now adds the verified `sub` and `preferred_username` as claims, so `callerIdentity=id` works with it.

## Choose the next step

- [Model-bound authoring](model-bound/index.md): namespace methods, directed functions and shared read models.
- [Query arguments](model-bound/query-arguments.md): explicit requiredness, defaults and presence.
- [Paging](model-bound/paging.md): provider rendering versus already-windowed pages.
- [Query pipeline](query-pipeline.md): lifecycle, staging and local errors.
- [Query results](results.md): the unchanged wire envelope and status precedence.
- [Observable queries](observable-queries.md): owned sources, current values and subscriptions.
- [Observable HTTP](observable-http.md): current/pending/wait and direct transports.
- [Observable hubs](observable-query-hub.md): revisions, ownership and transfer modes.
