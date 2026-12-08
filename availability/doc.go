// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

// Package availability decides which commands and read models are offered to a caller:
// by audience, by condition over the request context, by named block, and by suspension.
// Authorization asks who may call; availability asks what is offered at all, and is
// decided before authorization, validation and the handler.
//
// Only an Available outcome opens a gate. Unknown, such as a missing value or an
// audience that cannot be decided, denies exactly as Unavailable does. A decision that
// cannot be made at all (a source or provider failed, or blocks refer to each other)
// is an [Failure], which callers report as retryable and never as a denial.
package availability
