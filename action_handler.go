// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package arc

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/cratis/arc.go/commands"
	"github.com/cratis/arc.go/correlation"
	"github.com/cratis/arc.go/internal/httptransport"
	boundary "github.com/cratis/arc.go/internal/pipeline"
	"github.com/cratis/arc.go/serialization"
	"github.com/cratis/arc.go/validation"
)

// ActionResult is a traditional action's output, not a model-bound command
// outcome. Response is borrowed until publication; nil omits the response.
// ValidationResults are safe client-visible findings added by the action.
// Raw explicitly opts a successful action out of envelope publication and owns
// status, headers, body, and write errors through ordinary net/http semantics.
// Raw receives the request after body binding and must not retain the writer.
// Errors or blocking findings suppress both
// Response and Raw. No response is interpreted as an event or operation.
//
// The action must return either Response or Raw, not both.
type ActionResult struct {
	Response          any
	ValidationResults []validation.Result
	Raw               http.Handler
}

// ActionOptions configures an explicit traditional POST adapter. Callbacks are
// borrowed, synchronous and may run concurrently for different requests. They
// must honor cancellation and must not mutate returned values during publication.
// There is no command registry, Provide, scope, transaction or event processing.
type ActionOptions[T any] struct {
	// FromRequest optionally binds query/route values into a fresh T. The caller
	// chooses their precedence and returns malformed input as *commands.DecodeError;
	// other errors are redacted. It must not read Body or perform business effects.
	// Nondefault request values fill default body fields, including body 0/false.
	// Explicit body empty strings and nonnil scalar pointers win. This bounded
	// profile admits flat built-in scalars and scalar pointers, not custom codecs,
	// collections or embedded fields. Wire names match exactly, as in Arc's JSON
	// serializer. Null plain strings are treated as missing during merging; use
	// *string to retain null separately from empty. Without FromRequest, only the
	// JSON body is bound using the serializer's normal null rules.
	FromRequest func(*http.Request) (T, error)
	// Validate optionally returns safe input findings before any action. It also
	// runs on /validate requests. Nil means no application validation.
	Validate func(context.Context, T) ([]validation.Result, error)
	// TreatWarningsAsErrors retains Warning as well as Error findings. By default
	// only Error findings block; X-Ignore-Warnings: true overrides this option.
	TreatWarningsAsErrors bool
	// MaxBodyBytes defaults to 1 MiB. Negative limits are invalid.
	MaxBodyBytes int64
	// MaxQueryBytes defaults to 8 KiB, measured before invoking FromRequest.
	MaxQueryBytes int
	// MaxResponseBytes defaults to 16 MiB for envelopes. Raw owns its own limits.
	MaxResponseBytes int64
}

// NewActionHandler adapts an explicit traditional POST action to Arc envelopes.
// Mount it with Builder.Handle for both the action and its /validate route; no
// routes are registered automatically. A case-insensitive /validate suffix runs
// binding and validation but NEVER the action or a Raw handler. Other methods
// receive 405. T must be a struct without methods; invalid configuration fails
// construction without invoking callbacks. An absent body binds a zero T; a
// present body must be one JSON object. Unknown properties are ignored and
// duplicate declared wire names rejected, as in the existing serializer.
//
// The adapter consumes hosting correlation/identity/tenant context, but does not
// invoke catalog authorization policies. Protect it with application middleware,
// like any Builder.Handle route. Used outside Arc, correlation is zero unless
// supplied through correlation.WithID. Errors/panics before raw publication
// use production redaction regardless of the host's development settings. Raw
// handlers are an explicit unwrapped net/http boundary, not buffered or recovered
// here after they may have committed headers.
func NewActionHandler[T any](action func(context.Context, T) (ActionResult, error), options ActionOptions[T]) (http.Handler, error) {
	if action == nil {
		return nil, ErrInvalidOptions
	}
	bind, err := newActionRequest[T](options.FromRequest != nil)
	if err != nil {
		return nil, err
	}
	normalized, err := normalizeOptions(Options{HTTP: HTTPOptions{
		MaxBodyBytes: options.MaxBodyBytes, MaxQueryBytes: options.MaxQueryBytes, MaxResponseBytes: options.MaxResponseBytes,
	}})
	if err != nil {
		return nil, err
	}
	// Only the existing bounded publication primitive is used. This value is
	// never built or activated and cannot run a command/query pipeline.
	publisher := &Application{options: normalized}
	handler := actionHandler[T]{action: action, options: options, bind: bind, publisher: publisher}
	return http.HandlerFunc(handler.serveHTTP), nil
}

type actionHandler[T any] struct {
	action    func(context.Context, T) (ActionResult, error)
	options   ActionOptions[T]
	bind      func([]byte, T) (T, error)
	publisher *Application
}

type actionExecution struct {
	output   ActionResult
	findings []validation.Result
}

func (h *actionHandler[T]) serveHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	id := correlation.FromContext(r.Context())
	body, ok := h.readBody(w, r, id)
	if !ok {
		return
	}
	var execution actionExecution
	err := boundary.Call(r.Context(), func(ctx context.Context) error {
		return h.execute(ctx, r, body, &execution)
	})
	result := execution.result(id, err)
	if result.IsSuccess() && !nilValue(execution.output.Raw) {
		execution.output.Raw.ServeHTTP(w, r)
		return
	}
	h.publisher.publish(w, r, result.StatusCode(), result)
}

func (h *actionHandler[T]) readBody(w http.ResponseWriter, r *http.Request, id correlation.ID) ([]byte, bool) {
	limits := h.publisher.options.HTTP
	if len(r.URL.RawQuery) > limits.MaxQueryBytes {
		h.publisher.publish(w, r, http.StatusBadRequest, commands.InvalidBody(id))
		return nil, false
	}
	body, status, err := httptransport.ReadBody(w, r, limits.MaxBodyBytes)
	if err != nil {
		h.publisher.publish(w, r, status, commands.InvalidBody(id))
		return nil, false
	}
	return body, true
}

func (h *actionHandler[T]) execute(ctx context.Context, r *http.Request, body []byte, execution *actionExecution) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	input, err := h.bindInput(r, body)
	if err != nil {
		return err
	}
	execution.findings, err = h.validateInput(ctx, r, input)
	if err != nil {
		return err
	}
	if len(execution.findings) != 0 || strings.HasSuffix(strings.ToLower(r.URL.Path), "/validate") {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return h.invoke(ctx, r, input, execution)
}

func (h *actionHandler[T]) bindInput(r *http.Request, body []byte) (T, error) {
	var request T
	if h.options.FromRequest != nil {
		var err error
		request, err = h.options.FromRequest(r)
		if err != nil {
			return request, err
		}
	}
	input, err := h.bind(body, request)
	if err != nil {
		return input, &commands.DecodeError{Cause: err}
	}
	return input, nil
}

func (h *actionHandler[T]) validateInput(ctx context.Context, r *http.Request, input T) ([]validation.Result, error) {
	if h.options.Validate == nil {
		return nil, nil
	}
	found, validateErr := h.options.Validate(ctx, input)
	// Normalize before returning an infrastructure error so the
	// configured severity policy still classifies the partial findings.
	findings, severityErr := actionFindings(found, h.options.TreatWarningsAsErrors, r)
	if validateErr == nil {
		return findings, severityErr
	}
	if severityErr != nil {
		return findings, errors.Join(validateErr, severityErr)
	}
	return findings, validateErr
}

func (h *actionHandler[T]) invoke(ctx context.Context, r *http.Request, input T, execution *actionExecution) error {
	var err error
	execution.output, err = h.action(ctx, input)
	extra, severityErr := actionFindings(execution.output.ValidationResults, h.options.TreatWarningsAsErrors, r)
	if severityErr != nil {
		// Fail closed: neither the response nor a private Raw handler is published.
		execution.output = ActionResult{}
		return errors.Join(err, severityErr)
	}
	execution.findings = append(execution.findings, extra...)
	if err == nil && conflictingActionOutput(execution.output) {
		return ErrInvalidOptions
	}
	return err
}

func conflictingActionOutput(output ActionResult) bool {
	return output.Raw != nil && !nilValue(output.Response)
}

func (e actionExecution) result(id correlation.ID, err error) commands.Result[any] {
	result := commands.NewResult(commands.Details{CorrelationID: id, Authorized: true, ValidationResults: e.findings}, serialization.Some(e.output.Response))
	if err == nil {
		return result
	}
	failure := commands.FromError[commands.NoResponse](id, err)
	// An error with no classified findings is still a failure. Never
	// publish its response or invoke Raw merely because classification
	// produced a successful-looking fragment.
	if failure.IsSuccess() {
		failure = commands.NewResult(commands.Details{
			CorrelationID: id, Authorized: true,
			ExceptionMessages: []string{boundary.InternalErrorMessage},
		}, serialization.Optional[commands.NoResponse]{})
	}
	return commands.Merge(result, failure)
}

func actionFindings(findings []validation.Result, warnings bool, r *http.Request) ([]validation.Result, error) {
	// Validate the whole set before filtering: an unsupported severity must never
	// be silently dropped by a policy that would not have retained it.
	if err := validateActionSeverities(findings); err != nil {
		return nil, err
	}
	if ignoreActionWarnings(r) {
		warnings = false
	}
	var retained []validation.Result
	for _, finding := range findings {
		if actionSeverityBlocks(finding.Severity, warnings) {
			retained = append(retained, finding.Clone())
		}
	}
	return retained, nil
}

func validateActionSeverities(findings []validation.Result) error {
	for _, finding := range findings {
		if finding.Severity < validation.Unknown || finding.Severity > validation.Error {
			return &validation.InvocationError{Cause: validation.ErrInvalidSeverity}
		}
	}
	return nil
}

func ignoreActionWarnings(r *http.Request) bool {
	ignore := headerValues(r.Header, "X-Ignore-Warnings")
	return len(ignore) == 1 && strings.EqualFold(strings.TrimSpace(ignore[0]), "true")
}

func actionSeverityBlocks(severity validation.Severity, warnings bool) bool {
	return severity == validation.Error || warnings && severity >= validation.Warning
}
