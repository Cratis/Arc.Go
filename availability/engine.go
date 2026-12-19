// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package availability

import (
	"context"
	"fmt"
	"slices"
	"strings"
)

// Outcome is what an expression decides. Only Available opens a gate.
type Outcome int

// The outcomes of an expression.
const (
	Unavailable Outcome = iota
	Available
	Unknown
)

// The reasons a part is refused.
const (
	// ReasonNotAvailable means the gates of the part, or of a level above it, are closed.
	ReasonNotAvailable = "NotAvailable"
	// ReasonSuspended means an operator suspended the part, or a level above it.
	ReasonSuspended = "Suspended"
)

// Failure means the decision could not be made: a source or a value provider failed, or
// blocks refer to each other. It is never a denial.
type Failure struct {
	Message string
	Cause   error
}

func (f *Failure) Error() string {
	if f.Cause == nil {
		return f.Message
	}
	return f.Message + ": " + f.Cause.Error()
}

// Unwrap returns the cause.
func (f *Failure) Unwrap() error { return f.Cause }

// Undecided is what an audience provider returns, with a nil error, when the audiences
// cannot be decided: every For and Not is then unknown.
var Undecided = []string(nil)

// Absent is the marker a value provider returns when the value is absent.
type absentValue struct{}

// Absent is what reading a context value returns when it is not there.
var Absent = absentValue{}

// Kind is the kind of a part.
type Kind string

// The kinds of part.
const (
	Command   Kind = "command"
	ReadModel Kind = "readModel"
)

// Part is a command or a query, with the gates down its path (outermost first).
type Part struct {
	Name    string
	Kind    Kind
	Module  string
	Feature string
	Slice   string
	Gates   []Expression
	// Owner is the type that declares a query, so suspending it suspends its queries.
	Owner string
}

// Path is the module, feature and slice that are not empty, then the name, joined with "/".
func (p Part) Path() string { return PartPath(p.Module, p.Feature, p.Slice, p.Name) }

func (p Part) ownerPath() string { return PartPath(p.Module, p.Feature, p.Slice, p.Owner) }

// PartPath joins the module, feature and slice that are not empty, then the full name, with "/".
func PartPath(module, feature, slice, name string) string {
	segments := make([]string, 0, 4)
	for _, segment := range []string{module, feature, slice} {
		if segment != "" {
			segments = append(segments, segment)
		}
	}
	return strings.Join(append(segments, name), "/")
}

// Covers reports whether a suspended path covers a part: equal, a whole-segment prefix,
// or the full name of the part.
func Covers(path, partPath, name string) bool {
	return partPath == path || strings.HasPrefix(partPath, path+"/") || name == path
}

// NamedCondition is a condition decided in code.
type NamedCondition interface {
	// Evaluate decides the condition; read returns a context value by path, or Absent.
	Evaluate(ctx context.Context, read func(path string) (any, error)) (Outcome, error)
}

// Environment is what a decision reads.
type Environment struct {
	// Ambient holds the values that always come from the server (tenant, identity,
	// arguments); nothing a provider or an argument says replaces them.
	Ambient map[string]any
	// Audiences returns the audience names held. A nil result with a nil error is Undecided.
	Audiences func(context.Context) ([]string, error)
	// Values are providers of further context values by name; they return the value or Absent.
	Values map[string]func(ctx context.Context, ambient map[string]any) (any, error)
	// Blocks are the named gates of the definition.
	Blocks map[string]Expression
	// Conditions are the named conditions decided in code.
	Conditions map[string]NamedCondition
	// Suspended are the paths an operator suspended, and those a rehearsal preset suspends.
	Suspended []string
	// Grants are audiences held on top of what Audiences returns, such as a rehearsal preset's.
	Grants []string
	// Overrides are what the caller switched for its own request: they apply after suspensions
	// and before the gates, and switch audiences on or off for the gates.
	Overrides Overrides
}

// Decision is what was decided, and the causes of a closed gate (for logs, never for the caller).
type Decision struct {
	Available bool
	Suspended bool
	Causes    []string
}

// Reason is empty when available, ReasonSuspended, or ReasonNotAvailable.
func (d Decision) Reason() string {
	switch {
	case d.Available:
		return ""
	case d.Suspended:
		return ReasonSuspended
	default:
		return ReasonNotAvailable
	}
}

// Decide decides a part: a suspension first, before any gate; then every gate down the path
// must open. It returns a [*Failure] when the decision cannot be made.
func Decide(ctx context.Context, part Part, environment Environment) (Decision, error) {
	for _, suspended := range environment.Suspended {
		if part.isCoveredBy(suspended) {
			return Decision{Suspended: true}, nil
		}
	}
	switch overrideOf(part, environment.Overrides) {
	case SwitchOff:
		return Decision{Causes: []string{SwitchedOff}}, nil
	case SwitchOn:
		return Decision{Available: true}, nil
	}
	evaluation := &evaluation{environment: environment, values: map[string]any{}}
	outcome, causes, err := evaluation.all(ctx, part.Gates, nil)
	if err != nil {
		return Decision{}, err
	}
	if outcome == Available {
		return Decision{Available: true}, nil
	}
	return Decision{Causes: causes}, nil
}

func (p Part) isCoveredBy(suspension string) bool {
	if Covers(suspension, p.Path(), p.Name) {
		return true
	}
	return p.Owner != "" && Covers(suspension, p.ownerPath(), p.Owner)
}

type evaluation struct {
	environment Environment
	held        map[string]bool
	heldRead    bool
	undecided   bool
	values      map[string]any
}

func (e *evaluation) eval(ctx context.Context, expression Expression, chain []string) (Outcome, []string, error) {
	switch x := expression.(type) {
	case For:
		return e.audience(ctx, x.Audience, "for", true)
	case Not:
		return e.audience(ctx, x.Audience, "not", false)
	case When:
		return e.evaluateWhen(ctx, x)
	case With:
		return e.evaluateBlock(ctx, x, chain)
	case All:
		return e.all(ctx, x.Items, chain)
	case Any:
		return e.any(ctx, x.Items, chain)
	default:
		return Unknown, []string{fmt.Sprintf("%T", expression)}, nil
	}
}

func (e *evaluation) evaluateWhen(ctx context.Context, when When) (Outcome, []string, error) {
	outcome, err := e.condition(ctx, when.Condition)
	if err != nil {
		return Unknown, nil, err
	}
	if outcome == Available {
		return outcome, nil, nil
	}
	return outcome, []string{"when " + describe(when.Condition)}, nil
}

func (e *evaluation) evaluateBlock(ctx context.Context, with With, chain []string) (Outcome, []string, error) {
	if slices.Contains(chain, with.Block) {
		return Unknown, nil, &Failure{Message: "Blocks refer to each other: " + strings.Join(append(slices.Clone(chain), with.Block), " -> ")}
	}
	gate, ok := e.environment.Blocks[with.Block]
	if !ok {
		return Unknown, []string{"with " + with.Block}, nil
	}
	return e.eval(ctx, gate, append(slices.Clone(chain), with.Block))
}

// all is unavailable as soon as one item is, otherwise unknown when any is. An empty all holds.
func (e *evaluation) all(ctx context.Context, items []Expression, chain []string) (Outcome, []string, error) {
	return e.evaluateGroup(ctx, items, chain, Unavailable)
}

// any is available as soon as one item is, otherwise unknown when any is. An empty any holds nothing.
func (e *evaluation) any(ctx context.Context, items []Expression, chain []string) (Outcome, []string, error) {
	return e.evaluateGroup(ctx, items, chain, Available)
}

func (e *evaluation) evaluateGroup(ctx context.Context, items []Expression, chain []string, stop Outcome) (Outcome, []string, error) {
	outcome := decided(stop == Unavailable)
	var causes []string
	for _, item := range items {
		result, itemCauses, err := e.eval(ctx, item, chain)
		if err != nil {
			return Unknown, nil, err
		}
		if result == stop {
			return result, decisiveCauses(result, itemCauses), nil
		}
		if result == Unknown {
			outcome = Unknown
		}
		if stop == Available || result == Unknown {
			causes = append(causes, itemCauses...)
		}
	}
	return outcome, causes, nil
}

func decisiveCauses(outcome Outcome, causes []string) []string {
	if outcome == Available {
		return nil
	}
	return causes
}
