// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package queries

import (
	"context"
	"errors"

	boundary "github.com/cratis/arc.go/internal/pipeline"
)

type observedEmission struct {
	value  any
	result Result[any]
	err    error
}

func (o *Observation) deliverCandidate(run observationRun, emission observedEmission) error {
	work := run.work
	result := emission.result
	var hints collectionHints
	if observed, ok := emission.value.(observedCollection); ok {
		hints = observed.collectionHints()
	}
	var commit, discard func()
	transferErr := boundary.Call(work, func(context.Context) error {
		var prepareErr error
		result, commit, discard, prepareErr = run.transfer.prepare(result, hints)
		return prepareErr
	})
	if transferErr != nil {
		// Preparation may have succeeded before the callback boundary observed
		// cancellation. Its candidate is not the delivered baseline and must
		// be discarded on every boundary failure.
		if discard != nil {
			discard()
		}
		result = o.pipeline.observableResult(work, o.metadata.name, o.admission, transferErr)
		return errors.Join(emission.err, transferErr, boundary.Call(work, func(context.Context) error { return run.deliver(result) }))
	}
	deliveryErr := boundary.Call(work, func(context.Context) error { return run.deliver(result) })
	if deliveryErr != nil {
		discard()
		return errors.Join(emission.err, deliveryErr)
	}
	commit()
	return nil
}
