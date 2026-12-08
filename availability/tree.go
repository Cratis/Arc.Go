// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package availability

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// ErrTree means a name cannot be part of the availability tree.
var ErrTree = errors.New("availability tree")

var (
	reservedNames = []string{"isAvailable", "reason"}
	identifier    = regexp.MustCompile(`^[A-Za-z_$][A-Za-z0-9_$]*$`)
)

type level map[string]any

func quote(value string) string {
	return "'" + strings.ReplaceAll(strings.ReplaceAll(value, "\\", "\\\\"), "'", "\\'") + "'"
}

func key(name string) string {
	if identifier.MatchString(name) {
		return name
	}
	return quote(name)
}

func (l level) add(segments []string, name string) error {
	current := l
	for index, segment := range segments {
		where := strings.Join(segments[:index+1], ".")
		if slices.Contains(reservedNames, segment) {
			return fmt.Errorf("%w: '%s' (for %s) cannot be part of the availability tree: '%s' is a member of every node. Rename it", ErrTree, where, name, segment)
		}
		if index == len(segments)-1 {
			if _, exists := current[segment]; exists {
				return fmt.Errorf("%w: '%s' is both a part (%s) and the name of a module, feature or slice. Rename one", ErrTree, where, name)
			}
			current[segment] = name
			return nil
		}
		next, exists := current[segment]
		if !exists {
			next = level{}
			current[segment] = next
		}
		child, isLevel := next.(level)
		if !isLevel {
			return fmt.Errorf("%w: '%s' is both a part (%s) and the name of a module, feature or slice. Rename one", ErrTree, where, next)
		}
		current = child
	}
	return nil
}

func (l level) write(depth int) string {
	if len(l) == 0 {
		return "{}"
	}
	names := make([]string, 0, len(l))
	for name := range l {
		names = append(names, name)
	}
	slices.Sort(names)
	indent := strings.Repeat(" ", (depth+1)*4)
	lines := make([]string, len(names))
	for i, name := range names {
		if child, ok := l[name].(level); ok {
			lines[i] = indent + key(name) + ": " + child.write(depth+1)
		} else {
			lines[i] = indent + key(name) + ": " + quote(l[name].(string))
		}
	}
	return "{\n" + strings.Join(lines, ",\n") + "\n" + strings.Repeat(" ", depth*4) + "}"
}

// RenderTree writes the TypeScript module of the availability tree: the structure of the
// application as clients navigate it for what is available. Modules, features, sub-features
// and slices are nested objects; each command and query is the full name the server reports
// it by when it is not available. A client derives what is available at every level from the
// parts the server lists, so it needs this structure to know which parts sit below which level.
func RenderTree(parts []Part) (string, error) {
	root := level{}
	for _, part := range parts {
		segments := []string{}
		for _, segment := range append([]string{part.Module}, append(strings.Split(part.Feature, "."), part.Slice)...) {
			if segment != "" {
				segments = append(segments, segment)
			}
		}
		leaf := part.Name
		if dot := strings.LastIndex(leaf, "."); dot >= 0 {
			leaf = leaf[dot+1:]
		}
		if err := root.add(append(segments, leaf), part.Name); err != nil {
			return "", err
		}
	}
	return "/**\n * The structure of the application for availability: modules, features, sub-features and slices, with the\n" +
		" * commands and queries as the full names the server knows them by.\n * Pass it to `useAvailability` to navigate what is available.\n */\n" +
		"export const availability = " + root.write(0) + " as const;\n", nil
}
