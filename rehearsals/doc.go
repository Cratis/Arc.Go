// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

// Package rehearsals declares rehearsals, stages inside the production deployment, and decides
// per request which one a caller works in.
//
// A rehearsal is declared by the application, selected per request with the
// x-cratis-rehearsal header by a caller that is allowed to, and absent means production.
// A rehearsal carries an availability preset (audiences it grants and parts it suspends) and
// configuration that falls back to production's value for every key it does not set.
//
// A request asking for a rehearsal it may not use is refused, never silently run in
// production. The branch header x-cratis-branch is never read from a caller.
package rehearsals
