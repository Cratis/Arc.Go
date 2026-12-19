// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package queries

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/cratis/arc.go/authorization"
	"github.com/cratis/arc.go/execution"
	"github.com/cratis/arc.go/internal/logging"
	boundary "github.com/cratis/arc.go/internal/pipeline"
	"github.com/cratis/arc.go/observability"
	"github.com/cratis/arc.go/observable"
	"github.com/cratis/arc.go/serialization"
)

var (
	// ErrObservableCapability identifies custom snapshot-only pipelines.
	ErrObservableCapability = errors.New("query pipeline does not support observations")
	// ErrObservationRunning rejects reuse or overlapping observation consumers.
	ErrObservationRunning = errors.New("query observation already consumed or closing")
	// ErrObservationCapacity bounds active and unjoined source operations.
	ErrObservationCapacity = errors.New("query observation capacity exhausted")
	// ErrObservationsStopping rejects observation admission during shutdown.
	ErrObservationsStopping = errors.New("query observations are stopping")
	// ErrEnumerableRequiresStreaming preserves the reference plain HTTP contract.
	ErrEnumerableRequiresStreaming = errors.New("AsyncEnumerable queries require WebSocket connection")
	// ErrCompletedWithoutResult identifies completion before an allowed snapshot.
	ErrCompletedWithoutResult = errors.New("Observable query completed before producing its first result.") //nolint:staticcheck // Approved C# observable HTTP diagnostic, including punctuation.
)

// WaitTimeoutError is an approved framework diagnostic, not a provider exception.
// HTTP endpoints may map it to 408. Timeout is the applied (bounded) wait budget.
type WaitTimeoutError struct{ Timeout time.Duration }

func (e *WaitTimeoutError) Error() string {
	return fmt.Sprintf("Timed out waiting %s seconds for the first observable query result.", formatSeconds(e.Timeout))
}

// Unwrap permits inspection as context.DeadlineExceeded.
func (*WaitTimeoutError) Unwrap() error { return context.DeadlineExceeded }

// ObservablePipeline adds owned observations without growing the Pipeline contract.
// CloseObservations stops new observation admission and joins active and failed
// opening cleanup. A timed-out join must be continued with a later call.
type ObservablePipeline interface {
	Pipeline
	Open(context.Context, FullyQualifiedQueryName, Request) (*Observation, Result[any], error)
	CloseObservations(context.Context) error
}

// TransferMode selects hub collection delivery. Direct deliveries use Full.
type TransferMode uint8

const (
	// Legacy carries full data plus changes for identity-bearing collections.
	Legacy TransferMode = iota
	// Full carries complete results without changes.
	Full
	// Delta carries an initial full result followed by changes.
	Delta
)

// ObservationOptions configures synchronous delivery. Its zero value selects
// Legacy. Direct transports and Subscribe explicitly select Full.
type ObservationOptions struct {
	TransferMode TransferMode
	// MaxBaselineBytes bounds each delivered/candidate immutable collection snapshot.
	// Zero means 16 MiB. Full and identity-less transfers retain no baseline.
	MaxBaselineBytes int64
	// ReserveBaseline reserves candidate bytes against host-wide/connection limits.
	// It returns a nonnil idempotent release callback, retained until replacement or
	// Run joins. Nil uses the per-snapshot ceiling only. It runs synchronously, never
	// under framework locks; callbacks must not reenter Close or mutate results.
	ReserveBaseline func(int64) (func(), error)
	// SkipEnumerableNull matches direct C# enumerable transports: null items
	// are skipped without acknowledging delivery. Subject nulls remain emissions.
	// Hubs leave this false to preserve nullable enumerable items.
	SkipEnumerableNull bool
}

type observationSource struct {
	open    func(context.Context) (observationStream, error)
	current func(context.Context) (any, bool, error)
}
type observationStream struct {
	next  func(context.Context) (any, error)
	close func(context.Context) error
}

func adaptSource[T any](value any) (observationSource, error) {
	source, ok := value.(observable.Source[T])
	if !ok || nilValue(source) {
		return observationSource{}, ErrResponseType
	}
	s := observationSource{open: func(ctx context.Context) (observationStream, error) {
		stream, err := source.Open(ctx)
		if nilValue(stream) {
			return observationStream{}, errors.Join(err, ErrResponseType)
		}
		return observationStream{
			next:  func(ctx context.Context) (any, error) { return stream.Next(ctx) },
			close: stream.Close,
		}, err
	}}
	if current, ok := source.(observable.CurrentSource[T]); ok {
		s.current = func(ctx context.Context) (any, bool, error) { return current.Current(ctx) }
	}
	return s, nil
}

// Observation owns a source stream and its operation scope. Run is single-use
// and synchronous; callbacks acknowledge delivery by returning nil. Close cancels
// and joins Run before closing the stream and resources. Never call Close from a
// delivery callback. Timed-out Close remains registered for shutdown joining.
type Observation struct {
	pipeline                                *queryPipeline
	ctx                                     context.Context
	cancel                                  context.CancelFunc
	scope                                   *execution.Scope
	query                                   Registration
	prepared                                authorization.Prepared
	metadata                                QueryContext
	arguments                               frozenValue
	subscription                            frozenValue
	admission                               Result[any]
	source                                  observationSource
	stream                                  observationStream
	mu                                      sync.Mutex
	active                                  chan struct{}
	consumed, closing, closed, streamClosed bool
	closeGate                               chan struct{}
	closeErr                                error
	release                                 func()
	first                                   bool
	opening, retained, diagnosticJoined     bool
	delivered                               uint64
	diagnostic                              *observationDiagnostics
}

func (p *queryPipeline) track(o *Observation) error {
	p.observationMu.Lock()
	defer p.observationMu.Unlock()
	if p.observationsStopping {
		return ErrObservationsStopping
	}
	if len(p.observations) >= p.options.MaxObservations {
		return ErrObservationCapacity
	}
	p.observations[o] = struct{}{}
	return nil
}
func (p *queryPipeline) forget(o *Observation) {
	p.observationMu.Lock()
	delete(p.observations, o)
	p.observationMu.Unlock()
}

// CloseObservations atomically stops observation admission, cancels every owned
// operation before joining, and retains timed-out cleanup for a subsequent call.
// No cleanup goroutine is detached to manufacture a successful shutdown.
func (p *queryPipeline) CloseObservations(ctx context.Context) error {
	if ctx == nil {
		return execution.ErrInvalidArgument
	}
	p.observationMu.Lock()
	p.observationsStopping = true
	list := make([]*Observation, 0, len(p.observations))
	for o := range p.observations {
		list = append(list, o)
	}
	p.observationMu.Unlock()
	for _, o := range list {
		o.cancel()
	}
	var err error
	for _, o := range list {
		err = errors.Join(err, o.Close(ctx))
	}
	return err
}

func (p *queryPipeline) observableResult(ctx context.Context, name FullyQualifiedQueryName, result Result[any], err error) Result[any] {
	if err != nil {
		result = Merge(result, FromError[any](result.Details().CorrelationID, err))
		p.logObservableFailure(ctx, name, err)
	}
	result = finalize(result, p.options.ExposeExceptionDetails)
	// Only exact approved errors may bypass redaction. Joined cleanup/provider
	// errors cannot accidentally expose their text as a trusted timeout message.
	_, timeout := err.(*WaitTimeoutError)
	if timeout || err == ErrCompletedWithoutResult {
		d := result.Details()
		d.ExceptionMessages = []string{err.Error()}
		result = NewResult(d, serialization.Optional[any]{})
	}
	return result
}

func (p *queryPipeline) logObservableFailure(ctx context.Context, name FullyQualifiedQueryName, err error) {
	if p.options.Logger == nil || ctx == nil {
		return
	}
	if ctx.Err() != nil {
		return
	}
	// String applies the full escaping rules; keep explicit CR/LF replacements
	// visible to CodeQL at the sink and mark the value to avoid escaping it twice.
	queryName := logging.Escaped(strings.ReplaceAll(strings.ReplaceAll(logging.String(string(name)), "\r", `\r`), "\n", `\n`))
	p.options.Logger.ErrorContext(ctx, "observable query failed", "query", queryName, "error", err)
}

// Open runs admission and invokes the source factory once. Successful admission
// metadata is not an emission. Denials have nil observations. Every opened stream,
// including one returned with an error, remains owned until cleanup joins.
func (p *queryPipeline) Open(ctx context.Context, name FullyQualifiedQueryName, request Request) (*Observation, Result[any], error) {
	return p.openObservation(ctx, name, request, true)
}

func (p *queryPipeline) openObservation(ctx context.Context, name FullyQualifiedQueryName, request Request, activate bool) (observation *Observation, output Result[any], outputErr error) {
	ctx, attempt := beginDiagnostics(ctx, p, name, observability.ObservableTransport, observability.Opening)
	var state openState
	defer func() {
		if state.cleanupStarted {
			attempt.Finish(boundary.Outcome(output.IsAuthorized(), output.HasExceptions(), outputErr != nil, state.cancelledBeforeCleanup, output.details.ValidationResults))
		} else {
			finishDiagnostics(attempt, ctx, output, outputErr)
		}
	}()
	return p.admitObservation(boundary.ClearDiagnostics(ctx), name, request, activate, &state)
}
