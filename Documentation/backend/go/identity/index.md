---
title: Identity details
description: Provide Arc Go frontend identity display details through /.cratis/me while keeping profile data separate from trusted claims, roles and operation permissions.
---

You may need profile data for a frontend without giving that data authority over
a command. `identity.ProvideDetails` builds a caller-owned display View from a
trusted principal and a plain details provider. The built application maps `/.cratis/me` using the default or selected provider;
the standalone helper itself performs no transport work.

## Provide fresh details

This excerpt assumes imports for `identity` and `context`:

```go
provider := identity.DetailsProviderFunc[string](
    func(_ context.Context, value identity.Context) (identity.Details[string], error) {
        return identity.Details[string]{
            IsUserAuthorized: true,
            Value:            "Hello, " + value.Name(),
        }, nil
    })
```

Call `identity.ProvideDetails(ctx, provider)` after installing a verified principal.
It suppresses the callback for anonymous callers (`ErrUnauthenticated`), rejects
nil/typed-nil providers (`ErrInvalidProvider`), and rejects a false
IsUserAuthorized (`ErrDetailsDenied`). Every call invokes freshly; there is no
cookie or result cache. Callback errors propagate; cancellation is checked around
the callback. Shared providers must support concurrent calls.

`ContextFor(principal)` copies ordered claims and supplies `unknown` display
fallbacks for empty ID/name without changing Principal. `Context.Claims()` returns
independent slices. ID comes from the verified adapter's explicit subject, not an
arbitrary claim or forwarded header.

## Keep display data non-authoritative

| View field | Source |
| --- | --- |
| `id`, `name` | Display context |
| `isAuthenticated` | Trusted principal |
| `isAuthorized` | Details provider's verdict, not command/query admission |
| `roles` | Union of principal roles and explicit provider display roles; empty emits `[]` |
| `details` | Unwrapped application Value, including null |

`MarshalJSON` uses Arc's bounded traversal and camelCase model serialization.
Details is borrowed; do not mutate it while encoding. A malicious details DTO
with its own `roles` or `isAuthenticated` fields stays under `details` and cannot
change top-level roles or trusted context metadata. View itself is mutable
caller-owned output, never a principal you should install for authentication.

To add display roles, return `identity.DetailsWithRoles[T]` from an
`identity.DetailsWithRolesProviderFunc[T]` and register it like any other details
provider. Put the additional roles in its `Roles` field, not in `Details.Value`.
The successful view omits blank entries, removes exact duplicates, and sorts
case-sensitively in ordinal order. Nonblank roles keep their whitespace. For
example, principal roles `["Z", "a", "", "Z"]` and provider roles
`["a", "A", "B", " \t"]` produce `["A", "B", "Z", "a"]`.

Display roles never change `Principal.Roles()`, `HasRole`, or command and query
permissions. For operation permission use [authorization policies](../authorization/index.md).
For the immutable trusted snapshot use [execution metadata](../core/execution-context.md).

## Register a hosted provider

`arc.RegisterIdentityDetails(builder, name, provider)` borrows a concurrently
callable provider. `RegisterScopedIdentityDetails` accepts a lazy resource-scoped
factory and optional declared DI keys. Anonymous callers never activate it.
One custom provider is selected automatically; multiple providers require
`Identity.DetailsProvider`, and unknown selections fail Build.

`/.cratis/me` returns fresh unwrapped JSON, empty 401 for anonymous callers and
empty 403 for provider denial. Provider/cleanup failures suppress success with
empty 500. Legacy `.cratis-identity` cookies are expired, never decoded or issued.
Responses use `no-store, private` and merged `Vary: Cookie`.
The identity also carries `rehearsal`, the current [rehearsal](../rehearsals/index.md)
or `null`, and `switching`, what the caller may switch.

See [schemas](../introspection/schemas.md) and [parity](../../../parity.md) for
bounded schema support and current-source cookie behavior.
