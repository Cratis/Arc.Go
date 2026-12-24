<!-- Copyright (c) Cratis. All rights reserved. -->
<!-- Licensed under the MIT license. See LICENSE file in the project root for full license information. -->

# Development kernel fixture (copy)

`kernel.go` and `readiness.go` are unmodified copies from Chronicle.Go, which owns
the fixture, its lifecycle rules and its lifecycle tests:

| | |
| --- | --- |
| Source | [`recipes/kernelfixture`](https://github.com/Cratis/Chronicle.Go/tree/921ae88ac1aa3dd4aba6a7fe363d1c786f88aef7/recipes/kernelfixture) in Cratis/Chronicle.Go |
| Commit | `921ae88ac1aa3dd4aba6a7fe363d1c786f88aef7` |

Do not edit the copies. Change the fixture in Chronicle.Go first, then copy both files
again and update the commit above. With a Chronicle.Go checkout at that commit in
`$CHRONICLE_GO`, both of these commands must succeed without output:

```sh
cmp "$CHRONICLE_GO/recipes/kernelfixture/kernel.go" recipes/kernelfixture/kernel.go
cmp "$CHRONICLE_GO/recipes/kernelfixture/readiness.go" recipes/kernelfixture/readiness.go
```

`integration_test.go` belongs to Arc.Go. It proves that an Arc application can use the
fixture without its own setup. See the
[recipe documentation](../../Documentation/backend/go/recipes/index.md#test-against-a-chronicle-kernel)
for how to run it.
