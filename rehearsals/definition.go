// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package rehearsals

import (
	"fmt"
	"slices"
	"strings"
)

// Definition is a rehearsal the application declares, with its availability preset.
type Definition struct {
	// Name is the rehearsal name; see [ValidName].
	Name Name
	// Description says what the rehearsal is for.
	Description string
	// Grants are the audiences the rehearsal grants every caller working in it. Only audiences
	// the application declares are granted.
	Grants []string
	// Suspends are the part paths (module/feature/slice, separated by "/") the rehearsal suspends.
	// A suspension is never overridable.
	Suspends []string
	// Access are the gates a caller passes to select the rehearsal outside Development:
	// availability first, then authorization. A rehearsal that declares neither cannot be
	// selected outside Development.
	Access Gates
	// Overrides says how far callers may override availability inside the rehearsal, and who
	// may. Outside Development, a rehearsal without overrides runs as declared.
	Overrides Overrides
}

// Model is a rehearsal as GET /.cratis/rehearsals lists it.
type Model struct {
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Grants      []string `json:"grants"`
	Suspends    []string `json:"suspends"`
	// Access is whether the caller may select the rehearsal: selectable, not-available (ask the
	// operator) or forbidden (ask the application owner).
	Access Access `json:"access"`
}

// Set is the rehearsals an application declares. A nil *Set declares none. It is immutable and
// safe for concurrent use.
type Set struct {
	all    []Definition
	byName map[string]Definition
}

// NewSet validates and copies the definitions. Grants and suspensions are trimmed, blank ones are
// left out and duplicates removed; suspensions also lose their surrounding "/". It wraps
// [ErrInvalidName] for a name that is not a rehearsal name, [ErrDuplicate] for a name declared
// twice without regard to case and [ErrInvalidDefinition] for an unknown override permission or a
// policy name with surrounding whitespace.
func NewSet(definitions ...Definition) (*Set, error) {
	set := &Set{byName: make(map[string]Definition, len(definitions))}
	for _, definition := range definitions {
		if !ValidName(string(definition.Name)) {
			return nil, fmt.Errorf("%w: %q", ErrInvalidName, string(definition.Name))
		}
		key := strings.ToLower(string(definition.Name))
		if _, exists := set.byName[key]; exists {
			return nil, fmt.Errorf("%w: %q", ErrDuplicate, string(definition.Name))
		}
		if definition.Overrides.Permission > PermissionWiden || !validPolicy(definition.Access.Authorize) || !validPolicy(definition.Overrides.Gates.Authorize) {
			return nil, fmt.Errorf("%w: %q", ErrInvalidDefinition, string(definition.Name))
		}
		normalized := Definition{
			Name:        definition.Name,
			Description: definition.Description,
			Grants:      clean(definition.Grants, func(value string) string { return strings.TrimSpace(value) }),
			Suspends:    clean(definition.Suspends, func(value string) string { return strings.Trim(strings.TrimSpace(value), "/") }),
			Access:      definition.Access.clone(),
			Overrides:   Overrides{Permission: definition.Overrides.Permission, Gates: definition.Overrides.Gates.clone()},
		}
		set.byName[key] = normalized
		set.all = append(set.all, normalized)
	}
	slices.SortFunc(set.all, func(a, b Definition) int { return strings.Compare(string(a.Name), string(b.Name)) })
	return set, nil
}

func validPolicy(name string) bool { return strings.TrimSpace(name) == name }

func clean(values []string, normalize func(string) string) []string {
	cleaned := make([]string, 0, len(values))
	for _, value := range values {
		value = normalize(value)
		if value != "" && !slices.Contains(cleaned, value) {
			cleaned = append(cleaned, value)
		}
	}
	return cleaned
}

// All returns copies of the declared rehearsals, sorted by name.
func (s *Set) All() []Definition {
	if s == nil {
		return []Definition{}
	}
	all := make([]Definition, len(s.all))
	for i, definition := range s.all {
		all[i] = definition.clone()
	}
	return all
}

// Len returns how many rehearsals are declared.
func (s *Set) Len() int {
	if s == nil {
		return 0
	}
	return len(s.all)
}

// Lookup returns the declared rehearsal with the name, compared without regard to case.
func (s *Set) Lookup(name string) (Definition, bool) {
	if s == nil {
		return Definition{}, false
	}
	definition, ok := s.byName[strings.ToLower(name)]
	return definition.clone(), ok
}

// Model returns the rehearsal as GET /.cratis/rehearsals lists it for a caller with the access.
func (d Definition) Model(access Access) Model {
	d = d.clone()
	return Model{Name: string(d.Name), Description: d.Description, Grants: d.Grants, Suspends: d.Suspends, Access: access}
}

func (d Definition) clone() Definition {
	d.Access = d.Access.clone()
	d.Overrides.Gates = d.Overrides.Gates.clone()
	d.Grants = slices.Clone(d.Grants)
	d.Suspends = slices.Clone(d.Suspends)
	if d.Grants == nil && d.Name != "" {
		d.Grants = []string{}
	}
	if d.Suspends == nil && d.Name != "" {
		d.Suspends = []string{}
	}
	return d
}
