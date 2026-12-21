// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package artifacts

import (
	"fmt"
	"path/filepath"
	"strings"
)

func validateProfileOutputs(profile ApplicationProfile) error {
	if profile.OpenAPI != nil {
		if err := validateArtifactOut("openapi", profile.OpenAPI.Out, ".json"); err != nil {
			return err
		}
	}
	if profile.Screenplay == nil {
		return nil
	}
	return validateArtifactOut("screenplay", profile.Screenplay.Out, ".play")
}

func validateNamespaceRoots(roots []NamespaceRoot) error {
	seen := map[string]bool{}
	for _, root := range roots {
		invalid := root.Namespace == "" || seen[root.Namespace] || !safeRelative(root.Folder)
		if invalid {
			return fmt.Errorf("duplicate or unsafe namespace root %q", root.Namespace)
		}
		seen[root.Namespace] = true
	}
	return nil
}

// validateArtifactOut accepts an empty location (supplied later by a flag) or
// a safe module-relative file with the artifact's suffix. Absolute flag values
// are made module-relative by Generate before this check.
func validateArtifactOut(kind, out, suffix string) error {
	if out == "" {
		return nil
	}
	base := filepath.Base(out)
	invalid := !strings.HasSuffix(out, suffix) || reservedArtifactBase(base, suffix) || !safeRelative(out)
	if invalid {
		return fmt.Errorf("%s output %q must be a safe module-relative %s file", kind, out, suffix)
	}
	return nil
}

func reservedArtifactBase(base, suffix string) bool {
	switch base {
	case suffix, manifestName, journalName:
		return true
	}
	return false
}

func safeRelative(path string) bool {
	if path == "" {
		return true
	}
	if filepath.IsAbs(path) || strings.ContainsAny(path, "\\:\x00\n\r<>|?*") {
		return false
	}
	for _, segment := range strings.Split(filepath.ToSlash(path), "/") {
		if !safeRelativeSegment(segment) {
			return false
		}
	}
	return true
}

func safeRelativeSegment(segment string) bool {
	base := strings.ToUpper(strings.SplitN(segment, ".", 2)[0])
	reserved := isWindowsDeviceName(base)
	switch segment {
	case "..", ".", "":
		return false
	}
	return strings.TrimRight(segment, " .") == segment && !reserved
}

func isWindowsDeviceName(base string) bool {
	switch base {
	case "CON", "PRN", "AUX", "NUL":
		return true
	}
	return isNumberedWindowsDevice(base)
}

func isNumberedWindowsDevice(base string) bool {
	return len(base) == 4 && (strings.HasPrefix(base, "COM") || strings.HasPrefix(base, "LPT")) && base[3] >= '1' && base[3] <= '9'
}
