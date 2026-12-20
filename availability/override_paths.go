// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package availability

import (
	"slices"
	"strings"
)

// Segments are the module, the feature (and its sub-features) and the slice of the part, the
// segments override part paths are made of.
func (p Part) Segments() []string {
	segments := []string{}
	for _, value := range []string{p.Module, p.Feature, p.Slice} {
		for _, segment := range strings.Split(value, ".") {
			if segment != "" {
				segments = append(segments, segment)
			}
		}
	}
	return segments
}

// overrideOf decides what the overrides do to a part: off wins over on, and a path covers
// everything beneath it.
func overrideOf(part Part, overrides Overrides) Switch {
	if len(overrides.EnabledPaths) == 0 && len(overrides.DisabledPaths) == 0 {
		return SwitchNone
	}
	segments := part.Segments()
	if matchesOverridePath(segments, overrides.DisabledPaths) {
		return SwitchOff
	}
	if matchesOverridePath(segments, overrides.EnabledPaths) {
		return SwitchOn
	}
	return SwitchNone
}

func matchesOverridePath(segments, paths []string) bool {
	for _, path := range paths {
		if within(segments, path) {
			return true
		}
	}
	return false
}

// partPaths are every module, feature and slice path of the parts, as override entries name them.
func partPaths(parts []Part) []string {
	var paths []string
	for _, part := range parts {
		segments := part.Segments()
		for length := 1; length <= len(segments); length++ {
			paths = append(paths, strings.Join(segments[:length], "/"))
		}
	}
	return paths
}

// within reports whether the path segments are, or sit beneath, the "/"-separated ancestor.
func within(segments []string, ancestor string) bool {
	parts := strings.FieldsFunc(ancestor, func(c rune) bool { return c == '/' })
	return len(parts) > 0 && len(parts) <= len(segments) && slices.Equal(parts, segments[:len(parts)])
}
