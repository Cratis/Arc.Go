// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package availability

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"sync"

	"github.com/cratis/arc.go/metadata"
	"github.com/cratis/arc.go/observable"
	"github.com/cratis/arc.go/queries"
)

// Path is the route clients observe to learn what is not available to them.
const Path = "/.cratis/availability"

// Arguments asks about one part, with its data, when set.
type Arguments struct {
	Part      string `json:"part"`
	Arguments string `json:"arguments"`
}

// Register registers the observable query behind [Path]. It emits what is not available to the
// caller, and again each time it changes and is different. A decision that cannot be made emits
// nothing, so clients keep what they last knew.
func (s *Service) Register(registry queries.Registrar) error {
	return queries.RegisterObservable[AvailableParts](registry, "Observe", queries.Function(func(ctx context.Context, arguments Arguments) (observable.Source[AvailableParts], error) {
		return &source{service: s, caller: s.CallerFrom(ctx), part: arguments.Part, arguments: parseArguments(arguments.Arguments)}, nil
	}), queries.WithAuthorization[Arguments](metadata.Authorization{AllowAnonymous: true}), queries.WithExcludeFromDiscovery[Arguments](true), queries.WithPath[Arguments](Path))
}

func parseArguments(text string) any {
	if text == "" {
		return nil
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(text), &parsed); err != nil {
		return nil
	}
	return parsed
}

type source struct {
	service   *Service
	caller    Caller
	part      string
	arguments any
}

func (s *source) Current(ctx context.Context) (AvailableParts, bool, error) {
	unavailable, err := s.service.Unavailable(ctx, s.caller, s.part, s.arguments)
	if err != nil {
		return AvailableParts{}, false, err
	}
	return AvailableParts{Unavailable: unavailable}, true, nil
}

func (s *source) Open(ctx context.Context) (observable.Stream[AvailableParts], error) {
	changed := make(chan struct{}, 1)
	stop := s.service.OnChanged(func() {
		select {
		case changed <- struct{}{}:
		default:
		}
	})
	return &stream{source: s, changed: changed, stop: stop, initial: true}, nil
}

type stream struct {
	source  *source
	changed chan struct{}
	stop    func()
	initial bool
	last    []byte
	once    sync.Once
}

// Next waits for the first decision, then for each change that makes the answer different. A
// decision that cannot be made is skipped: the answer clients last knew still stands.
func (s *stream) Next(ctx context.Context) (AvailableParts, error) {
	for {
		if !s.initial {
			select {
			case <-ctx.Done():
				return AvailableParts{}, ctx.Err()
			case <-s.changed:
			}
		}
		s.initial = false
		parts, _, err := s.source.Current(ctx)
		if err != nil {
			var failure *Failure
			if errors.As(err, &failure) {
				continue
			}
			return AvailableParts{}, err
		}
		encoded, _ := json.Marshal(parts)
		if reflect.DeepEqual(encoded, s.last) {
			continue
		}
		s.last = encoded
		return parts, nil
	}
}

func (s *stream) Close(context.Context) error {
	s.once.Do(s.stop)
	return nil
}
