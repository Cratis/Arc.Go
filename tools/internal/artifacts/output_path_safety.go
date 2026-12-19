// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package artifacts

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// safeOutputPath checks for symlinks and non-directory ancestors up to the
// filesystem root, but checks for case collisions only below the trusted base.
// The output roots must be in a trusted, exclusively controlled workspace.
// Mutations additionally use os.Root to contain concurrent symlink replacement.
func safeOutputPath(base, path string) error {
	base, err := filepath.Abs(base)
	if err != nil {
		return err
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	if !withinRoot(base, absolute) {
		return fmt.Errorf("%s: output outside trusted root %s", absolute, base)
	}
	return inspectOutputAncestors(base, absolute)
}

func inspectOutputAncestors(base, absolute string) error {
	scanCase := true
	for current := absolute; ; current = filepath.Dir(current) {
		if err := inspectOutputComponent(current, current != absolute); err != nil {
			return err
		}
		if filepath.Dir(current) == current {
			return nil
		}
		if current == base {
			scanCase = false
		}
		if !scanCase {
			continue
		}
		if err := rejectCaseCollision(current); err != nil {
			return err
		}
	}
}

func inspectOutputComponent(path string, ancestor bool) error {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%s: symlink output or ancestor", path)
	}
	if ancestor && !info.IsDir() {
		return fmt.Errorf("%s: unsafe output ancestor", path)
	}
	return nil
}

func rejectCaseCollision(path string) error {
	items, err := os.ReadDir(filepath.Dir(path))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	for _, item := range items {
		if strings.EqualFold(item.Name(), filepath.Base(path)) && item.Name() != filepath.Base(path) {
			return fmt.Errorf("%s: case-colliding output path", path)
		}
	}
	return nil
}
