<!-- Copyright (c) Cratis. All rights reserved. -->
<!-- Licensed under the MIT license. See LICENSE file in the project root for full license information. -->

# Arc localization v1 conformance vectors

The five JSON files are copied unchanged from [Cratis/Arc at `4518ac434`](https://github.com/Cratis/Arc/tree/4518ac434/Specifications/localization/v1). The README at that revision defines the negotiation algorithm. Update the pin and the vectors together.

The Go suite runs all cases through HTTP ingress. For legacy flattened-query cases it sends the equivalent single query value; Go's HTTP adapter retains repeated values, which are also covered separately.
