// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package availability

import (
	"context"
	"errors"
	"fmt"
	"reflect"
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
		if Covers(suspended, part.Path(), part.Name) || (part.Owner != "" && Covers(suspended, part.ownerPath(), part.Owner)) {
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

type evaluation struct {
	environment Environment
	held        map[string]bool
	heldRead    bool
	undecided   bool
	values      map[string]any
}

func (e *evaluation) audiences(ctx context.Context) (map[string]bool, error) {
	if !e.heldRead {
		e.heldRead = true
		names := []string{}
		if e.environment.Audiences != nil {
			var err error
			if names, err = e.environment.Audiences(ctx); err != nil {
				return nil, &Failure{Message: "The audiences could not be read", Cause: err}
			}
		}
		if names == nil {
			e.undecided = true
		} else {
			// Real grants, then the rehearsal preset, then the caller's overrides: off wins.
			e.held = make(map[string]bool, len(names))
			for _, layer := range [][]string{names, e.environment.Grants, e.environment.Overrides.EnabledAudiences} {
				for _, name := range layer {
					e.held[name] = true
				}
			}
			for _, name := range e.environment.Overrides.DisabledAudiences {
				delete(e.held, name)
			}
		}
	}
	if e.undecided {
		return nil, nil
	}
	return e.held, nil
}

func (e *evaluation) read(ctx context.Context, path string) (any, error) {
	trimmed := strings.TrimPrefix(path, "$context.")
	segments := strings.Split(trimmed, ".")
	head, rest := segments[0], segments[1:]
	var value any
	switch {
	case hasKey(e.environment.Ambient, head):
		value = e.environment.Ambient[head]
	case hasKey(e.values, head):
		value = e.values[head]
	case e.environment.Values[head] != nil:
		provided, err := e.environment.Values[head](ctx, e.environment.Ambient)
		if err != nil {
			var failure *Failure
			if errors.As(err, &failure) {
				return nil, err
			}
			return nil, &Failure{Message: fmt.Sprintf("The context value '%s' could not be read", head), Cause: err}
		}
		if provided == nil {
			provided = Absent
		}
		e.values[head] = provided
		value = provided
	default:
		return Absent, nil
	}
	if value == Absent {
		return Absent, nil
	}
	return navigate(value, rest), nil
}

func hasKey(values map[string]any, key string) bool {
	_, present := values[key]
	return present
}

func navigate(value any, segments []string) any {
	current := value
	for _, segment := range segments {
		next, ok := member(current, segment)
		if !ok {
			return Absent
		}
		current = next
	}
	if current == nil && len(segments) > 0 {
		return Absent
	}
	return current
}

// member reads a field of a map or struct by name, case-insensitively as a last resort.
func member(value any, name string) (any, bool) {
	reflected := reflect.ValueOf(value)
	for reflected.IsValid() && (reflected.Kind() == reflect.Pointer || reflected.Kind() == reflect.Interface) {
		if reflected.IsNil() {
			return nil, false
		}
		reflected = reflected.Elem()
	}
	if !reflected.IsValid() {
		return nil, false
	}
	switch reflected.Kind() {
	case reflect.Map:
		if reflected.Type().Key().Kind() != reflect.String {
			return nil, false
		}
		if found := reflected.MapIndex(reflect.ValueOf(name).Convert(reflected.Type().Key())); found.IsValid() {
			return found.Interface(), true
		}
		for _, key := range reflected.MapKeys() {
			if strings.EqualFold(key.String(), name) {
				return reflected.MapIndex(key).Interface(), true
			}
		}
	case reflect.Struct:
		for i := range reflected.NumField() {
			field := reflected.Type().Field(i)
			if field.IsExported() && (strings.EqualFold(field.Name, name) || strings.EqualFold(jsonName(field), name)) {
				return reflected.Field(i).Interface(), true
			}
		}
	default:
	}
	return nil, false
}

func jsonName(field reflect.StructField) string {
	tag, _, _ := strings.Cut(field.Tag.Get("json"), ",")
	return tag
}

func (e *evaluation) eval(ctx context.Context, expression Expression, chain []string) (Outcome, []string, error) {
	switch x := expression.(type) {
	case For:
		return e.audience(ctx, x.Audience, "for", true)
	case Not:
		return e.audience(ctx, x.Audience, "not", false)
	case When:
		outcome, err := e.condition(ctx, x.Condition)
		if err != nil {
			return Unknown, nil, err
		}
		if outcome == Available {
			return outcome, nil, nil
		}
		return outcome, []string{"when " + describe(x.Condition)}, nil
	case With:
		if slices.Contains(chain, x.Block) {
			return Unknown, nil, &Failure{Message: "Blocks refer to each other: " + strings.Join(append(slices.Clone(chain), x.Block), " -> ")}
		}
		gate, ok := e.environment.Blocks[x.Block]
		if !ok {
			return Unknown, []string{"with " + x.Block}, nil
		}
		return e.eval(ctx, gate, append(slices.Clone(chain), x.Block))
	case All:
		return e.all(ctx, x.Items, chain)
	case Any:
		return e.any(ctx, x.Items, chain)
	default:
		return Unknown, []string{fmt.Sprintf("%T", expression)}, nil
	}
}

func (e *evaluation) audience(ctx context.Context, name, kind string, holds bool) (Outcome, []string, error) {
	cause := kind + " " + name
	held, err := e.audiences(ctx)
	if err != nil {
		return Unknown, nil, err
	}
	if held == nil {
		return Unknown, []string{cause}, nil
	}
	if held[name] == holds {
		return Available, nil, nil
	}
	return Unavailable, []string{cause}, nil
}

// all is unavailable as soon as one item is, otherwise unknown when any is. An empty all holds.
func (e *evaluation) all(ctx context.Context, items []Expression, chain []string) (Outcome, []string, error) {
	outcome := Available
	var causes []string
	for _, item := range items {
		result, itemCauses, err := e.eval(ctx, item, chain)
		if err != nil {
			return Unknown, nil, err
		}
		if result == Unavailable {
			return result, itemCauses, nil
		}
		if result == Unknown {
			outcome = Unknown
			causes = append(causes, itemCauses...)
		}
	}
	return outcome, causes, nil
}

// any is available as soon as one item is, otherwise unknown when any is. An empty any holds nothing.
func (e *evaluation) any(ctx context.Context, items []Expression, chain []string) (Outcome, []string, error) {
	outcome := Unavailable
	var causes []string
	for _, item := range items {
		result, itemCauses, err := e.eval(ctx, item, chain)
		if err != nil {
			return Unknown, nil, err
		}
		if result == Available {
			return result, nil, nil
		}
		if result == Unknown {
			outcome = Unknown
		}
		causes = append(causes, itemCauses...)
	}
	return outcome, causes, nil
}

func (e *evaluation) condition(ctx context.Context, condition Condition) (Outcome, error) {
	switch x := condition.(type) {
	case AllOf:
		return e.group(ctx, x.Items, Unavailable, Available)
	case AnyOf:
		return e.group(ctx, x.Items, Available, Unavailable)
	case Compare:
		value, err := e.read(ctx, x.Path)
		if err != nil {
			return Unknown, err
		}
		if value == Absent {
			return Unknown, nil
		}
		return compare(x.Operator, value, x.Operands), nil
	case Named:
		named, ok := e.environment.Conditions[x.Name]
		if !ok {
			return Unknown, nil
		}
		outcome, err := named.Evaluate(ctx, func(path string) (any, error) { return e.read(ctx, path) })
		if err != nil {
			var failure *Failure
			if errors.As(err, &failure) {
				return Unknown, err
			}
			return Unknown, &Failure{Message: fmt.Sprintf("The condition '%s' failed", x.Name), Cause: err}
		}
		if outcome != Available && outcome != Unavailable {
			return Unknown, nil
		}
		return outcome, nil
	default:
		return Unknown, nil
	}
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

func number(value any) (float64, bool) {
	reflected := reflect.ValueOf(value)
	switch reflected.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return float64(reflected.Int()), true
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return float64(reflected.Uint()), true
	case reflect.Float32, reflect.Float64:
		return reflected.Float(), true
	default:
		return 0, false
	}
}

func equal(a, b any) bool {
	if x, ok := number(a); ok {
		if y, ok := number(b); ok {
			return x == y
		}
		return false
	}
	if _, ok := number(b); ok {
		return false
	}
	if reflect.TypeOf(a) != reflect.TypeOf(b) {
		return false
	}
	return reflect.DeepEqual(a, b)
}

func order(a, b any, holds func(int) bool) Outcome {
	if x, ok := number(a); ok {
		if y, ok := number(b); ok {
			switch {
			case x < y:
				return decided(holds(-1))
			case x > y:
				return decided(holds(1))
			default:
				return decided(holds(0))
			}
		}
	}
	if x, ok := a.(string); ok {
		if y, ok := b.(string); ok {
			return decided(holds(strings.Compare(x, y)))
		}
	}
	// A value that cannot be ordered against the operand cannot open the gate.
	return Unknown
}

func decided(holds bool) Outcome {
	if holds {
		return Available
	}
	return Unavailable
}

func compare(operator Operator, value any, operands []any) Outcome {
	if operator == IsTrue {
		return decided(value == true)
	}
	if operator != In && operator != NotIn && len(operands) == 0 {
		return Unknown
	}
	var first any
	if len(operands) > 0 {
		first = operands[0]
	}
	switch operator {
	case Equal:
		return decided(equal(value, first))
	case NotEqual:
		return decided(!equal(value, first))
	case In:
		return decided(slices.ContainsFunc(operands, func(operand any) bool { return equal(value, operand) }))
	case NotIn:
		return decided(!slices.ContainsFunc(operands, func(operand any) bool { return equal(value, operand) }))
	case GreaterThan:
		return order(value, first, func(c int) bool { return c > 0 })
	case GreaterThanOrEqual:
		return order(value, first, func(c int) bool { return c >= 0 })
	case LessThan:
		return order(value, first, func(c int) bool { return c < 0 })
	case LessThanOrEqual:
		return order(value, first, func(c int) bool { return c <= 0 })
	default:
		return Unknown
	}
}
