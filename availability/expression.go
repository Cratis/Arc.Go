// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package availability

// Operator is the comparison of a condition.
type Operator string

// The operators of a comparison, as the availability manifest writes them.
const (
	Equal              Operator = "equal"
	NotEqual           Operator = "notEqual"
	In                 Operator = "in"
	NotIn              Operator = "notIn"
	GreaterThan        Operator = "greaterThan"
	GreaterThanOrEqual Operator = "greaterThanOrEqual"
	LessThan           Operator = "lessThan"
	LessThanOrEqual    Operator = "lessThanOrEqual"
	IsTrue             Operator = "isTrue"
)

// Condition is a condition over the context, as the availability manifest writes it.
type Condition interface{ condition() }

// Compare compares the value at Path, such as "arguments.vesselId", with Operands.
type Compare struct {
	Path     string
	Operator Operator
	Operands []any
}

// Named is a condition decided in code and registered by name.
type Named struct{ Name string }

// AllOf holds when every item holds.
type AllOf struct{ Items []Condition }

// AnyOf holds when at least one item holds.
type AnyOf struct{ Items []Condition }

func (Compare) condition() {}
func (Named) condition()   {}
func (AllOf) condition()   {}
func (AnyOf) condition()   {}

// Expression is one gate, as the availability manifest writes it: audiences, conditions,
// named blocks and their combinations.
type Expression interface{ expression() }

// For opens to those who hold the audience.
type For struct{ Audience string }

// Not opens to those who do not hold the audience.
type Not struct{ Audience string }

// When opens when the condition holds.
type When struct{ Condition Condition }

// With opens when the named block of the definition holds.
type With struct{ Block string }

// All opens when every item opens.
type All struct{ Items []Expression }

// Any opens when at least one item opens.
type Any struct{ Items []Expression }

func (For) expression()  {}
func (Not) expression()  {}
func (When) expression() {}
func (With) expression() {}
func (All) expression()  {}
func (Any) expression()  {}

// AvailableFor gates to the audiences given: holding any one of them opens the gate.
func AvailableFor(audiences ...string) Expression {
	if len(audiences) == 1 {
		return For{Audience: audiences[0]}
	}
	items := make([]Expression, len(audiences))
	for i, audience := range audiences {
		items[i] = For{Audience: audience}
	}
	return Any{Items: items}
}

// AvailableNot gates to those who do not hold the audience.
func AvailableNot(audience string) Expression { return Not{Audience: audience} }

// AvailableWith gates on a named block of the definition.
func AvailableWith(block string) Expression { return With{Block: block} }

// AvailableWhen gates on the value at path satisfying the operator against the operands.
func AvailableWhen(path string, operator Operator, operands ...any) Expression {
	return When{Condition: Compare{Path: path, Operator: operator, Operands: operands}}
}

// AllOfExpressions requires every expression to open.
func AllOfExpressions(items ...Expression) Expression { return All{Items: items} }

// AnyOfExpressions requires at least one expression to open.
func AnyOfExpressions(items ...Expression) Expression { return Any{Items: items} }
