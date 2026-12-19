// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package artifacts

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

type publicationInventory struct {
	layout        outputLayout
	physicalFiles []string
	entries       map[string]ownedEntry
	desired       map[string][]byte
	next          ownedManifest
}

type outputPlan struct {
	previous    []byte
	next        []byte
	pending     *pendingPlan
	changes     []pendingChange
	differences []string
}

func planOutput(layout outputLayout, next ownedManifest, publication outputPublication) (outputPlan, error) {
	inventory := publicationInventory{
		layout:        layout,
		physicalFiles: []string{layout.manifestPath, layout.journalPath},
		entries:       map[string]ownedEntry{},
		desired:       map[string][]byte{},
		next:          next,
	}
	if err := inventory.addOutputs(publication.outputs); err != nil {
		return outputPlan{}, err
	}
	if err := inventory.validateNewPaths(); err != nil {
		return outputPlan{}, err
	}
	base, err := inventory.readBaseline(publication.check)
	if err != nil {
		return outputPlan{}, err
	}
	return inventory.reconcile(base, publication.typescript)
}

func (entry ownedEntry) key() string { return entry.Root + ":" + entry.Path }

func (i *publicationInventory) addOutputs(outputs []ownedOutput) error {
	physical := map[string]string{}
	for _, output := range outputs {
		if err := i.addOutput(output, physical); err != nil {
			return err
		}
	}
	sort.Slice(i.next.Files, func(a, b int) bool { return i.next.Files[a].key() < i.next.Files[b].key() })
	return nil
}

func (i *publicationInventory) addOutput(output ownedOutput, physical map[string]string) error {
	entry, err := i.layout.entryFor(output)
	if err != nil {
		return err
	}
	actual, err := i.layout.destination(entry)
	if err != nil {
		return err
	}
	folded := strings.ToLower(actual)
	if prior, exists := physical[folded]; exists {
		return fmt.Errorf("case/output collision: %s and %s", prior, actual)
	}
	physical[folded] = actual
	i.physicalFiles = append(i.physicalFiles, actual)
	i.entries[entry.key()] = entry
	if output.Content == nil {
		return nil
	}
	if !ownedArtifact(entry.Root, output.Content) {
		return fmt.Errorf("%s: missing generated ownership marker", actual)
	}
	i.desired[entry.key()] = output.Content
	i.next.Files = append(i.next.Files, entry)
	return nil
}

func (l outputLayout) entryFor(output ownedOutput) (ownedEntry, error) {
	path, err := l.normalize(output.Path)
	if err != nil {
		return ownedEntry{}, err
	}
	rootKind := outputRootKind(path)
	rootDir, known := l.roots[rootKind]
	if !known {
		return ownedEntry{}, fmt.Errorf("%s: no %s output root in this publication", path, rootKind)
	}
	relative, err := filepath.Rel(rootDir, path)
	if err != nil {
		return ownedEntry{}, err
	}
	return ownedEntry{Root: rootKind, Path: filepath.ToSlash(relative), Hash: contentHash(output.Content)}, nil
}

func (i *publicationInventory) validatePaths() error {
	return validateOutputGraph([]string{i.layout.moduleRoot, i.layout.tsRoot}, i.physicalFiles)
}

func (i *publicationInventory) validateNewPaths() error {
	if err := i.validatePaths(); err != nil {
		return err
	}
	for _, path := range []string{i.layout.manifestPath, i.layout.journalPath} {
		if err := safeOutputPath(i.layout.tsRoot, path); err != nil {
			return err
		}
	}
	return nil
}

func (i *publicationInventory) reconcile(base outputBaseline, typescript bool) (outputPlan, error) {
	old, err := i.parseManifest(base.previous)
	if err != nil {
		return outputPlan{}, err
	}
	for _, entry := range old.Files {
		i.entries[entry.key()] = entry
	}
	if err := i.validatePaths(); err != nil {
		return outputPlan{}, err
	}
	if err := i.inspectTypeScriptInventory(typescript); err != nil {
		return outputPlan{}, err
	}
	plan, err := i.findChanges(base, indexOwnedEntries(old.Files))
	if err != nil {
		return outputPlan{}, err
	}
	nextBytes, err := json.MarshalIndent(i.next, "", "  ")
	if err != nil {
		return outputPlan{}, err
	}
	plan.next = append(nextBytes, '\n')
	return plan, nil
}

func indexOwnedEntries(files []ownedEntry) map[string]ownedEntry {
	entries := map[string]ownedEntry{}
	for _, entry := range files {
		entries[entry.key()] = entry
	}
	return entries
}

func (i *publicationInventory) inspectTypeScriptInventory(typescript bool) error {
	return filepath.WalkDir(i.layout.tsRoot, func(path string, item fs.DirEntry, walkErr error) error {
		if !typescript {
			// The module root is not a TypeScript inventory.
			return filepath.SkipAll
		}
		if errors.Is(walkErr, os.ErrNotExist) && path == i.layout.tsRoot {
			return nil
		}
		if walkErr != nil {
			return walkErr
		}
		return i.inspectInventoryPath(path, item)
	})
}

func (i *publicationInventory) inspectInventoryPath(path string, item fs.DirEntry) error {
	if item.Type()&os.ModeSymlink != 0 {
		return fmt.Errorf("%s: symlink in output inventory", path)
	}
	if item.IsDir() || !strings.HasSuffix(path, ".ts") {
		return nil
	}
	relative, err := filepath.Rel(i.layout.tsRoot, path)
	if err != nil {
		return err
	}
	identity := "ts:" + filepath.ToSlash(relative)
	if _, known := i.entries[identity]; known {
		return nil
	}
	data, _, err := readOutput(path)
	if err != nil {
		return err
	}
	if owned(data) {
		return fmt.Errorf("%s: generated inventory has no manifest ownership", path)
	}
	return nil
}

func (i *publicationInventory) findChanges(base outputBaseline, old map[string]ownedEntry) (outputPlan, error) {
	identities := make([]string, 0, len(i.entries))
	for identity := range i.entries {
		identities = append(identities, identity)
	}
	sort.Strings(identities)
	plan := outputPlan{previous: base.previous, pending: base.pending, changes: []pendingChange{}, differences: []string{}}
	for _, identity := range identities {
		expected, wasOwned := old[identity]
		state := plannedOutputState{virtual: base.virtual, expected: expected, wasOwned: wasOwned}
		if err := i.recordChange(&plan, i.entries[identity], state); err != nil {
			return outputPlan{}, err
		}
	}
	return plan, nil
}

type plannedOutputState struct {
	virtual  map[string][]byte
	expected ownedEntry
	wasOwned bool
}

func (s plannedOutputState) current(path string, entry ownedEntry) ([]byte, bool, error) {
	current, exists, err := readOutput(path)
	if err != nil {
		return nil, false, err
	}
	if data, overridden := s.virtual[entry.key()]; overridden {
		current = data
		exists = data != nil
	}
	if !exists {
		return current, exists, nil
	}
	if !s.wasOwned {
		return nil, false, fmt.Errorf("%s: no manifest ownership; preserve and move the existing file after review, or use fresh consumer/output roots", path)
	}
	if !ownedArtifact(entry.Root, current) || contentHash(current) != s.expected.Hash {
		return nil, false, fmt.Errorf("%s: unowned or modified generated output", path)
	}
	return current, exists, nil
}

func (i *publicationInventory) recordChange(plan *outputPlan, entry ownedEntry, state plannedOutputState) error {
	path, err := i.layout.destination(entry)
	if err != nil {
		return err
	}
	current, exists, err := state.current(path, entry)
	if err != nil {
		return err
	}
	desired := i.desired[entry.key()]
	if bytes.Equal(current, desired) {
		return nil
	}
	label := "changed"
	if !exists {
		label = "missing"
	} else if desired == nil {
		label = "stale"
	}
	plan.differences = append(plan.differences, label+": "+path)
	plan.changes = append(plan.changes, pendingChange{Entry: entry, Before: current, After: desired})
	return nil
}

func (p outputPlan) check(manifestPath string) error {
	if !bytes.Equal(p.previous, p.next) {
		p.differences = append(p.differences, "changed: "+manifestPath)
	}
	if len(p.differences) > 0 {
		sort.Strings(p.differences)
		return fmt.Errorf("generated output differs:\n%s", strings.Join(p.differences, "\n"))
	}
	return nil
}

// validateOutputGraph includes roots and every file ancestor, not just leaf
// names. A file cannot also be a directory, even if neither exists yet.
func validateOutputGraph(roots, files []string) error {
	directories := map[string]string{}
	paths := append([]string{}, roots...)
	for _, path := range files {
		paths = append(paths, filepath.Dir(path))
	}
	for _, path := range paths {
		if err := addOutputDirectories(directories, path); err != nil {
			return err
		}
	}
	return validateOutputLeaves(directories, files)
}

func addOutputDirectories(directories map[string]string, path string) error {
	for {
		folded := strings.ToLower(path)
		if prior, exists := directories[folded]; exists && prior != path {
			return fmt.Errorf("case/output directory collision: %s and %s", prior, path)
		}
		directories[folded] = path
		parent := filepath.Dir(path)
		if parent == path {
			return nil
		}
		path = parent
	}
}

func validateOutputLeaves(directories map[string]string, files []string) error {
	leaves := map[string]string{}
	for _, path := range files {
		folded := strings.ToLower(path)
		if directory, exists := directories[folded]; exists {
			return fmt.Errorf("file/directory output collision: %s and %s", path, directory)
		}
		if prior, exists := leaves[folded]; exists && prior != path {
			return fmt.Errorf("case/output collision: %s and %s", prior, path)
		}
		leaves[folded] = path
	}
	return nil
}
