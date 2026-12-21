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

type outputLayout struct {
	originalModuleRoot string
	moduleRoot         string
	tsRoot             string
	tsBase             string
	manifestPath       string
	journalPath        string
	roots              map[string]string
}

func resolveOutputLayout(moduleRoot, tsRoot string, typescript bool) (outputLayout, error) {
	// go/packages can retain the OS's /var alias for the temporary module. Resolve
	// that trusted source-module spelling once; never resolve output symlinks.
	original, err := filepath.Abs(moduleRoot)
	if err != nil {
		return outputLayout{}, err
	}
	moduleRoot, err = filepath.EvalSymlinks(original)
	if err != nil {
		return outputLayout{}, err
	}
	layout := outputLayout{originalModuleRoot: original, moduleRoot: moduleRoot}
	layout.tsRoot, err = layout.normalize(tsRoot)
	if err != nil {
		return outputLayout{}, err
	}
	layout.tsBase = layout.tsRoot
	if withinRoot(moduleRoot, layout.tsRoot) {
		layout.tsBase = moduleRoot
	}
	if err := safeOutputPath(layout.tsBase, layout.tsRoot); err != nil {
		return outputLayout{}, err
	}
	if err := layout.setRoots(typescript); err != nil {
		return outputLayout{}, err
	}
	layout.manifestPath = filepath.Join(layout.tsRoot, manifestName)
	layout.journalPath = filepath.Join(layout.tsRoot, journalName)
	return layout, nil
}

func (l *outputLayout) setRoots(typescript bool) error {
	// Without TypeScript, tsRoot is only the manifest home (the module root).
	l.roots = map[string]string{"go": l.moduleRoot, openAPIRoot: l.moduleRoot, screenplayRoot: l.moduleRoot}
	if !typescript {
		return nil
	}
	if err := rejectModuleOutputRoot(l.moduleRoot, l.tsRoot); err != nil {
		return err
	}
	l.roots["ts"] = l.tsRoot
	return nil
}

func (l outputLayout) normalize(path string) (string, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	relative, err := filepath.Rel(l.originalModuleRoot, absolute)
	if err == nil && !escapesOutputRoot(relative) {
		return filepath.Join(l.moduleRoot, relative), nil
	}
	return absolute, nil
}

func (l outputLayout) destination(entry ownedEntry) (string, error) {
	root, ok := l.roots[entry.Root]
	if !ok || !validOwnedRelativePath(entry.Path) {
		return "", fmt.Errorf("unsafe owned path %q", entry.Path)
	}
	if err := entry.validateKind(); err != nil {
		return "", err
	}
	path := filepath.Join(root, filepath.FromSlash(entry.Path))
	return path, safeOutputPath(root, path)
}

func validOwnedRelativePath(path string) bool {
	return path != "" && safeRelative(path) && path != manifestName && path != journalName
}

func (entry ownedEntry) validateKind() error {
	switch entry.Root {
	case "go":
		if filepath.Base(entry.Path) != Filename {
			return fmt.Errorf("unsafe Go owned path %q", entry.Path)
		}
	case "ts":
		if !strings.HasSuffix(entry.Path, ".ts") {
			return fmt.Errorf("unsafe TypeScript owned path %q", entry.Path)
		}
	default:
		if outputRootKind(entry.Path) != entry.Root {
			return fmt.Errorf("unsafe %s owned path %q", entry.Root, entry.Path)
		}
	}
	return nil
}

func escapesOutputRoot(relative string) bool {
	return relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator))
}

// withinRoot reports exact-case containment for absolute, clean paths.
func withinRoot(base, path string) bool {
	relative, err := filepath.Rel(base, path)
	if err != nil || escapesOutputRoot(relative) {
		return false
	}
	// Rel can match components without regard to case on Windows.
	return filepath.Join(base, relative) == path
}

// rejectModuleOutputRoot compares directories after safeOutputPath has checked
// for symlinks. Distinct spellings can name the same directory on disk.
func rejectModuleOutputRoot(moduleRoot, outputRoot string) error {
	output, err := os.Lstat(outputRoot)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !output.IsDir() {
		return nil
	}
	module, err := os.Stat(moduleRoot)
	if err != nil {
		return err
	}
	if os.SameFile(module, output) {
		return fmt.Errorf("TypeScript output root must not be the module root")
	}
	return nil
}
