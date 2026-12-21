// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package arc

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/cratis/arc.go/identity"
	"github.com/cratis/arc.go/internal/httptransport"
	boundary "github.com/cratis/arc.go/internal/pipeline"
	"github.com/cratis/arc.go/internal/streaming"
	"github.com/cratis/arc.go/queries"
)

func (a *Application) hubSSEEndpoint(w http.ResponseWriter, r *http.Request) {
	initial, _ := r.Context().Value(initialSSESubscriptionKey{}).(*streaming.SSEControl)
	if !a.admitSSEHubRequest(w, r, initial) {
		return
	}
	id, err := opaqueHubID()
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	owner, evidence, err := a.hubOwner(r, id, true)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	sse, err := streaming.NewSSEWriter(w, r.ProtoMajor, a.options.Observable.WriteTimeout)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), a.options.Observable.ConnectionLifetime)
	defer cancel()
	c, err := a.newSSEHubConnection(r, ctx, cancel, id, owner, sse)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	if err := a.registerHub(c); err != nil {
		// Construction starts no worker; close before returning to release state.
		_ = c.writer.Close(ctx)
		w.WriteHeader(hubControlStatus(err))
		return
	}
	defer func() { a.cleanupSSEHub(ctx, c) }()
	a.setHubCookie(w, r, id, evidence)
	a.runSSEHub(ctx, c, sse, initial)
}

func (a *Application) admitSSEHubRequest(w http.ResponseWriter, r *http.Request, initial *streaming.SSEControl) bool {
	if initial == nil && !a.hubOriginAllowed(r) {
		w.WriteHeader(http.StatusForbidden)
		return false
	}
	a.expireHubCookies(w, r)
	if r.Method == "HEAD" {
		w.WriteHeader(http.StatusOK)
		return false
	}
	return true
}

func (a *Application) newSSEHubConnection(r *http.Request, ctx context.Context, cancel context.CancelFunc, id string, owner streaming.ConnectionOwner, sse *streaming.SSEWriter) (*hubConnection, error) {
	subscriptions, err := streaming.NewSubscriptions(ctx, streaming.SubscriptionOptions{MaxIDs: a.options.Observable.MaxQueryIDs, MaxOperations: a.options.Observable.MaxSubscriptions})
	if err != nil {
		return nil, err
	}
	principal, _ := identity.PrincipalFrom(r.Context())
	c := &hubConnection{frameOverhead: 8, id: id, peer: actualPeer(r), anonymous: !principal.IsAuthenticated(), owner: owner, ctx: ctx, cancel: cancel, subscriptions: subscriptions, workers: map[*streaming.Operation]*hubWorker{}, joinGate: make(chan struct{}, 1), connected: make(chan struct{})}
	c.writer, err = streaming.NewWriter(ctx, streaming.WriterOptions{
		MaxJobs: a.options.Observable.MaxOutboundJobs, MaxFrameBytes: a.options.HTTP.MaxResponseBytes,
		MaxQueuedBytes: a.options.Observable.MaxQueuedBytes, Application: a.hubs.budget, Owners: subscriptions,
		KeepAliveInterval: a.options.Observable.KeepAliveInterval,
		KeepAlive: func(ctx context.Context) error {
			return a.writeSSEHubKeepAlive(ctx, c, sse)
		},
	}, sse.Write)
	return c, err
}

func (a *Application) writeSSEHubKeepAlive(ctx context.Context, c *hubConnection, sse *streaming.SSEWriter) error {
	select {
	case <-c.connected:
	default:
		return nil
	}
	timestamp := a.options.Clock().UnixMilli()
	body, err := encode(ctx, streaming.Message{Type: "Ping", Timestamp: &timestamp})
	if err != nil {
		return err
	}
	if int64(len(body))+8 > a.options.HTTP.MaxResponseBytes {
		return streaming.ErrFrameCapacity
	}
	return sse.Write(ctx, body)
}

func (a *Application) cleanupSSEHub(ctx context.Context, c *hubConnection) {
	cleanup, stop, err := boundary.CleanupContext(ctx, a.options.Observable.CloseGrace)
	if err == nil {
		defer stop()
		err = a.closeHub(cleanup, c)
	}
	if err != nil && !errors.Is(err, context.Canceled) {
		a.hostFailure(ctx, "observable hub cleanup failed", err)
	}
	// ResponseWriter must not outlive ServeHTTP, even if cleanup times out.
	// Actual writes have deadlines; Shutdown can still return its own timeout.
	<-c.writer.Done()
}

func (a *Application) runSSEHub(ctx context.Context, c *hubConnection, sse *streaming.SSEWriter, initial *streaming.SSEControl) {
	if err := sse.Start(); err != nil {
		_ = c.writer.Close(ctx)
		return
	}
	go func() {
		if err := c.writer.Run(); err != nil && !errors.Is(err, context.Canceled) {
			a.hostFailure(ctx, "observable hub writer failed", err)
		}
	}()
	if err := a.connectSSEHub(c, initial); err != nil {
		return
	}
	select {
	case <-ctx.Done():
	case <-c.writer.Done():
	}
}

func hubControlStatus(err error) int {
	switch {
	case err == nil:
		return http.StatusOK
	case errors.Is(err, streaming.ErrCapacity), errors.Is(err, queries.ErrObservationCapacity):
		return http.StatusTooManyRequests
	case errors.Is(err, streaming.ErrDraining), errors.Is(err, queries.ErrObservationsStopping), errors.Is(err, ErrShuttingDown), errors.Is(err, ErrStopped):
		return http.StatusServiceUnavailable
	case errors.Is(err, streaming.ErrControl), errors.Is(err, streaming.ErrRevision):
		return http.StatusBadRequest
	default:
		return http.StatusInternalServerError
	}
}
func (a *Application) hubSSEControl(w http.ResponseWriter, r *http.Request, subscribe bool) {
	if !a.hubOriginAllowed(r) {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	a.expireHubCookies(w, r)
	read := a.readHubControlBody(w, r)
	if read.err != nil {
		w.WriteHeader(read.status)
		return
	}
	body := read.data
	if subscribe {
		var admitted bool
		body, admitted = a.admitSSESubscribeControl(w, r, body)
		if !admitted {
			return
		}
	}
	control, err := streaming.ParseSSEControl(body, subscribe)
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	c := a.resolveSSEHub(r, control.ConnectionID)
	if c == nil {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	if !subscribe {
		w.WriteHeader(hubControlStatus(c.subscriptions.Unsubscribe(control.QueryID, control.Revision)))
		return
	}
	a.writeSSESubscribeStatus(w, r, c, control)
}

func (a *Application) readHubControlBody(w http.ResponseWriter, r *http.Request) hubBody {
	// The ingress may already have read the body once (after the origin check); never read it twice.
	read, cached := r.Context().Value(hubBodyKey{}).(hubBody)
	if !cached {
		read.data, read.status, read.err = httptransport.ReadBody(w, r, a.options.HTTP.MaxBodyBytes)
	}
	return read
}

func (a *Application) admitSSESubscribeControl(w http.ResponseWriter, r *http.Request, body []byte) ([]byte, bool) {
	routing, err := streaming.PeekSubscribeRouting(body)
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return nil, false
	}
	registration, known := a.queries.Lookup(queries.FullyQualifiedQueryName(routing.QueryName))
	if !known || !registration.RequiresCallerIdentity() {
		return body, true
	}
	if a.refuseHubCallerIdentity(w, r, registration, routing, body) {
		return nil, false
	}
	return registration.StripCallerIdentityJSON(body, "request", "arguments"), true
}

func (a *Application) resolveSSEHub(r *http.Request, connectionID string) *hubConnection {
	owner, _, err := a.hubOwner(r, connectionID, false)
	if err != nil {
		return nil
	}
	c := a.resolveHub(connectionID, owner)
	if c == nil || c.websocket {
		return nil
	}
	return c
}

func (a *Application) writeSSESubscribeStatus(w http.ResponseWriter, r *http.Request, c *hubConnection, control streaming.SSEControl) {
	admitted, err := a.startSSESubscription(c, control, r.Context())
	if err != nil || admitted == nil {
		w.WriteHeader(hubControlStatus(err))
		return
	}
	select {
	case status := <-admitted:
		w.WriteHeader(status)
	case <-r.Context().Done():
		return
	}
}

func (a *Application) startSSESubscription(c *hubConnection, control streaming.SSEControl, request context.Context) (<-chan int, error) {
	operation, replaced, worker, err := a.reserveHub(c, control)
	if err != nil || operation == nil {
		return nil, err
	}
	ctx := hubSubscriptionContext(operation.Context(), request, UILanguage(c.ctx))
	// The GET connection retains and joins the worker. Only POST waits for
	// admission, so the worker must be able to send even without a reader.
	admitted := make(chan int, 1)
	go a.runHubSubscription(c, operation, replaced, worker, ctx, *control.Request, admitted)
	return admitted, nil
}
func hubRequest(input streaming.SubscriptionRequest) (queries.Request, queries.TransferMode, error) {
	parameters := queries.Parameters{Paging: hubPaging(input), Sorting: hubSorting(input)}
	mode := queries.Legacy
	if input.TransferMode != nil {
		switch strings.ToLower(*input.TransferMode) {
		case "full":
			mode = queries.Full
		case "delta":
			mode = queries.Delta
		}
	}
	request, err := queries.ReadHub(input.Arguments, parameters)
	return request, mode, err
}

func hubPaging(input streaming.SubscriptionRequest) queries.Paging {
	if input.PageSize == nil {
		return queries.Paging{}
	}
	paging := queries.Paging{Size: queries.PageSize(*input.PageSize), IsPaged: true}
	if input.Page != nil {
		paging.Page = queries.PageNumber(*input.Page)
	}
	return paging
}

func hubSorting(input streaming.SubscriptionRequest) queries.Sorting {
	// The hub differs from QUERY: both sorting fields must be supplied, and
	// every non-desc textual direction selects ascending in the reference.
	if input.SortBy == nil || *input.SortBy == "" {
		return queries.Sorting{}
	}
	if input.SortDirection == nil || *input.SortDirection == "" {
		return queries.Sorting{}
	}
	direction := queries.Ascending
	if strings.EqualFold(*input.SortDirection, "desc") {
		direction = queries.Descending
	}
	return queries.Sorting{Field: queries.SortField(*input.SortBy), Direction: direction}
}

func (a *Application) runHubSubscription(c *hubConnection, operation, replaced *streaming.Operation, worker *hubWorker, ctx context.Context, input streaming.SubscriptionRequest, admitted chan<- int) {
	opening := true
	defer func() {
		if opening {
			a.hubOpeningFinished(c)
		}
		a.finishHubSubscription(ctx, c, operation, worker)
	}()
	if !awaitHubSubscription(ctx, c, operation, replaced, admitted) {
		return
	}
	// Defence in depth: the control request already refused an unidentified caller with 403.
	if registration, known := a.queries.Lookup(queries.FullyQualifiedQueryName(input.QueryName)); known && !registration.CallerIdentityAvailable(ctx) {
		admitted <- http.StatusForbidden
		_ = a.sendHub(c, operation, streaming.Message{Type: "Unauthorized"}, true)
		return
	}
	request, mode, err := hubRequest(input)
	if err != nil {
		admitted <- http.StatusBadRequest
		return
	}
	p, ok := a.Queries().(queries.ObservablePipeline)
	if !ok {
		admitted <- http.StatusInternalServerError
		return
	}
	joined := make(chan struct{})
	worker.cleanupJoined = joined
	openContext, lease := boundary.WithObservationAdmission(ctx, func() { close(joined) })
	var admission queries.Result[any]
	worker.observation, admission, err = p.Open(openContext, queries.FullyQualifiedQueryName(input.QueryName), request)
	lease.ReleaseUnused()
	a.hubOpeningFinished(c)
	opening = false
	if worker.observation == nil {
		a.rejectHubSubscription(c, operation, admitted, admission, err)
		return
	}
	admitted <- http.StatusOK
	a.runHubObservation(ctx, c, operation, worker.observation, mode)
}

func awaitHubSubscription(ctx context.Context, c *hubConnection, operation, replaced *streaming.Operation, admitted chan<- int) bool {
	// Cookie names can reveal an ID before Connected is flushed. Early controls
	// may reserve bounded state, but source activation waits for its acknowledgement.
	select {
	case <-c.connected:
	case <-ctx.Done():
		admitted <- http.StatusOK
		return false
	}
	// Legacy frames already in flight cannot be retracted. Fence before invoking
	// the successor source so no old legacy frame trails its initial snapshot.
	if replaced != nil && replaced.Revision() == nil {
		if err := c.writer.Fence(operation.Context()); err != nil {
			admitted <- http.StatusOK
			return false
		}
	}
	if !c.subscriptions.Owns(operation) {
		admitted <- http.StatusOK
		return false
	}
	return true
}

func (a *Application) rejectHubSubscription(c *hubConnection, operation *streaming.Operation, admitted chan<- int, admission queries.Result[any], err error) {
	if !admission.Details().Authorized {
		admitted <- http.StatusUnauthorized
		_ = a.sendHub(c, operation, streaming.Message{Type: "Unauthorized"}, true)
		return
	}
	status := hubControlStatus(err)
	if status == http.StatusInternalServerError {
		status = http.StatusOK
	}
	admitted <- status
	_ = a.sendHub(c, operation, streaming.Message{Type: "Error", Payload: "Unable to open observable query."}, true)
}

func (a *Application) closeHubObservation(ctx context.Context, worker *hubWorker) error {
	if worker.observation == nil {
		return nil
	}
	cleanup, cancel, err := boundary.CleanupContext(ctx, a.options.Observable.CloseGrace)
	if err != nil {
		return err
	}
	err = worker.observation.Close(cleanup)
	cancel()
	return err
}

func (a *Application) finishHubSubscription(ctx context.Context, c *hubConnection, operation *streaming.Operation, worker *hubWorker) {
	cleanupErr := a.closeHubObservation(ctx, worker)
	if cleanupErr != nil {
		a.hostFailure(ctx, "observable hub subscription cleanup failed", cleanupErr)
	}
	joined := joinedHubCleanup(cleanupErr)
	if worker.cleanupJoined != nil {
		select {
		case <-worker.cleanupJoined:
		default:
			joined = false
		}
	}
	close(worker.done)
	if joined {
		a.hubJoined(c, operation)
	}
}

func (a *Application) runHubObservation(ctx context.Context, c *hubConnection, operation *streaming.Operation, observation *queries.Observation, mode queries.TransferMode) {
	err := observation.Run(ctx, queries.ObservationOptions{TransferMode: mode, MaxBaselineBytes: a.options.HTTP.MaxResponseBytes, ReserveBaseline: c.writer.ReserveBaseline}, func(result queries.Result[any]) error {
		if !result.Details().Authorized {
			return a.sendHub(c, operation, streaming.Message{Type: "Unauthorized"}, true)
		}
		if result.HasExceptions() {
			return a.sendHub(c, operation, streaming.Message{Type: "Error", Payload: "Unable to deliver observable query result."}, true)
		}
		return a.sendHub(c, operation, streaming.Message{Type: "QueryResult", Payload: result}, false)
	})
	if shouldReportHubObservationFailure(ctx, err) {
		a.hostFailure(ctx, "observable hub subscription failed", err)
	}
}

func shouldReportHubObservationFailure(ctx context.Context, err error) bool {
	return err != nil && ctx.Err() == nil && !errors.Is(err, streaming.ErrObsolete) && !errors.Is(err, streaming.ErrWriterClosed)
}

func (a *Application) sendHub(c *hubConnection, operation *streaming.Operation, message streaming.Message, terminal bool) error {
	ctx := c.ctx
	if operation != nil {
		ctx = operation.Context()
		message.QueryID, message.Revision = operation.QueryID(), operation.Revision()
	}
	body, err := encode(ctx, message)
	if err != nil || int64(len(body))+c.frameOverhead > a.options.HTTP.MaxResponseBytes {
		return a.sendHubFallback(ctx, c, operation, err)
	}
	if terminal {
		return c.writer.DeliverTerminal(ctx, body, operation)
	}
	return c.writer.Deliver(ctx, body, operation)
}

func (a *Application) sendHubFallback(ctx context.Context, c *hubConnection, operation *streaming.Operation, err error) error {
	if err == nil {
		err = streaming.ErrFrameCapacity
	}
	if operation == nil {
		return err
	}
	fallback, fallbackErr := encode(ctx, streaming.Message{Type: "Error", QueryID: operation.QueryID(), Revision: operation.Revision(), Payload: "Unable to deliver observable query result."})
	if fallbackErr == nil && int64(len(fallback))+c.frameOverhead <= a.options.HTTP.MaxResponseBytes {
		fallbackErr = c.writer.DeliverTerminal(ctx, fallback, operation)
	}
	return errors.Join(err, fallbackErr)
}

// hubBody is a hub control body the ingress already read, with the status ReadBody gave it.
type hubBody struct {
	data   []byte
	status int
	err    error
}
type hubBodyKey struct{}

// hubCallerIdentityQuery leniently reads the query a hub control names, under envelope (request for
// SSE, payload for WebSocket), and reports its registration when it takes caller-identity parameters.
// The strict parser still validates everything afterwards; this only decides the earlier refusal.
func (a *Application) hubCallerIdentityQuery(body []byte, envelope string) (queries.Registration, bool) {
	var raw map[string]json.RawMessage
	if streaming.RejectAmbiguousEnvelope(body, envelope) != nil || json.Unmarshal(body, &raw) != nil {
		return queries.Registration{}, false
	}
	for key, value := range raw {
		if !strings.EqualFold(key, envelope) {
			continue
		}
		var request struct {
			QueryName string `json:"queryName"`
		}
		if json.Unmarshal(value, &request) != nil {
			return queries.Registration{}, false
		}
		registration, known := a.queries.Lookup(queries.FullyQualifiedQueryName(request.QueryName))
		return registration, known && registration.RequiresCallerIdentity()
	}
	return queries.Registration{}, false
}

// refuseHubCallerIdentity answers 403 and an Unauthorized hub message to an unidentified SSE
// subscriber before any argument is parsed or counted. It acts only for a connection the caller owns.
func (a *Application) refuseHubCallerIdentity(w http.ResponseWriter, r *http.Request, registration queries.Registration, peek streaming.SubscribeRouting, body []byte) bool {
	if peek.ConnectionID == "" || peek.QueryID == "" {
		return false
	}
	c := a.resolveSSEHub(r, peek.ConnectionID)
	if c == nil || registration.CallerIdentityAvailable(hubSubscriptionContext(c.ctx, r.Context(), "")) {
		return false
	}
	_ = a.sendHub(c, nil, streaming.Message{Type: "Unauthorized", QueryID: peek.QueryID, Revision: hubPeekRevision(body)}, false)
	w.WriteHeader(http.StatusForbidden)
	return true
}

// hubPeekRevision returns the subscription revision of a control body when it is valid, else nil, so
// a refusal that never reaches the strict parser still echoes the revision it was sent for.
func hubPeekRevision(body []byte) *streaming.Revision {
	var peek struct {
		Revision *streaming.Revision `json:"revision"`
	}
	if json.Unmarshal(body, &peek) != nil || peek.Revision == nil || !peek.Revision.Valid() {
		return nil
	}
	return peek.Revision
}
