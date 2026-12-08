// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package queries

import (
	"github.com/cratis/arc.go/correlation"
	boundary "github.com/cratis/arc.go/internal/pipeline"
	"github.com/cratis/arc.go/serialization"
	"github.com/cratis/arc.go/validation"
)

// Unauthorized creates a ready denied snapshot. Reason is not serialized: authorization reasons
// are free text, so the query envelope keeps them out. Availability says why with [UnavailableDenial].
func Unauthorized[R any](id correlation.ID, _ string) Result[R] {
	return NewResult(Details{CorrelationID: id, Ready: true}, serialization.Optional[R]{})
}

// UnavailableDenial denies the query and says why on the wire: NotAvailable or Suspended. Only
// availability uses it. Authorization denials stay silent, because their reasons are free text.
func UnavailableDenial[R any](id correlation.ID, reason string) Result[R] {
	return NewResult(Details{CorrelationID: id, Ready: true, AuthorizationFailureReason: reason}, serialization.Optional[R]{})
}

// Retryable reports a failure that can succeed when the same request is repeated. The message
// must be safe to show a client. It is an error and never a denial.
func Retryable[R any](id correlation.ID, message string) Result[R] {
	return NewResult(Details{CorrelationID: id, Ready: true, Authorized: true, ExceptionMessages: []string{message}, Retryable: true}, serialization.Optional[R]{})
}

// WithValidationResults creates a ready, authorized validation failure.
func WithValidationResults[R any](id correlation.ID, findings ...validation.Result) Result[R] {
	return NewResult(Details{CorrelationID: id, Ready: true, Authorized: true, ValidationResults: findings}, serialization.Optional[R]{})
}

// FromError converts joined failures independently and always redacts exceptions.
// The caller retains the original error for local errors.Is/As inspection.
func FromError[R any](id correlation.ID, err error) Result[R] {
	failure := boundary.Classify(err)
	d := Details{CorrelationID: id, Ready: true, Authorized: true, ValidationResults: failure.Findings}
	for range failure.Exceptions {
		d.ExceptionMessages = append(d.ExceptionMessages, boundary.InternalErrorMessage)
	}
	return NewResult(d, serialization.Optional[R]{})
}

// Merge ANDs authorization and appends diagnostics, retaining outer correlation
// and data presence. Pipeline finalization, not this constructor, removes failed data.
func Merge[R any](outer Result[R], fragments ...Result[any]) Result[R] {
	d := outer.Details()
	for _, fragment := range fragments {
		f := fragment.Details()
		d.Authorized = d.Authorized && f.Authorized
		d.Retryable = d.Retryable || f.Retryable
		if d.AuthorizationFailureReason == "" {
			d.AuthorizationFailureReason = f.AuthorizationFailureReason
		}
		d.ValidationResults = append(d.ValidationResults, f.ValidationResults...)
		d.ExceptionMessages = append(d.ExceptionMessages, f.ExceptionMessages...)
		if d.ExceptionStackTrace == "" {
			d.ExceptionStackTrace = f.ExceptionStackTrace
		}
	}
	return NewResult(d, outer.data)
}
func finalize[R any](r Result[R], expose bool) Result[R] {
	d := r.Details()
	if !expose {
		for i := range d.ExceptionMessages {
			d.ExceptionMessages[i] = boundary.InternalErrorMessage
		}
		d.ExceptionStackTrace = ""
	}
	if !d.Authorized || len(d.ValidationResults) > 0 || len(d.ExceptionMessages) > 0 {
		d.Ready = true
		d.ChangeSet = nil
		d.Paging = PagingInfo{}
		return NewResult(d, serialization.Optional[R]{})
	}
	return NewResult(d, r.data)
}
