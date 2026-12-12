// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package arc

import (
	"context"

	"github.com/cratis/arc.go/availability"
	"github.com/cratis/arc.go/commands"
	"github.com/cratis/arc.go/execution"
	"github.com/cratis/arc.go/queries"
)

// availabilityFilterName is the name of the filters availability registers.
const availabilityFilterName = "cratis-availability"

// registerAvailability turns availability on when it is configured: it takes the commands and
// queries of the application as they are, registers the filters that run before authorization,
// and registers the observable query behind /.cratis/availability.
func (b *Builder) registerAvailability() (*availability.Service, error) {
	if b.options.Availability == nil {
		return nil, nil
	}
	options := *b.options.Availability
	if options.SegmentsToSkip == 0 && b.options.Routes != nil {
		options.SegmentsToSkip = b.options.Routes.SegmentsToSkip
	}
	if options.Logger == nil {
		options.Logger = b.options.Logger
	}
	service := availability.NewService(options, b.Catalog())
	if err := b.commands.AddAuthorizationFilter(availabilityFilterName, serviceCommandFilter(service)); err != nil {
		return nil, err
	}
	if err := b.queries.AddAuthorizationFilter(availabilityFilterName, serviceQueryFilter(service)); err != nil {
		return nil, err
	}
	if err := service.Register(b.queries); err != nil {
		return nil, err
	}
	return service, nil
}

func serviceCommandFilter(service *availability.Service) commands.Factory[commands.AuthorizationFilter] {
	filter := service.CommandFilter()
	return func(context.Context, *execution.Scope) (commands.AuthorizationFilter, error) { return filter, nil }
}

func serviceQueryFilter(service *availability.Service) queries.Factory[queries.AuthorizationFilter] {
	filter := service.QueryFilter()
	return func(context.Context, *execution.Scope) (queries.AuthorizationFilter, error) { return filter, nil }
}
