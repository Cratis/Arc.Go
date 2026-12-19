// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package availability

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

func (e *evaluation) condition(ctx context.Context, condition Condition) (Outcome, error) {
	switch x := condition.(type) {
	case AllOf:
		return e.group(ctx, x.Items, Unavailable, Available)
	case AnyOf:
		return e.group(ctx, x.Items, Available, Unavailable)
	case Compare:
		return e.evaluateComparison(ctx, x)
	case Named:
		return e.evaluateNamed(ctx, x)
	default:
		return Unknown, nil
	}
}

func (e *evaluation) evaluateComparison(ctx context.Context, comparison Compare) (Outcome, error) {
	value, err := e.read(ctx, comparison.Path)
	if err != nil {
		return Unknown, err
	}
	if value == Absent {
		return Unknown, nil
	}
	return compare(comparison.Operator, value, comparison.Operands), nil
}

func (e *evaluation) evaluateNamed(ctx context.Context, condition Named) (Outcome, error) {
	named, ok := e.environment.Conditions[condition.Name]
	if !ok {
		return Unknown, nil
	}
	outcome, err := named.Evaluate(ctx, func(path string) (any, error) { return e.read(ctx, path) })
	if err != nil {
		var failure *Failure
		if errors.As(err, &failure) {
			return Unknown, err
		}
		return Unknown, &Failure{Message: fmt.Sprintf("The condition '%s' failed", condition.Name), Cause: err}
	}
	if outcome != Available && outcome != Unavailable {
		return Unknown, nil
	}
	return outcome, nil
}

func (e *evaluation) group(ctx context.Context, items []Condition, stop, start Outcome) (Outcome, error) {
	outcome := start
	for _, item := range items {
		result, err := e.condition(ctx, item)
		if err != nil {
			return Unknown, err
		}
		if result == stop {
			return stop, nil
		}
		if result == Unknown {
			outcome = Unknown
		}
	}
	return outcome, nil
}

func describe(condition Condition) string {
	switch x := condition.(type) {
	case Compare:
		if x.Operator == IsTrue {
			return x.Path
		}
		operands := make([]string, len(x.Operands))
		for i, operand := range x.Operands {
			operands[i] = fmt.Sprint(operand)
		}
		return fmt.Sprintf("%s %s %s", x.Path, x.Operator, strings.Join(operands, ", "))
	case Named:
		return x.Name
	case AllOf:
		return "all(" + describeAll(x.Items) + ")"
	case AnyOf:
		return "any(" + describeAll(x.Items) + ")"
	default:
		return ""
	}
}

func describeAll(items []Condition) string {
	described := make([]string, len(items))
	for i, item := range items {
		described[i] = describe(item)
	}
	return strings.Join(described, ", ")
}
