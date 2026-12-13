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

A name matches `^[A-Za-z][A-Za-z0-9-]{0,31}$` and is unique without regard to case. `Production` and `Main` are reserved. `WithRehearsal` returns an error wrapping `rehearsals.ErrInvalidName` or `rehearsals.ErrDuplicate`. `Name.PhysicalName()` is the lowercase form used in physical names such as `~staging`.

The preset grants only audiences that `availability.Definition.Audiences` declares, and a suspension in a preset is never overridable. See [availability](../availability/index.md#rehearsal-presets-and-overrides).

## Select a rehearsal per request

A caller sends `x-cratis-rehearsal: Staging`. Arc resolves it once per request, after authentication and tenant selection, for commands, queries, observable queries over SSE and WebSocket, discovery and raw handlers alike.

| Host | What is accepted |
| --- | --- |
| `Options.Environment` is `Development` | The header as sent, with the `widen` override permission. Lens and local tools send it themselves. |
| Any other host | A rehearsal only when `Options.Switching.AllowRehearsalSwitching` is on **and** the switching policy allows the caller. The override permission comes from the policy. |

A rehearsal that is not allowed is refused with 403 `Forbidden`, never run in production. The refusal is logged with its reason: `Malformed` (not a rehearsal name, or the header sent more than once), `Undeclared`, `SwitchingNotAllowed` or `NotPermitted`. `x-cratis-branch` is never read from a caller.

Everything is off by default. Open it in the options:

```go
builder, err := arc.NewBuilder(arc.Options{
    Switching: rehearsals.SwitchingOptions{
        AllowRehearsalSwitching: true,
        RehearsalRoles:          []string{"Rehearser"},
        OverridePermission:      rehearsals.PermissionNarrow,
        OverrideRoles:           []string{"Rehearser"},
    },
})
```

The default policy, `rehearsals.RolesPolicy`, admits authenticated callers in any of the roles; no roles means any authenticated caller. Set `Options.SwitchingPolicy` to decide per caller in code. A policy error fails the request with 500; it is never a refusal.

Handlers read the rehearsal from their context with `rehearsals.FromContext(ctx)`: `Name()`, `IsProduction()`, the overrides and the permission. Work outside a request, such as a job, enters one explicitly with `app.Rehearsals().Enter(ctx, "Staging")`.

## Endpoints

| Route | Returns |
| --- | --- |
| `GET /.cratis/rehearsals` | The declared rehearsals: `[{ name, description, grants, suspends }]`. It follows [discovery exposure](../introspection/index.md): anonymous in Development, authenticated elsewhere. |
| `GET /.cratis/rehearsals/selectable?purpose=select\|revalidate[&rehearsal=Name]` | `{ "rehearsals": [...], "overridePermission": "none\|narrow\|widen" }` for the authenticated caller, as AuthProxy confirms a selection. Mapped only when rehearsal switching or an override permission is configured. Anonymous callers get 401 and any other `purpose` 400. |
| `GET /.cratis/me` | The identity, plus `rehearsal` (the current one or `null`) and `switching: { tenant, rehearsal, user, overrides }` with `selectable`, `fixed` or `not-allowed`, and the override permission. User switching is `selectable` only in Development. |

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

Arc records switching actions through `Options.Audit`, an `auditing.Audit`. The default writes an information record with `category` `audit`, the action as a stable `eventId` and the subject, tenant, rehearsal and detail.

| Action | Event id | Recorded when |
| --- | --- | --- |
| `RehearsalSelectionConfirmed` | 9100 | `purpose=select` confirms the rehearsal |
| `RehearsalSelectionRefused` | 9101 | `purpose=select` refuses the rehearsal |
| `RehearsalRevalidationRefused` | 9102 | `purpose=revalidate` refuses the rehearsal |
| `NonDefaultContextAccepted` | 9106 | A request runs in a rehearsal accepted directly (Development or policy) |
| `AvailabilityOverridesUsed` | 9107 | A request applies availability overrides |

Only a valid rehearsal name is ever recorded. A failure to record is logged and never fails the request. The tenant actions 9103 to 9105 exist for parity with every Arc; Arc.Go has no tenant selection confirmation endpoint that would emit them.

Arc.Go has no OpenTelemetry dependency. Implement `auditing.Telemetry` over your tracer and set `Options.Telemetry`: every admitted request is tagged with `cratis.tenant` (when known), `cratis.rehearsal` and `cratis.selection.elevated`, and every audited action adds a `cratis.audit` span event.

## What Arc.Go does not do yet

- Arc.Go has no AuthProxy forwarded identity proof, so it cannot trust what AuthProxy writes under the proof. Behind AuthProxy, the application lock and the policy are evaluated per request, exactly as for a direct caller, and `x-cratis-availability-override-permission` is never read.
- The data facet (a rehearsal's own event store and read-model overlays) and the Chronicle linkage are not available. Commands, queries and Chronicle in a rehearsal use production's data.

See [parity](../../../parity.md) for the full comparison with Arc for .NET.
