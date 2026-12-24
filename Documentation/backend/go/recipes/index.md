---
title: Recipes for common Go hosts and libraries
description: Compiled, tested recipes for mounting Arc in Chi, Gin and Echo, adding JWT, CORS/CSRF, OpenTelemetry and go-playground validation, and testing against a Chronicle kernel.
---

Arc exposes a plain `http.Handler` that you can connect to your service's
router, authentication, tracing and validation libraries. The host must
preserve Arc's method handling and response boundaries, including QUERY and
an empty 404 response.

Choose a host recipe and the optional integrations you need. In your
application, register commands, queries and any validation callbacks before
building Arc. Prepare host-owned resources, start Arc, then serve its handler
through the chosen HTTP host. At shutdown, initiate HTTP draining and Arc
shutdown together, wait for their outcomes, then close resources such as the
tracing provider once the work using them has joined.

## Recipes

| You want to | Recipe |
| --- | --- |
| Mount Arc in a Chi router | [Chi](chi.md) |
| Forward unmatched Gin requests to Arc | [Gin](gin.md) |
| Delegate Echo v5 requests to Arc | [Echo](echo.md) |
| Authenticate bearer tokens with golang-jwt v5 | [JWT bearer tokens](jwt.md) |
| Serve a frontend on another origin safely | [CORS and CSRF](cors-csrf.md) |
| Join callers' traces with otelhttp | [OpenTelemetry](opentelemetry.md) |
| Validate with go-playground/validator | [Validation](validation.md) |
| Run integration tests against a Chronicle kernel | [Chronicle kernel fixture](#test-against-a-chronicle-kernel) |

## Test against a Chronicle kernel

The `kernelfixture` package in the recipes module starts a disposable Chronicle
development kernel in Docker, on a host port Docker assigns. Use it in an
integration test when you want an Arc command to append real events.

This excerpt starts the kernel, connects a Chronicle client and starts an Arc
application:

```go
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
```

`Close` runs the registered functions in reverse order: it shuts down the
application, then closes the client, then removes the container. `require`,
`authorRegistry` and `authorApp` are helpers in the
[complete test](https://github.com/Cratis/Arc.Go/blob/main/recipes/kernelfixture/integration_test.go),
which also executes a command and reads its event back.

The development kernel's credentials and certificate are for tests only. Never
use this setup in production.

### Run the kernel test

The test needs a running Docker daemon that has, or can pull, the kernel and
`testcontainers/ryuk` images. It is behind the `integration` build tag and fails
without Docker; it never skips. From the repository root:

```bash
cd recipes
GOWORK=off go test -tags=integration -count=1 -timeout=7m ./kernelfixture
```

### Update the fixture

`kernel.go` and `readiness.go` are unmodified copies from Chronicle.Go. Change
them there first, then copy both files. The
[fixture README](https://github.com/Cratis/Arc.Go/blob/main/recipes/kernelfixture/README.md)
records the source commit and the commands that compare the copies.

## How the recipes are verified

Every Go block on these pages is an exact excerpt of code in the repository's
[`recipes` module](https://github.com/Cratis/Arc.Go/tree/develop/recipes). Its
tests serve a small Arc application through each recipe over real HTTP and
check commands, `/validate`, GET and QUERY binding, HEAD, Arc's empty 404/405
and request cancellation, correlation/privacy headers, direct SSE/WebSocket
results, disconnect cleanup and application shutdown, plus each recipe's own
behavior. A documentation test
fails when a Go block here no longer matches the tested code.

Except for the kernel test above, the tests need no Docker. Run them from the
repository root with the module's own manifest:

```bash
cd recipes
GOWORK=off go test ./...
```

The tests cover the library versions pinned in `recipes/go.mod`. Other versions
may behave differently; run the same tests against yours before you rely on a
recipe.

## What the module is not

The `recipes` module is never tagged or published, and Arc's runtime module
does not depend on any of these libraries. Copy the code you need into your
application; do not import `github.com/cratis/arc.go/recipes`. Put copied
helpers, their imports and any local declarations in application-owned
packages. A helper package prefix in a fragment refers to that copied code,
not an import from the unpublished module.

Apart from the Chronicle kernel fixture, the recipes do not cover databases,
message brokers or other optional integrations.
