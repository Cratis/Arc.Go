// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package availability

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"

	"github.com/cratis/arc.go/commands"
	"github.com/cratis/arc.go/identity"
	"github.com/cratis/arc.go/queries"
	"github.com/cratis/arc.go/serialization"
	"github.com/cratis/arc.go/tenancy"
)

// RetryMessage is what a caller is told when availability could not be decided.
const RetryMessage = "The availability could not be decided. Try again."

func caller(ctx context.Context) Caller {
	principal, _ := identity.PrincipalFrom(ctx)
	tenant, _ := tenancy.TenantFrom(ctx)
	return Caller{Tenant: tenant.String(), User: principal.ID()}
}

// commandArguments is the data of a command as a decision reads it: its JSON member names.
func commandArguments(command any) any {
	if command == nil || reflect.ValueOf(command).Kind() == reflect.Invalid {
		return nil
	}
	data, err := json.Marshal(command)
	if err != nil {
		return nil
	}
	var arguments map[string]any
	if err := json.Unmarshal(data, &arguments); err != nil {
		return nil
	}
	return arguments
}

func queryArguments(arguments queries.Arguments) any {
	entries := arguments.Entries()
	if len(entries) == 0 {
		return nil
	}
	return entries
}

// CommandFilter refuses a command that is not available to the caller, before authorization,
// validation and the handler. Register it with Commands().AddAuthorizationFilter.
func (s *Service) CommandFilter() commands.AuthorizationFilter {
	return commands.AsAuthorizationFilter(commands.FilterFunc(func(ctx context.Context, invocation *commands.Invocation) (commands.Result[commands.NoResponse], error) {
		context := invocation.CommandContext()
		id := context.CorrelationID()
		part, covered := s.Part(context.Descriptor().Type.Identity())
		if !covered {
			return commands.Success(id), nil
		}
		decision, err := s.Decide(ctx, caller(ctx), part, commandArguments(context.Command()))
		if err != nil {
			var failure *Failure
			if errors.As(err, &failure) {
				return commands.Retryable(id, RetryMessage), nil
			}
			return commands.Success(id), err
		}
		if decision.Available {
			return commands.Success(id), nil
		}
		return commands.Unauthorized(id, decision.Reason()), nil
	}))
}

// QueryFilter refuses a query that is not available to the caller, before authorization,
// validation and the performer. Register it with Queries().AddAuthorizationFilter.
func (s *Service) QueryFilter() queries.AuthorizationFilter {
	return queries.AsAuthorizationFilter(queries.FilterFunc(func(ctx context.Context, invocation *queries.Invocation) (queries.Result[any], error) {
		context := invocation.QueryContext()
		id := context.CorrelationID()
		allow := queries.NewResult[any](queries.Details{CorrelationID: id, Authorized: true}, serialization.Optional[any]{})
		part, covered := s.Part(string(context.Name()))
		if !covered {
			return allow, nil
		}
		decision, err := s.Decide(ctx, caller(ctx), part, queryArguments(context.Arguments()))
		if err != nil {
			var failure *Failure
			if errors.As(err, &failure) {
				return queries.Retryable[any](id, RetryMessage), nil
			}
			return allow, err
		}
		if decision.Available {
			return allow, nil
		}
		return queries.UnavailableDenial[any](id, decision.Reason()), nil
	}))
}
