// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package authentication

import (
	"context"
	"net/http"
	"reflect"
	"slices"

	"github.com/cratis/arc.go/identity"
)

// Handler authenticates synchronously, borrowing request data for the call only.
// Handlers must not read Body: it is shared with the caller, not cloned.
// Shared handlers must support concurrent calls and honor cancellation.
// Errors are server faults logged by the host and must not contain or wrap token
// text, credentials or header values. Use Failed for credential rejection;
// its diagnostic reason is never logged by Arc ingress.
type Handler interface {
	Authenticate(context.Context, *http.Request) (Result, error)
}

// HandlerFunc adapts a trusted authentication callback.
type HandlerFunc func(context.Context, *http.Request) (Result, error)

// Authenticate invokes f with borrowed request data.
func (f HandlerFunc) Authenticate(ctx context.Context, request *http.Request) (Result, error) {
	return f(ctx, request)
}

// Chain is immutable and concurrent-safe when its borrowed handlers are. Zero is
// an empty chain. No callback is run after a terminal success or failure.
type Chain struct {
	handlers   []Handler
	enrichment Enrichment
}

// New copies the registration slice, rejecting nil and typed-nil handlers.
func New(handlers ...Handler) (*Chain, error) {
	for _, handler := range handlers {
		if nilHandler(handler) {
			return nil, ErrInvalidHandler
		}
	}
	return &Chain{handlers: slices.Clone(handlers)}, nil
}

// Authenticate installs the supplied context on a request clone. Context, headers
// and URL are isolated from the caller; Body is shared and handlers must not read
// it. Other request data is not guaranteed isolated. Errors are infrastructure
// failures, not credential rejection.
func (c *Chain) Authenticate(ctx context.Context, request *http.Request) (Result, error) {
	if c.invalidRequest(ctx, request) {
		return Result{}, ErrInvalidRequest
	}
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	request = request.Clone(ctx)
	for _, handler := range c.handlers {
		result, err := authenticateHandler(ctx, request, handler)
		if err != nil {
			return Result{}, err
		}
		if principal, ok := result.Principal(); ok {
			return c.finishAuthentication(ctx, request, result, principal)
		}
		if result.Failure() != nil {
			return result, nil
		}
	}
	return Anonymous(), nil
}

func (c *Chain) invalidRequest(ctx context.Context, request *http.Request) bool {
	return c == nil || ctx == nil || request == nil
}

func authenticateHandler(ctx context.Context, request *http.Request, handler Handler) (Result, error) {
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	result, err := handler.Authenticate(ctx, request)
	if canceled := ctx.Err(); canceled != nil {
		return Result{}, canceled
	}
	return result, err
}

func (c *Chain) finishAuthentication(ctx context.Context, request *http.Request, result Result, principal identity.Principal) (Result, error) {
	if c.enrichment.empty() {
		return result, nil
	}
	return c.enrich(ctx, request, principal)
}

// HostPrincipal reads only trusted typed identity context metadata. It does not
// authenticate headers, JWT payloads, Basic credentials or display cookies.
func HostPrincipal() Handler {
	return HandlerFunc(func(ctx context.Context, _ *http.Request) (Result, error) {
		principal, ok := identity.PrincipalFrom(ctx)
		if !ok || !principal.IsAuthenticated() {
			return Anonymous(), nil
		}
		return Authenticated(principal)
	})
}
func nilHandler(handler Handler) bool {
	if handler == nil {
		return true
	}
	value := reflect.ValueOf(handler)
	switch value.Kind() {
	case reflect.Pointer, reflect.Func, reflect.Interface, reflect.Map, reflect.Slice, reflect.Chan:
		return value.IsNil()
	}
	return false
}
