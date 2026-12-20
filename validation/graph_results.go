// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package validation

import (
	"context"
	"errors"
	"strings"
)

func graphContextError(err error) bool {
	return errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}

// collect treats joined branches separately and keeps InvocationError terminal.
func (w *walker) collect(results []Result, err error, path string, concept bool) error {
	if check := w.check(); check != nil {
		return errors.Join(err, check)
	}
	w.results = append(w.results, atPath(results, path, concept)...)
	if err == nil || graphContextError(err) {
		return err
	}
	if joined, ok := err.(interface{ Unwrap() []error }); ok && !terminalGraphInvocation(err) {
		return w.collectBranches(joined.Unwrap(), path, concept)
	}
	if failure, ok := err.(Failure); ok {
		w.errors = append(w.errors, &graphFailure{cause: err, results: atPath(failure.ValidationResults(), path, concept)})
		return nil
	}
	if cause := errors.Unwrap(err); cause != nil {
		return w.collectCause(err, cause, path, concept)
	}
	return err
}

func terminalGraphInvocation(err error) bool {
	_, terminal := err.(*InvocationError)
	return terminal
}

func (w *walker) collectBranches(branches []error, path string, concept bool) error {
	for _, branch := range branches {
		if stop := w.collect(nil, branch, path, concept); stop != nil {
			return stop
		}
	}
	return nil
}

func (w *walker) collectCause(err, cause error, path string, concept bool) error {
	before := len(w.errors)
	if stop := w.collect(nil, cause, path, concept); stop != nil {
		if len(w.errors) != before {
			return stop
		}
		return err
	}
	w.preserveFailureCause(before, err)
	return nil
}

// Keep outer diagnostic identities while using the mapped child findings.
func (w *walker) preserveFailureCause(before int, err error) {
	if len(w.errors) != before+1 {
		return
	}
	if failure, ok := w.errors[before].(Failure); ok {
		w.errors[before] = &graphFailure{cause: err, results: failure.ValidationResults()}
	}
}

type graphFailure struct {
	cause   error
	results []Result
}

func (e *graphFailure) Error() string               { return "model validation failed" }
func (e *graphFailure) Unwrap() error               { return e.cause }
func (e *graphFailure) ValidationResults() []Result { return cloneResults(e.results) }

func atPath(results []Result, path string, concept bool) []Result {
	results = cloneResults(results)
	for i := range results {
		results[i].Members = membersAtPath(results[i].Members, path, concept)
	}
	return results
}

func membersAtPath(members []string, path string, concept bool) []string {
	if concept && path != "" {
		return []string{path}
	}
	for j, name := range members {
		if concept && strings.EqualFold(name, "value") {
			name = ""
		}
		members[j] = member(path, name)
	}
	return members
}

func member(path, name string) string {
	if path == "" {
		return name
	}
	if name == "" {
		return path
	}
	return path + "." + name
}
