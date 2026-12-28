# Contributing to Arc for Go

Thank you for helping build the Cratis Arc framework for Go. This repository is in early development: it provides foundation contracts, command, snapshot and observable-query pipelines, manual flat command operations/recovery, HTTP/SSE/WebSocket hosting, `arctest` scenarios, an experimental model-bound adapter generator, and optional Chronicle and MongoDB integrations. Observable transports, generated adapters/proxies and a bounded mounted React profile have executable Go/locked Node evidence; MongoDB has bounded snapshot and source-only observation contracts. Browser behavior, broader provider profiles and full product parity remain unverified or unsupported. Consult the [parity map](Documentation/parity.md) for exact coverage and limits. Discuss larger changes before implementation, and document only capabilities that exist and have been verified.

The [Cratis contribution guide](https://github.com/Cratis/.github/blob/main/contributing.md) and [code of conduct](https://github.com/Cratis/.github/blob/main/CODE_OF_CONDUCT.md) apply.

## Before you start

- Open or identify a GitHub issue for the work; keep changes focused on it.
- This is a library, not an application. Do not add application-style domains or UI structure to the package.
- Match observable Arc behavior idiomatically in Go, rather than mechanically translating another language implementation. The [Arc HTTP contract](https://github.com/Cratis/Arc/blob/main/Documentation/http-contract.md) is a reference when implementing HTTP behavior.
- Do not claim host support, HTTP contract conformance, or feature parity without corresponding tests. Chronicle integration is an optional nested module, not a root runtime dependency.

## Layout and setup

The runtime is the root module, `github.com/cratis/arc.go`, with package `arc`. The supported nested modules are `tools/go.mod` (`github.com/cratis/arc.go/tools`), containing the `arc-gen` artifact generator, and `integrations/chronicle/go.mod` (`github.com/cratis/arc.go/integrations/chronicle`), containing the Chronicle integration and SDK adapter. The additional exact exception is `integrations/mongodb/go.mod` (`github.com/cratis/arc.go/integrations/mongodb`), providing borrowed bindings, BSON codecs, bounded snapshot rendering and source-only database invalidation observations. Transparent resume, current/replay, single-result and joined observations remain unsupported. Their tooling, Chronicle SDK, and MongoDB driver dependencies must not enter the runtime dependency graph. The one unpublished exception is `recipes/go.mod` (`github.com/cratis/arc.go/recipes`): compiled, tested evidence for the [recipe documentation](Documentation/backend/go/recipes/index.md), never tagged or imported, whose router, JWT, OpenTelemetry, validator, Chronicle and Testcontainers dependencies stay inside it. All nested modules pin fetchable runtime revisions and build independently with `GOWORK=off`.

Product documentation lives in `Documentation/`. Add packages and examples only as implementation needs them; use lowercase package directories, co-located `_test.go` files, and compiling `Example` tests for public usage. Root releases remain `vX.Y.Z`. Future nested-module releases need independent `tools/vX.Y.Z`, `integrations/chronicle/vX.Y.Z`, and `integrations/mongodb/vX.Y.Z` tags; whether to tag and publish them is undecided and tracked in [#76](https://github.com/Cratis/Arc.Go/issues/76).

Install Go 1.26 or later, golangci-lint v2.14.0, actionlint v1.7.12, ShellCheck, and markdownlint-cli2. CI tests Go 1.26 and 1.27, including the latest patches; golangci-lint must be built with a Go version at least as new as the code it analyzes.

## Overview compatibility evidence

The product overview summarizes the supported client behavior. Its verification
comes from the generated observable Node case, which exercises default WebSocket
hub/Delta behavior with an independent collection consumer, and a bounded mounted
React lane, which executes real generated hook reconstruction, cache reuse and
joined cleanup with explicit WebSocket/Delta providers. That lane does not use
the full Arc wrapper. The separate headless-Chromium `browser.yml` lane covers
the exported `<Arc>` wrapper, StrictMode, cookie ownership and reconnect after a
server close; other browsers, suspense, paging hooks, setter correctness and
30-second expiry remain unverified.

The [paired snapshot HTTP checkpoint](Documentation/parity.md#paired-snapshot-http-checkpoint)
compares 36 GET/QUERY requests against pinned C# Arc: 34 strict matches and two
exact ordinary-list paging-metadata allowances. This remains Partial; commands,
authentication, HEAD, providers, streams and browsers are outside that pair.
Consult the [parity map](Documentation/parity.md) for the executable gates and
coverage limits when changing these claims.

## Verify your change

Run from the repository root, with each supported Go toolchain where applicable:

```sh
export GOWORK=off
export GOTOOLCHAIN=local
go mod download
go mod verify
go build ./...
go vet ./...
python3 scripts/check-no-container.py
go test -count=1 -timeout=2m ./...
go test -race -count=1 -timeout=3m ./...
golangci-lint run
go mod tidy
git diff --exit-code -- go.mod go.sum
actionlint -color
npx markdownlint-cli2 '*.md' 'Documentation/**/*.md' 'examples/**/*.md' 'integrations/mongodb/**/*.md' 'ContractTests/fixtures/**/*.md' 'ContractTests/observables/*.md' 'ContractTests/httpconformance/*.md' '.github/ISSUE_TEMPLATE/*.md' '.github/pull_request_template.md' '!AGENTS.md' '!CLAUDE.md'
```

Race detection requires a supported platform and a C compiler. Run govulncheck with Go 1.27:

```sh
go install golang.org/x/vuln/cmd/govulncheck@v1.8.0
govulncheck ./...
```

Repeat the Go build, vet, lint, tidy-diff, and vulnerability checks from `tools/`, also with `GOWORK=off` and `GOTOOLCHAIN=local`. Use `golangci-lint run --config=../.golangci.yml` there. Run the `tools/` ordinary and race tests as two complementary halves, as CI does, so each half stays inside its timeout; the same anchored pattern selects one half with `-run` and the other with `-skip`:

```sh
heavy='TestOwnedPublication.*|TestCompetingObservable.*|TestObservableCollections.*|TestInvalidServiceImports.*|TestQueryRuleRepresentation.*|TestArtifact.*|TestArcGenCLI.*|TestOpenAPIQueryArgument.*|TestEnum.*|TestImportedEnum.*'
go test -count=1 -timeout=2m -run "^($heavy)\$" ./...
go test -count=1 -timeout=2m -skip "^($heavy)\$" ./...
go test -race -count=1 -timeout=5m -run "^($heavy)\$" ./...
go test -race -count=1 -timeout=3m -skip "^($heavy)\$" ./...
```

Regenerate the checked-in consumer adapters from `tools/` with `go run ./cmd/arc-gen -dir .. ./ContractTests/internal/generatedconsumer`; verify them with the same command plus `-check` before the package pattern. Generator tests also compile and execute independent consumers against the pinned runtime version.

Repeat the build, vet, test (with Go 1.26 and 1.27), race, tidy-diff, lint (`--config=../.golangci.yml`), and vulnerability gates from `recipes/`. Its tests include a documentation check: every Go block under `Documentation/backend/go/recipes/` must be an exact `// recipe:start` region of the module's tested code, and every region must be documented. Change the code and the page together. These gates need no Docker; also run `go vet -tags=integration ./...`. The tagged kernel test, `go test -tags=integration -count=1 -timeout=7m ./kernelfixture`, requires Docker and runs in its own CI job. `recipes/kernelfixture/kernel.go` and `readiness.go` are copies: change them in Chronicle.Go first, as their [README](recipes/kernelfixture/README.md) describes.

Format all Go source in all five modules with `gofmt`; no source files should appear in `gofmt -l` output. After `go mod tidy -diff`, also check `git status --short -- go.mod go.sum tools/go.mod tools/go.sum integrations/chronicle/go.mod integrations/chronicle/go.sum integrations/mongodb/go.mod integrations/mongodb/go.sum recipes/go.mod recipes/go.sum` for untracked manifests. Commit `go.sum` when dependencies require it. Do not add other nested modules, local `replace` directives, or personal `go.work` files: all five modules must build without sibling checkouts.

Repeat these Go checks from `integrations/chronicle/` with `--config=../../.golangci.yml` for lint. CI also runs its tagged kernel contracts and taskboard sample against `cratis/chronicle:19.245.0-development`; set `CHRONICLE_INTEGRATION_CONNECTION_STRING` for those tests.

Repeat the native build, vet, test, race, tidy-diff, verify, lint, and vulnerability gates from `integrations/mongodb/`, with `--config=../../.golangci.yml` for lint. Its ordinary tests require no database. Run `python3 scripts/check-module-boundaries.py` from the root to verify the exact manifest allowlist and resolved runtime dependency boundary. The independent Linux Go 1.27 live-provider lane runs `python3 integrations/mongodb/scripts/replica-set-tests.py --state-file "$STATE_DIR/mongodb-provider-state.json"` from the root (set `STATE_DIR=$(mktemp -d)` first and keep it for `--cleanup-only`) with a fresh state path and Docker available. It owns one digest-pinned MongoDB 8.0.15 replica-set container, uses a Docker-assigned loopback port and external direct URI, budgets startup/tests/diagnostics-and-cleanup at 90/180/15 seconds, and removes only its verified container ID/token. Missing prerequisites/URI or failpoint support fail the required lane, not skip. Run `python3 -B -m unittest discover -s integrations/mongodb/scripts -p 'test_*.py' -v` and `python3 integrations/mongodb/scripts/check-doc-snippet.py` for offline harness/example regressions; the live job also lints integration-tagged contracts. Synthetic release tests do not prove real Chronicle sink layout or compliance.

The observable-client lane requires exact Node 26.8.1/npm 12.0.2 prerequisites and the locked frontend dependencies. Run each stage separately from the root; the runtime stages own and join their fixture hosts:

```sh
node ContractTests/observables/frontend/run.mjs install
node ContractTests/observables/frontend/run.mjs generate
node ContractTests/observables/frontend/run.mjs generate-check
node ContractTests/observables/frontend/run.mjs compile
node ContractTests/observables/frontend/run.mjs compile-modern
node ContractTests/observables/frontend/run.mjs fixture-build
node ContractTests/observables/frontend/run.mjs generated-runtime
node ContractTests/observables/frontend/run.mjs react-runtime
node ContractTests/observables/frontend/run.mjs runtime
```

These run real client code in Node, including mounted generated hooks. They do not establish browser credentials/origins, DOM/StrictMode, the complete `<Arc>` wrapper, reconnect or full hook parity; the separate [browser lane](ContractTests/browser/README.md) covers bounded Chromium cases. See the [observable fixture coverage](ContractTests/observables/README.md).

The separate [paired snapshot HTTP checkpoint](ContractTests/httpconformance/README.md) requires Python 3, exact .NET SDK `10.0.401` / runtime `10.0.12`, and Arc source revision `7c1e78075b737df64f69fddfaae83374f75e3612`. Its run instructions extract source outside the sibling checkout, restore all seven locked projects, build Release, verify exact provenance, prove generated activation, and execute every paired request. Native inventory/comparator/lifecycle tests run with the root tests without .NET. The paired result is bounded to 36 requests / 14 groups, with 34 strict matches and two exact successful ordinary-list page/size allowances; it is not a full HTTP or CI-matrix claim.

Hosted CI also runs the ordinary build, vet, and tests on macOS and Windows. Workflow lint invokes ShellCheck when it is available. Foundation behavioral and wire-fixture tests run without external services. They are not HTTP integration tests; add explicitly bounded integration checks before claiming HTTP contract conformance.

## Zero-container guarantee

Keep plain constructors, closures, and explicitly supplied resources first-class.
The [no-container example](examples/nocontainer/main.go) runs authorization,
validation, and execution-scope flows without importing any Fundamentals
`dependencyinjection` package. Its tests cover successful output, authorization
denial, validation failure, and resource cleanup.

`python3 scripts/check-no-container.py` uses `go list -deps -json ./...` without
`-test` to check every runtime package in the root module. None may depend on
`github.com/cratis/fundamentals.go/dependencyinjection/container`; container imports
in tests do not affect that graph. Only explicitly reviewed DI-demonstrating
examples may be excluded in the script (currently none). The check also rejects
any direct DI import in the no-container example, including its tests.

The standard-library-only DI **contracts** may appear transitively through
`execution`, including from authorization and validation. The guarantee excludes
an imposed container implementation, not these interfaces. Do not require a
container merely to use a public entry point. CI runs this check in the module
hygiene job and compiles/tests the example with all other packages. See
[dependency injection and operation resources](Documentation/backend/go/core/dependency-injection.md)
for plain wiring and optional container integration.

## Conventions

- Use American English and idiomatic Go, including context cancellation and explicit error handling.
- Start source files with the Cratis copyright and MIT license header, as in `doc.go`.
- Let `gofmt` control Go formatting; use `.editorconfig` for other files.
- Document exported APIs and update `Documentation/` with compiling examples when those APIs exist.

## Pull requests and releases

- Use focused conventional commits and merge commits; do not squash, rebase, or force-push shared history.
- Apply exactly one release-intent label: `major`, `minor`, `patch`, or `no-release`. Setup-only changes use `no-release`; Dependabot uses `no-release` too.
- Keep the PR body user-facing: optional `## Summary`, then only applicable `## Added`, `Changed`, `Fixed`, `Removed`, `Security`, or `Deprecated` sections, with concise bullets. End a delivered issue's bullet with `(#123)`; use `(part of #123)` if it stays open. Delete placeholders and unused sections, use absolute links, and put test/review notes in a PR comment.
- The PR body is published verbatim as release notes. The root module has v0.x tags from v0.1.0, listed on the [releases page](https://github.com/Cratis/Arc.Go/releases). During v0.x, use minor for breaking experimental API changes and describe the break explicitly; use patch for compatible fixes.
- A major release requires human approval. `GO_RELEASE_MAJOR_CEILING` defaults to 0, blocking an accidental v1 launch. A maintainer can set it to 1 for an approved v1 release; v2+ requires `/vN` module/import paths and a revised workflow.
- Wait for Publish to finish before merging the next release-bound PR. Tags are immutable; never delete or move a released version. See [release policy](Documentation/releases.md).

## AI-assisted contributions

Managed Cratis AI rules and harness adapters are not hand-edited. Shared improvements belong in [Cratis AI](https://github.com/Cratis/AI); project-specific guidance belongs under `.cratis/ai/rules/project/`.

Plans, scratch files, and work records belong only in the ignored `.ai-work/` directory and are never committed. Durable follow-ups belong in GitHub issues.

## Security

Do not report vulnerabilities in public issues. Follow [SECURITY.md](SECURITY.md).
