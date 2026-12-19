// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package availability

import (
	"context"
)

func (e *evaluation) audiences(ctx context.Context) (map[string]bool, error) {
	if err := e.readAudiences(ctx); err != nil {
		return nil, err
	}
	if e.undecided {
		return nil, nil
	}
	return e.held, nil
}

func (e *evaluation) readAudiences(ctx context.Context) error {
	if e.heldRead {
		return nil
	}
	e.heldRead = true
	names := []string{}
	if e.environment.Audiences != nil {
		var err error
		if names, err = e.environment.Audiences(ctx); err != nil {
			return &Failure{Message: "The audiences could not be read", Cause: err}
		}
	}
	if names == nil {
		e.undecided = true
		return nil
	}
	e.applyAudienceGrants(names)
	return nil
}

func (e *evaluation) applyAudienceGrants(names []string) {
	// Real grants, then the rehearsal preset, then the caller's overrides: off wins.
	e.held = make(map[string]bool, len(names))
	for _, layer := range [][]string{names, e.environment.Grants, e.environment.Overrides.EnabledAudiences} {
		for _, name := range layer {
			e.held[name] = true
		}
	}
	for _, name := range e.environment.Overrides.DisabledAudiences {
		delete(e.held, name)
	}
}

func (e *evaluation) audience(ctx context.Context, name, kind string, holds bool) (Outcome, []string, error) {
	cause := kind + " " + name
	held, err := e.audiences(ctx)
	if err != nil {
		return Unknown, nil, err
	}
	if held == nil {
		return Unknown, []string{cause}, nil
	}
	if held[name] == holds {
		return Available, nil, nil
	}
	return Unavailable, []string{cause}, nil
}
