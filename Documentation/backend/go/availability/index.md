---
title: Availability
description: Decide which commands and read models are offered to a caller, by audience, condition and suspension, before authorization, and let clients navigate the answer as a tree.
---

<!-- Copyright (c) Cratis. All rights reserved. -->
<!-- Licensed under the MIT license. See LICENSE file in the project root for full license information. -->

Authorization asks who may call. Availability asks what is offered at all: a feature on a paid plan, a preview for some tenants, a part an operator switched off. A part that is not available is refused as such before authorization, validation or the handler runs, and clients can ask what is not available to the caller and hide it.

## Turn it on

Set `Options.Availability`. Without it everything is available and nothing is decided.

```go
memory := availability.NewInMemory()
memory.GrantToTenant("acme", "Plus")

builder, err := arc.NewBuilder(arc.Options{
    Namespace: "Fleet.Vessels",
    Availability: &availability.Options{
        Definition: availability.Definition{
            Blocks: map[string]availability.Expression{"Paid": availability.AvailableFor("Plus", "Admin")},
            Scopes: map[string]availability.Expression{"Fleet.Billing": availability.AvailableWith("Paid")},
            Parts: map[string][]availability.Expression{
                "Fleet.Vessels.DockVessel": {availability.AvailableFor("Plus")},
            },
        },
        AudienceSource:   memory,
        SuspensionSource: memory,
    },
})
```

An `AudienceSource` says which audiences the caller holds, and a `SuspensionSource` which paths an operator switched off. Either can also implement `ChangeSource` so open observers decide again at once. If a source returns an error the decision cannot be made: the caller gets 503 with `isRetryable`, never a denial.

## Gate a part

| Declaration | The gate opens when |
| --- | --- |
| `AvailableFor("Plus", "Admin")` | the caller holds any of the audiences |
| `AvailableNot("Trial")` | the caller does not hold the audience |
| `AvailableWith("Paid")` | the named block of the definition holds |
| `AvailableWhen("arguments.vesselId", availability.Equal, "v1")` | the condition over the context holds (`tenant`, `identity`, `arguments`, or a value from `Definition.Values`) |

`Definition.Parts` gates a command by its identity (namespace and name), or a read model's queries by the identity of the model or of the query, and `Scopes` gates every part whose namespace is or starts with the key. Gates down the path all have to hold. Only an available outcome opens a gate: an unknown, such as a missing value, denies exactly as unavailable does. A suspended path closes every part below it first, whatever the gates say.

A refused part answers 403 with `isAuthorized: false` and `authorizationFailureReason` `NotAvailable` or `Suspended`. Queries carry the reason only for an availability denial; authorization denials stay silent.

## What clients see

`GET /.cratis/availability` is an observable query that lists what is not available to the caller (`name`, `module`, `feature`, `slice`, `reason`) and sends it again when it changes. `?part=<name>&arguments=<json>` asks about one part.

Clients also navigate the structure as a tree: a module, feature, sub-feature or slice is available when at least one part below it is. For that they need to know which parts sit below which level, so write the tree next to your generated proxies:

```go
tree, err := app.Availability().Tree()
if err == nil {
    err = os.WriteFile("frontend/src/generated/availability.ts", []byte(tree), 0o644)
}
```

```typescript
export const availability = {
    Fleet: {
        Vessels: { DockVessel: 'Fleet.Vessels.DockVessel' }
    }
} as const;
```

The levels are the namespace after `Routes.SegmentsToSkip`. `isAvailable` and `reason` are members of every node on the client, so a level or part cannot be named like that; `Tree` returns an error wrapping `availability.ErrTree` and says which. React clients pass the tree to `useAvailability`.

## The manifest

`availability.DecodeManifest(document)` and `Manifest.Decide` decide a part of the shared `cratis-availability-manifest` (version 1), which is what the shared vectors of Cratis/Arc run in `availability/vectors_test.go`.
