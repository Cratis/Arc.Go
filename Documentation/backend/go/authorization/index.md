---
title: Authorization declarations and policies
description: Compile Arc Go authorization declarations and policies, then evaluate trusted identities and roles before activating command or query dependencies.
---

A validation warning must never bypass a permission check. Arc.Go separates
metadata preparation, role checks and policy evaluation so you can gate an
operation before constructing its validators or handler. Both command/query pipelines and their HTTP endpoints enforce this ordering.

## Declare operation requirements

Use keyed descriptor literals. The optional authorization fields extend metadata
format 1; additions to public structs can break unkeyed Go literals during v0.

| Declaration | Meaning |
| --- | --- |
| Nil | Undeclared; use application fallback, or public when no fallback exists |
| `&metadata.Authorization{}` | Authentication required |
| `AllowAnonymous: true` | Public; suppress fallback |
| Requirements | AND across requirements; OR within each role list |

A query method's `Authorization` replaces `ReadModelAuthorization`, rather than
adding to it. If both are nil, fallback applies. Commands use their own declaration
then fallback. Anonymous plus requirements is contradictory. Roles are exact,
case-sensitive strings; do not put comma-separated role syntax in a Go role list.

## Declare roles as values

A role can be a value, so its name is written once and used wherever it is required. `authorization.NewRole` declares it with
an optional description, the roles a holder also holds, and whether only the operator may assign it:

```go
var Reader = authorization.NewRole("Reader", authorization.Describe("Reads the workspace"))

var Maintainer = authorization.NewRole("Maintainer",
    authorization.Describe("Runs the workspace"),
    authorization.Carries(Reader, authorization.RoleName("cratis-identity:access-administrator")),
    authorization.OperatorOnly())
```

A role for the organization that owns the solution, such as its support staff, is a system owner role. It is surfaced and
assignable only in the system owner tenant, and a holder there holds it in every tenant they enter. It is not `OperatorOnly`,
which says who may assign a role rather than where:

```go
var Support = authorization.NewRole("Support",
    authorization.Describe("Helps customers on behalf of the system owner"),
    authorization.SystemOwnerRole())
```

Put the names in a requirement with `authorization.Names`, and declare the roles in `authorization.Options.Roles`:

```go
commands.WithAuthorization[RenameWorkspace](metadata.Authorization{
    Requirements: []metadata.AuthorizationRequirement{{Roles: authorization.Names(Maintainer, Reader)}},
})

arc.Options{Authorization: authorization.Options{Roles: []authorization.Role{Reader, Maintainer}}}
```

`authorization.RoleName("name")` is the reference for a role that is not declared in this application, such as a role of Cratis
Identity. Plain strings in `Roles` keep working. Declaring a role grants it to nobody and changes no check.

`GET /.cratis/authorization` answers the manifest in the shape of Arc on .NET: the declared roles ordered by name, each with its
`description`, `carries`, `operatorOnly` and `systemOwner`, and `operations` with the `roles`, `policies` and `allowsAnonymous` of every command and
query. A role that an operation names without a declaration is in it with an empty description. A role with a blank name, one
that carries itself and one declared twice with different content fail `Build`. The route is a discovery route, exposed as
described in [protect discovery endpoints](../introspection/index.md).

## Caller-identity query parameters

A query whose arguments tag a `string` field `query:"callerIdentity=id"` or `callerIdentity=userName` requires an authenticated caller with a non-blank `sub` (or `preferred_username`, falling back to the principal name). Otherwise it answers `403` before any request input is read, and the query does not run, even when it allows anonymous callers. See [parameters from the caller's identity](../queries/index.md#parameters-from-the-callers-identity).

## Upgrade notes

When upgrading Arc.Go, use field names in struct literals of
`authorization.RoleDeclaration` and `authorization.Options`. Both structs gained
fields, so existing positional literals no longer compile. Rewrite them as keyed
literals, naming the fields you already set and omitting any new fields whose
zero values you want to keep.

## Register and compile direct policies

Policies are borrowed concurrently-callable values or `PolicyFunc` closures, not
service registrations. This excerpt assumes a zero `authorization.Registry` named
`registry` and imports `authorization` and `context`:

```go
err := registry.Register("owner", authorization.PolicyFunc(
    func(_ context.Context, value authorization.Context) (authorization.Decision, error) {
        if value.Principal.ID() == value.Resource {
            return authorization.Allow(), nil
        }
        return authorization.Deny("not owner"), nil
    }), authorization.PolicyOptions{})
```

Inspect `err`, then call `registry.Build(catalog, options)`. Build validates all
supplied levels, even overridden read-model declarations, without calling any
policy. Queries sharing a read-model identity must supply identical
`ReadModelAuthorization` content, including declaration presence and requirement
order, even when a method overrides it. Mismatches fail with
`ErrInvalidConfiguration`. Build copies declarations and fallback. A successful build freezes the
single-owner registry; a failed build remains editable. Evaluators are immutable;
shared policies must independently support concurrent use.

Names are nonempty exact strings with no surrounding whitespace or control
characters. Empty roles, unknown/duplicate policies, invalid/duplicate artifact
identities, contradictory declarations and unsupported catalog versions fail.
Every named authentication-scheme declaration is rejected, matching native Core.
Root Build compiles one evaluator over the combined command/query catalog.

`RegisterPolicy` supports lazy scoped factories and declared dependency keys,
checked during pipeline composition without activation. Use explicit constructor dependencies or
closures; do not capture request-bound identity or tenants in a shared policy.

## Prepare, evaluate and recheck

`evaluator.Prepare(ctx, target)` captures principal and tenant, including presence,
without authorizing or constructing anything. `prepared.Evaluate(ctx, resource)`
checks metadata continuity, then all role requirements, then policies in declaration
order. It checks metadata after each callback. `prepared.Check(ctx)` must also run
after other application callbacks and immediately before handler invocation.
A zero Prepared fails; it is never an authorization token.

Policies receive `Context` with Principal, Tenant, Target, borrowed Resource and
ReceivedAt. Do not mutate or retain Resource. Decisions are never cached across
operations or security identities. An anonymous caller can evaluate only when
every requirement is policy-only and every policy explicitly opts in with
`EvaluatesAnonymous: true`. Roles and empty authentication requirements prevent
that exception. Guest policies receive an empty Principal, never the anonymous
caller's ID, name, roles or claims. Continuity checks still compare the original
caller snapshot and presence, so replacing an anonymous caller or authenticating
during a callback invalidates the prepared operation. `identity.System` is not
privileged.

A zero Decision denies. `Deny(reason)` retains local diagnostics; `Decision.Err()`
wraps `ErrDenied` without exposing the reason in text. Policy errors return a denied
decision plus the original error. Cancellation remains cancellation. Unexpected
policy panics are captured at the pipeline callback boundary and redacted.

Use `errors.Is` for `ErrInvalidConfiguration`, `ErrDuplicate`, `ErrFrozen`,
`ErrUnknownPolicy`, `ErrUnsupportedScheme`, `ErrUnknownTarget`,
`ErrIdentityChanged` and `ErrNotPrepared`; `ConfigurationError` supplies target
and policy identities. No claims or request values appear in configuration errors.
An unknown runtime target returns `ErrUnknownTarget` alone, not a configuration
error, and its error text does not include the requested identity.

Explicit anonymous bypasses declaration policies, not configured
[tenant membership](../tenancy/index.md). The evaluator does not create or verify
service scopes. Discovery uses its own [exposure policy](../introspection/index.md), not operation
fallback declarations. The [parity ledger](../../../parity.md) records remaining
scheme and generation limitations.
