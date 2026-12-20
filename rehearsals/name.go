// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package rehearsals

import (
	"errors"
	"fmt"
	"strings"
)

var (
	// ErrInvalidName means a value is not a rehearsal name: it must match ^[A-Za-z][A-Za-z0-9-]{0,31}$
	// and must not be Production or Main in any case.
	ErrInvalidName = errors.New("invalid rehearsal name")
	// ErrDuplicate means a rehearsal is declared twice, without regard to case.
	ErrDuplicate = errors.New("duplicate rehearsal")
	// ErrUndeclared means a rehearsal is not declared by the application.
	ErrUndeclared = errors.New("undeclared rehearsal")
	// ErrInvalidDefinition means a rehearsal declares an unknown override permission, a policy
	// name with surrounding whitespace or, when the application is built, a gate that is not an
	// availability expression or a policy that is not registered.
	ErrInvalidDefinition = errors.New("invalid rehearsal definition")
)

// reserved are the names that never name a rehearsal, compared without regard to case.
var reserved = []string{"Production", "Main"}

// Name is the name of a rehearsal. The empty name is production, which is never a rehearsal.
type Name string

// ValidName reports whether value is a rehearsal name: ^[A-Za-z][A-Za-z0-9-]{0,31}$, and not
// Production or Main in any case.
func ValidName(value string) bool {
	if len(value) == 0 || len(value) > 32 {
		return false
	}
	if !letter(value[0]) {
		return false
	}
	for i := 1; i < len(value); i++ {
		if !rehearsalNameByte(value[i]) {
			return false
		}
	}
	return !isReservedName(value)
}

func isReservedName(value string) bool {
	for _, name := range reserved {
		if strings.EqualFold(name, value) {
			return true
		}
	}
	return false
}

func letter(c byte) bool { return c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' }

func rehearsalNameByte(c byte) bool { return letter(c) || c >= '0' && c <= '9' || c == '-' }

// ParseName returns value as a [Name]. It wraps [ErrInvalidName] when value is not a rehearsal name.
func ParseName(value string) (Name, error) {
	if !ValidName(value) {
		return "", fmt.Errorf("%w: %q", ErrInvalidName, value)
	}
	return Name(value), nil
}

// String returns the name as declared.
func (n Name) String() string { return string(n) }

// IsProduction reports whether the name is empty, which is production.
func (n Name) IsProduction() bool { return n == "" }

// PhysicalName is the lowercase form used in physical names, such as the ~staging suffix.
func (n Name) PhysicalName() string { return strings.ToLower(string(n)) }

// Matches reports whether other names the same rehearsal, without regard to case.
func (n Name) Matches(other string) bool { return strings.EqualFold(string(n), other) }
