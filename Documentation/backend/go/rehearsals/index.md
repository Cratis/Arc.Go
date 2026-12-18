---
title: Rehearsals
description: Declare rehearsals, stages inside the production deployment, select one per request with x-cratis-rehearsal, and give each its own availability preset, configuration and audit trail.
---

<!-- Copyright (c) Cratis. All rights reserved. -->
<!-- Licensed under the MIT license. See LICENSE file in the project root for full license information. -->

A solution needs one deployment: production. Some work still needs a stage to try things out, such as an integration against a partner's test system with another URL and secret, or a set of parts switched on to try them. A rehearsal is that stage inside the production deployment. The application declares it, an authorized caller selects it per request, and absent means production.

## Declare a rehearsal

Declare each rehearsal on the builder. A rehearsal carries an availability preset: the audiences it grants and the part paths it suspends.

```go
err := builder.WithRehearsal(rehearsals.Definition{
    Name:        "Staging",
    Description: "Against partners' test systems",
    Grants:      []string{"Preview"},
    Suspends:    []string{"Payments/Settlement"},
})
```

A name matches `^[A-Za-z][A-Za-z0-9-]{0,31}$` and is unique without regard to case. `Production` and `Main` are reserved. `WithRehearsal` returns an error wrapping `rehearsals.ErrInvalidName`, `rehearsals.ErrDuplicate` or `rehearsals.ErrInvalidDefinition`. `Name.PhysicalName()` is the lowercase form used in physical names such as `~staging`.

The preset grants only audiences that `availability.Definition.Audiences` declares, and a suspension in a preset is never overridable. See [availability](../availability/index.md#rehearsal-presets-and-overrides).

## Select a rehearsal per request

A caller sends `x-cratis-rehearsal: Staging`. Arc resolves it once per request, after authentication and tenant selection, for commands, queries, observable queries over SSE and WebSocket, discovery and raw handlers alike.

| Host | What is accepted |
| --- | --- |
| `Options.Environment` is `Development` | The header as sent, with the `widen` override permission. Lens and local tools send it themselves. |
| Any other host | A rehearsal only when `Options.Switching.AllowRehearsalSwitching` is on **and** the caller passes the gates the rehearsal declares. Overrides only inside a rehearsal that declares them, for callers who pass its overrides gates. |

Everything is off by default. The application opens the lock in the options:

```go
builder, err := arc.NewBuilder(arc.Options{
    Switching: rehearsals.SwitchingOptions{AllowRehearsalSwitching: true},
})
```

### Who may select a rehearsal

Selecting a rehearsal is gated the way commands and queries are: availability first ("is it there for you"), then authorization ("are you allowed"). Declare both on the rehearsal:

```go
err := builder.Policies().Register("RehearsalUsers", authorization.PolicyFunc(
    func(ctx context.Context, value authorization.Context) (authorization.Decision, error) {
        if value.Principal.HasRole("Tester") || value.Principal.HasRole("Developer") {
            return authorization.Allow(), nil
        }
        return authorization.Deny("not a rehearsal user"), nil
    }), authorization.PolicyOptions{})

err = builder.WithRehearsal(rehearsals.Definition{
    Name:   "Staging",
    Access: rehearsals.Gates{
        Available: []rehearsals.AvailabilityGate{availability.AvailableFor("Rehearsers")},
        Authorize: "RehearsalUsers",
    },
    Overrides: rehearsals.Overrides{
        Permission: rehearsals.PermissionNarrow,
        Gates: rehearsals.Gates{
            Available: []rehearsals.AvailabilityGate{availability.AvailableFor("Testers")},
            Authorize: "RehearsalUsers",
        },
    },
    Grants:   []string{"Preview"},
    Suspends: []string{"Payments/Settlement"},
})
```

- `Access.Available` takes the same gates as availability: `availability.AvailableFor("A", "B")` (any of), `AvailableNot`, `AvailableWith("Block")`, `AvailableWhen(...)` and their combinations. Every gate must hold. The caller's audiences are evaluated as in production: tenant, user and system grants only, never the rehearsal's own preset or rehearsal-level grants, so a rehearsal cannot grant access to itself. A condition that needs the arguments of a command cannot be decided and does not hold.
- `Access.Authorize` names a policy registered with `builder.Policies()`. The policy sees an `authorization.Target` of kind `authorization.Rehearsal` named after the rehearsal, and the `rehearsals.Definition` as its resource. A scoped policy runs in a scope of its own.
- A rehearsal that declares neither cannot be selected outside Development. When only one is declared, that one decides; an `Available` gate alone still requires an authenticated caller.
- `Overrides` lets callers who pass its gates override availability inside the rehearsal, `PermissionNarrow` (switch off only) or `PermissionWiden` (on and off). Outside Development, overrides sent in production, or in a rehearsal that declares none, are dropped: production always runs as declared. Suspensions are never overridable.
- Build fails with `rehearsals.ErrInvalidDefinition` for a policy that is not registered, a gate that is not an availability expression, or availability gates when `Options.Availability` is not configured.

The gates are evaluated with the work in production, so anything they read never sees the rehearsal being decided. Set `Options.SwitchingPolicy` to replace the default, `rehearsals.GatesPolicy`, with your own `AccessTo` and `OverridePermissionFor`. The application lock is checked before the policy is asked. A policy error fails the request with 500; it is never a refusal.

`SwitchingOptions.RehearsalRoles`, `OverridePermission`, and `OverrideRoles` are restored for v0.5.0 source compatibility and are deprecated. Outside Development, `RehearsalRoles` only narrows access: after the rehearsal's gates pass, the caller must hold one of the configured roles. An empty list adds no restriction; Development ignores the list. `OverridePermission` and `OverrideRoles` grant no permissions. Arc warns at startup through `Options.Logger` when either is configured. Use the rehearsal's `Access` and `Overrides` for new configuration.

### Refusals

A rehearsal that is not allowed is refused with 403, never run in production. The body says who to ask:

```json
{ "refusal": "not-available" }
```

| `refusal` | Means | Ask |
| --- | --- | --- |
| `not-available` | The caller holds none of the audiences the rehearsal is available for | The operator |
| `forbidden` | The caller does not satisfy the rehearsal's policy or configured role restriction, or the rehearsal declares no gate | The application owner |
| `switching-not-allowed` | The application does not allow rehearsal switching | The application owner |
| `undeclared` | The application does not declare the rehearsal, or the header is not a rehearsal name or sent more than once | |

The refusal is logged, and for an authenticated caller with a valid name audited as `RehearsalSelectionRefused`. `x-cratis-branch` is never read from a caller.

### Expecting a rehearsal

A client can state the rehearsal it expects to run in with `x-cratis-expected-rehearsal`: a rehearsal name or `production`. Arc checks it after resolving and allowing the rehearsal, before auditing the request or running any handler. If the expectation doesn't match, Arc refuses the request with `409 Conflict` and names the effective rehearsal. This keeps a page loaded in one rehearsal from writing into another after a switch:

```json
{ "refusal": "rehearsal-mismatch", "effective": "production" }
```

Arc ignores case and surrounding whitespace. Without the header, the request makes no claim and runs as before. An empty value or a header sent more than once is a mismatch. This header never selects a rehearsal; `x-cratis-rehearsal` does. A refused rehearsal still gets its `403` first. A mismatch on a WebSocket or Server-Sent Events request is refused before the socket upgrades or the stream opens.

Handlers read the rehearsal from their context with `rehearsals.FromContext(ctx)`: `Name()`, `IsProduction()`, the overrides and the permission. Work outside a request, such as a job, enters one explicitly with `app.Rehearsals().Enter(ctx, "Staging")`.

## Endpoints

| Route | Returns |
| --- | --- |
| `GET /.cratis/rehearsals` | The declared rehearsals: `[{ name, description, grants, suspends, access }]`, where `access` is the caller's: `selectable`, `not-available` or `forbidden` (also when the application lock is closed). It follows [discovery exposure](../introspection/index.md): anonymous in Development, authenticated elsewhere. |
| `GET /.cratis/rehearsals/selectable?purpose=select\|revalidate[&rehearsal=Name]` | `{ "rehearsals": [...], "overridePermission": "none\|narrow\|widen", "refusal": "..." }` for the authenticated caller, as AuthProxy confirms a selection. `rehearsals` lists only the selectable ones. `overridePermission` is the permission inside the asked rehearsal (`none` without one), and `refusal` says why the caller may not select it (absent when it may). Mapped only when rehearsal switching is allowed. Anonymous callers get 401 and any other `purpose` 400. |
| `GET /.cratis/me` | The identity, plus `rehearsal` (the current one or `null`) and `switching: { tenant, rehearsal, user, overrides }` with `selectable`, `fixed` or `not-allowed`, and the override permission the request runs with: `none` in production outside Development. User switching is `selectable` only in Development. |

## Configuration per rehearsal

Give `Options.RehearsalConfiguration` the application's configuration. A rehearsal sets its own value for a key at `rehearsals:<Name>:<key>` and falls back to the production value for every key it does not set:

```go
configuration := rehearsals.NewConfiguration(map[string]string{
    "PartnerApi:BaseUrl":                    "https://api.partner.com",
    "rehearsals:Staging:PartnerApi:BaseUrl": "https://sandbox.partner.com",
})
```

`rehearsals.ConfigurationFromEnvironment(os.Environ(), "APP_")` reads environment variables with `__` separators, such as `APP_rehearsals__Staging__PartnerApi__BaseUrl`. Keys are matched without regard to case. `configuration.Current(ctx).Value(key)` reads a value as the rehearsal of the request sees it.

`arc.PerRehearsal` keeps one instance per rehearsal of a section, such as a client of the partner's test system, created on first use:

```go
partners, err := arc.PerRehearsal(builder, "PartnerApi", func(ctx context.Context, rehearsal rehearsals.Name, section rehearsals.Section) (*PartnerClient, error) {
    url, _ := section.Value("BaseUrl")
    return NewPartnerClient(url), nil
})
```

`partners.Current(ctx)` returns the instance of the request's rehearsal. Shutdown closes the instances that are `io.Closer`. At Build, Arc logs as information each declared rehearsal that has no value of its own in a section and so uses production's. The example `ExampleBuilder_WithRehearsal` in the repository runs this end to end.

## Auditing

Arc records switching actions through `Options.Audit`, an `auditing.Audit`. The default writes an information record with `category` `audit`, the action as a stable `eventId` and the subject, tenant, rehearsal, detail and refusal.

| Action | Event id | Recorded when |
| --- | --- | --- |
| `RehearsalSelectionConfirmed` | 9100 | `purpose=select` confirms the rehearsal |
| `RehearsalSelectionRefused` | 9101 | `purpose=select` refuses the rehearsal, or a request asking for a rehearsal is refused; `Refusal` carries why |
| `RehearsalRevalidationRefused` | 9102 | `purpose=revalidate` refuses the rehearsal; `Refusal` carries why |
| `NonDefaultContextAccepted` | 9106 | A request runs in a rehearsal accepted directly (Development or policy) |
| `AvailabilityOverridesUsed` | 9107 | A request applies availability overrides |

Only a valid rehearsal name is ever recorded. A failure to record is logged and never fails the request. The tenant actions 9103 to 9105 exist for parity with every Arc; Arc.Go has no tenant selection confirmation endpoint that would emit them.

Arc.Go has no OpenTelemetry dependency. Implement `auditing.Telemetry` over your tracer and set `Options.Telemetry`: every admitted request is tagged with `cratis.tenant` (when known), `cratis.rehearsal` and `cratis.selection.elevated`, and every audited action adds a `cratis.audit` span event, with `cratis.audit.refusal` for a refusal.

With the Chronicle integration, `sdk.NewAudit` also appends each action as an event to production's event log, so the trail outlives a rehearsal. See [rehearsal data](../chronicle/index.md#work-in-a-rehearsal).

## Rehearsal data

A rehearsal has data of its own. With the [Chronicle integration](../chronicle/index.md#work-in-a-rehearsal), a command in a rehearsal appends to the rehearsal's event store, and a reactor delivery in a rehearsal runs its work in that rehearsal. With [MongoDB](../mongodb/index.md#read-in-a-rehearsal-or-a-branch), a query in a rehearsal reads production's read models overlaid with what the rehearsal changed.

The application can also start [branches](../chronicle/index.md#work-in-a-branch), temporary forks for long-running processes and simulations. A branch started while the work runs in a rehearsal is a branch of that rehearsal.

## What Arc.Go does not do yet

- Arc.Go has no AuthProxy forwarded identity proof, so it cannot trust what AuthProxy writes under the proof. Behind AuthProxy, the application lock and the policy are evaluated per request, exactly as for a direct caller, and `x-cratis-availability-override-permission` is never read.
- Branches are not selectable, as everywhere: `x-cratis-branch` is never read. The application enters a branch itself.

See [parity](../../../parity.md) for the full comparison with Arc for .NET.
