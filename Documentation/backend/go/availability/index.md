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

## Rehearsal presets and overrides

Each request is decided in layers: the gates and the real grants, then the preset of the [rehearsal](../rehearsals/index.md) the request runs in, then the caller's own overrides. Suspensions come first and are never overridable, whether an operator or a preset suspends the part.

- A preset grants only audiences `Definition.Audiences` declares, and suspends part paths as an operator would.
- `Subject.Rehearsal` lets an audience source grant per rehearsal; `InMemory.GrantToRehearsal` does. A suspension source can implement `RehearsalSuspensionSource` to suspend for one rehearsal; `InMemory.SuspendIn` does.
- Overrides arrive in `x-cratis-availability-overrides` and apply to that request only; nothing is kept on the server. A part switched off fails with `NotAvailable`.

The permission limits the overrides: `none` drops them, `narrow` keeps only what switches audiences and parts off, and `widen` keeps everything. A Development host gives `widen` to everyone. Elsewhere, overrides are only possible inside a rehearsal that declares `Overrides`, for callers who pass its gates; production always runs as declared. See [who may select a rehearsal](../rehearsals/index.md#who-may-select-a-rehearsal).

A rehearsal's own availability gates (`Definition.Access.Available`) are decided with `Service.AvailableTo`: the caller's tenant, user and system grants only, without any rehearsal preset, rehearsal-level grant or override, so a rehearsal cannot make itself available.

`GET /.cratis/availability/model` gives tooling what it needs to encode overrides: the declared `audiences`, the `entries` and their `manifestVersion`, and the `overrides` of the current request as far as the caller may apply them. It follows [discovery exposure](../introspection/index.md).

### The v1 encoding

- **Entries**: the declared audiences sorted ordinal and prefixed `audience:`, then every module, feature and slice path of the commands and queries (segments joined with `/`) sorted ordinal and prefixed `part:`.
- **Manifest version**: the first 16 lowercase hex characters of SHA-256 over the entries joined with `\n`, in UTF-8.
- **Value**: `v1.<manifestVersion>.<base64url without padding>`. Each entry gets two bits in entry order, least significant bit first: `00` none, `01` on, `10` off, `11` reserved. Trailing zero bytes may be left out.

Decoding is strict: canonical base64url only, no bits beyond the entries, and at most 16384 characters. A value that is malformed, uses another version or manifest version, or uses `11` is dropped and logged; it never fails the request. Off wins over on, and a path covers everything beneath it.

`availability.EncodeOverrides` and `availability.DecodeOverrides` implement the encoding. The shared vector: the entries `audience:Plus`, `audience:Preview`, `part:Fleet` and `part:Fleet/Billing` have the version `69cd5d8b63aa83f5`, and Plus on with Fleet/Billing off is `v1.69cd5d8b63aa83f5.gQ`.

## The manifest

`availability.DecodeManifest(document)` and `Manifest.Decide` decide a part of the shared `cratis-availability-manifest` (version 1), which is what the shared vectors of Cratis/Arc run in `availability/vectors_test.go`.
