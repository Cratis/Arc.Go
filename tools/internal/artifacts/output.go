// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package artifacts

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

const manifestName = ".arc-gen-manifest.json"
const journalName = ".arc-gen-pending.json"
const outputFormat = 1

type ownedOutput struct {
	Path    string
	Content []byte
}
type ownedEntry struct {
	Root string `json:"root"`
	Path string `json:"path"`
	Hash string `json:"hash"`
}
type ownedManifest struct {
	Format      int          `json:"format"`
	Owner       string       `json:"owner"`
	Scope       string       `json:"scope"`
	Fingerprint string       `json:"fingerprint"`
	Files       []ownedEntry `json:"files"`
}
type pendingChange struct {
	Entry  ownedEntry `json:"entry"`
	Before []byte     `json:"before"`
	After  []byte     `json:"after"`
}
type pendingPlan struct {
	Format  int             `json:"format"`
	Before  []byte          `json:"before"`
	After   []byte          `json:"after"`
	Changes []pendingChange `json:"changes"`
}

func contentHash(data []byte) string { sum := sha256.Sum256(data); return hex.EncodeToString(sum[:]) }

// A nil journal side denotes absence, not an existing empty file.
func matchesOutput(data []byte, exists bool, expected []byte) bool {
	return exists == (expected != nil) && bytes.Equal(data, expected)
}

// withinRoot reports exact-case containment for absolute, clean paths.
func withinRoot(base, path string) bool {
	relative, err := filepath.Rel(base, path)
	if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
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
	scanCase := true
	for current := absolute; ; current = filepath.Dir(current) {
		info, err := os.Lstat(current)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if err == nil {
			if info.Mode()&os.ModeSymlink != 0 {
				return fmt.Errorf("%s: symlink output or ancestor", current)
			}
			if current != absolute && !info.IsDir() {
				return fmt.Errorf("%s: unsafe output ancestor", current)
			}
		}
		if filepath.Dir(current) == current {
			break
		}
		if current == base {
			scanCase = false
		}
		if !scanCase {
			continue
		}
		items, err := os.ReadDir(filepath.Dir(current))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		for _, item := range items {
			if strings.EqualFold(item.Name(), filepath.Base(current)) && item.Name() != filepath.Base(current) {
				return fmt.Errorf("%s: case-colliding output path", current)
			}
		}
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
		for {
			folded := strings.ToLower(path)
			if prior, exists := directories[folded]; exists && prior != path {
				return fmt.Errorf("case/output directory collision: %s and %s", prior, path)
			}
			directories[folded] = path
			parent := filepath.Dir(path)
			if parent == path {
				break
			}
			path = parent
		}
	}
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

func decodeOwned(data []byte, value any) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(value); err != nil {
		return err
	}
	if decoder.More() {
		return fmt.Errorf("trailing ownership data")
	}
	var extra any
	if err := decoder.Decode(&extra); err == nil {
		return fmt.Errorf("trailing ownership data")
	} else if !errors.Is(err, io.EOF) {
		return err
	}
	return nil
}

// Artifact kinds published beside Go adapters and TypeScript files. Their
// owned paths are module-relative so a later run can still remove them as stale.
const (
	openAPIRoot    = "openapi"
	screenplayRoot = "screenplay"
)

// outputRootKind classifies a planned output by its file name. Only these
// suffixes are publishable; everything else is TypeScript.
func outputRootKind(path string) string {
	switch {
	case filepath.Base(path) == Filename:
		return "go"
	case strings.HasSuffix(path, ".json"):
		return openAPIRoot
	case strings.HasSuffix(path, ".play"):
		return screenplayRoot
	}
	return "ts"
}

// ownedArtifact recognizes the arc-gen marker for each artifact kind. JSON has
// no comments, so an OpenAPI document carries the marker as a top-level
// x-cratis-generated member instead of a first-line comment.
func ownedArtifact(root string, data []byte) bool {
	if root != openAPIRoot {
		return owned(data)
	}
	var document map[string]json.RawMessage
	if err := json.Unmarshal(data, &document); err != nil {
		return false
	}
	var marker string
	if err := json.Unmarshal(document[openAPIGeneratedMember], &marker); err != nil {
		return false
	}
	return strings.HasPrefix(marker, "Code generated by arc-gen ") && strings.HasSuffix(marker, "; DO NOT EDIT.")
}

// publishOwned publishes Go adapters, TypeScript files and optional artifacts
// under one manifest kept in the TypeScript output root.
func publishOwned(ctx context.Context, moduleRoot, tsRoot string, profile ApplicationProfile, graph *Graph, tags string, outputs []ownedOutput, check bool, fail func(string, string) error) error {
	return publishOwnedFiles(ctx, moduleRoot, tsRoot, true, profile, graph, tags, outputs, check, fail)
}

// publishArtifacts publishes module-relative OpenAPI/Screenplay files without
// TypeScript output. The manifest lives in the module root; Go adapters keep
// their existing marker-only ownership and are never part of this manifest.
func publishArtifacts(ctx context.Context, moduleRoot string, profile ApplicationProfile, graph *Graph, tags string, outputs []ownedOutput, check bool, fail func(string, string) error) error {
	for _, output := range outputs {
		if kind := outputRootKind(output.Path); kind != openAPIRoot && kind != screenplayRoot {
			return fmt.Errorf("%s: not a publishable artifact", output.Path)
		}
	}
	return publishOwnedFiles(ctx, moduleRoot, moduleRoot, false, profile, graph, tags, outputs, check, fail)
}

func publishOwnedFiles(ctx context.Context, moduleRoot, tsRoot string, typescript bool, profile ApplicationProfile, graph *Graph, tags string, outputs []ownedOutput, check bool, fail func(string, string) error) (result error) {
	// go/packages can retain the OS's /var alias for the temporary module. Resolve
	// that trusted source-module spelling once; never resolve output symlinks.
	original, err := filepath.Abs(moduleRoot)
	if err != nil {
		return err
	}
	moduleRoot, err = filepath.EvalSymlinks(original)
	if err != nil {
		return err
	}
	normalize := func(path string) (string, error) {
		absolute, err := filepath.Abs(path)
		if err != nil {
			return "", err
		}
		relative, err := filepath.Rel(original, absolute)
		if err == nil && relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
			return filepath.Join(moduleRoot, relative), nil
		}
		return absolute, nil
	}
	tsRoot, err = normalize(tsRoot)
	if err != nil {
		return err
	}
	tsBase := tsRoot
	if withinRoot(moduleRoot, tsRoot) {
		tsBase = moduleRoot
	}
	if err := safeOutputPath(tsBase, tsRoot); err != nil {
		return err
	}
	if typescript {
		if err := rejectModuleOutputRoot(moduleRoot, tsRoot); err != nil {
			return err
		}
	}
	packages := make([]string, 0, len(graph.Packages))
	for _, pkg := range graph.Packages {
		packages = append(packages, pkg.GoPath)
	}
	sort.Strings(packages)
	scopeData, err := json.Marshal(struct {
		Packages []string
		Tags     string
	}{packages, tags})
	if err != nil {
		return err
	}
	next := ownedManifest{Format: outputFormat, Owner: profile.Name, Scope: contentHash(scopeData), Fingerprint: graph.Fingerprint, Files: []ownedEntry{}}
	if !typescript && len(outputs) == 0 {
		matches, err := moduleManifestMatches(moduleRoot, next)
		if err != nil {
			return err
		}
		if !matches {
			// An unrelated adapter-only invocation must not reconcile another
			// profile's artifacts or claim its module-root publication scope.
			return nil
		}
	}
	// Without TypeScript, tsRoot is only the manifest home (the module root).
	roots := map[string]string{"go": moduleRoot, openAPIRoot: moduleRoot, screenplayRoot: moduleRoot}
	if typescript {
		roots["ts"] = tsRoot
	}
	manifestPath, journalPath := filepath.Join(tsRoot, manifestName), filepath.Join(tsRoot, journalName)
	physicalFiles := []string{manifestPath, journalPath}
	destination := func(entry ownedEntry) (string, error) {
		root, ok := roots[entry.Root]
		if !ok || entry.Path == "" || !safeRelative(entry.Path) || entry.Path == manifestName || entry.Path == journalName {
			return "", fmt.Errorf("unsafe owned path %q", entry.Path)
		}
		if entry.Root == "go" && filepath.Base(entry.Path) != Filename {
			return "", fmt.Errorf("unsafe Go owned path %q", entry.Path)
		}
		if entry.Root == "ts" && !strings.HasSuffix(entry.Path, ".ts") {
			return "", fmt.Errorf("unsafe TypeScript owned path %q", entry.Path)
		}
		if entry.Root != "go" && entry.Root != "ts" && outputRootKind(entry.Path) != entry.Root {
			return "", fmt.Errorf("unsafe %s owned path %q", entry.Root, entry.Path)
		}
		path := filepath.Join(root, filepath.FromSlash(entry.Path))
		return path, safeOutputPath(root, path)
	}
	key := func(entry ownedEntry) string { return entry.Root + ":" + entry.Path }
	planned := map[string][]byte{}
	entries := map[string]ownedEntry{}
	physical := map[string]string{}
	for _, output := range outputs {
		path, err := normalize(output.Path)
		if err != nil {
			return err
		}
		rootKind := outputRootKind(path)
		rootDir, known := roots[rootKind]
		if !known {
			return fmt.Errorf("%s: no %s output root in this publication", path, rootKind)
		}
		relative, err := filepath.Rel(rootDir, path)
		if err != nil {
			return err
		}
		entry := ownedEntry{Root: rootKind, Path: filepath.ToSlash(relative), Hash: contentHash(output.Content)}
		actual, err := destination(entry)
		if err != nil {
			return err
		}
		folded := strings.ToLower(actual)
		if prior, exists := physical[folded]; exists {
			return fmt.Errorf("case/output collision: %s and %s", prior, actual)
		}
		physical[folded] = actual
		physicalFiles = append(physicalFiles, actual)
		entries[key(entry)] = entry
		if output.Content == nil {
			continue
		}
		if !ownedArtifact(rootKind, output.Content) {
			return fmt.Errorf("%s: missing generated ownership marker", actual)
		}
		planned[key(entry)] = output.Content
		entries[key(entry)] = entry
		next.Files = append(next.Files, entry)
	}
	sort.Slice(next.Files, func(i, j int) bool { return key(next.Files[i]) < key(next.Files[j]) })
	if err := validateOutputGraph([]string{moduleRoot, tsRoot}, physicalFiles); err != nil {
		return err
	}
	for _, path := range []string{manifestPath, journalPath} {
		if err := safeOutputPath(tsRoot, path); err != nil {
			return err
		}
	}
	previous, manifestExists, err := readOutput(manifestPath)
	if err != nil {
		return err
	}
	parseManifest := func(data []byte) (ownedManifest, error) {
		old := ownedManifest{Files: []ownedEntry{}}
		if len(data) == 0 {
			return old, nil
		}
		if err := decodeOwned(data, &old); err != nil {
			return old, fmt.Errorf("invalid ownership manifest: %w", err)
		}
		if old.Format != outputFormat || old.Owner != next.Owner || old.Scope != next.Scope {
			return old, fmt.Errorf("output root belongs to a different profile/package/build scope")
		}
		seen := map[string]bool{}
		for _, entry := range old.Files {
			path, err := destination(entry)
			if err != nil {
				return old, err
			}
			folded := strings.ToLower(path)
			if seen[folded] || len(entry.Hash) != 64 {
				return old, fmt.Errorf("invalid or duplicate manifest entry %q", entry.Path)
			}
			seen[folded] = true
			physicalFiles = append(physicalFiles, path)
		}
		return old, nil
	}
	pendingBytes, pendingExists, err := readOutput(journalPath)
	if err != nil {
		return err
	}
	var pending pendingPlan
	virtual := map[string][]byte{}
	if pendingExists {
		if check {
			return fmt.Errorf("pending publication requires reconciliation; check mode never repairs it")
		}
		if err := decodeOwned(pendingBytes, &pending); err != nil {
			return fmt.Errorf("invalid pending publication: %w", err)
		}
		if pending.Format != outputFormat {
			return fmt.Errorf("unsupported pending publication")
		}
		before, err := parseManifest(pending.Before)
		if err != nil {
			return err
		}
		after, err := parseManifest(pending.After)
		if err != nil {
			return err
		}
		if !matchesOutput(previous, manifestExists, pending.Before) && !matchesOutput(previous, manifestExists, pending.After) {
			return fmt.Errorf("manifest changed during pending publication")
		}
		hashesBefore, hashesAfter := map[string]string{}, map[string]string{}
		for _, entry := range before.Files {
			hashesBefore[key(entry)] = entry.Hash
		}
		for _, entry := range after.Files {
			hashesAfter[key(entry)] = entry.Hash
		}
		for _, change := range pending.Changes {
			path, err := destination(change.Entry)
			if err != nil {
				return err
			}
			physicalFiles = append(physicalFiles, path)
			identity := key(change.Entry)
			if _, duplicate := virtual[identity]; duplicate {
				return fmt.Errorf("duplicate pending path")
			}
			for _, side := range []struct {
				data []byte
				hash string
			}{{change.Before, hashesBefore[identity]}, {change.After, hashesAfter[identity]}} {
				if side.data == nil && side.hash == "" {
					continue
				}
				if !ownedArtifact(change.Entry.Root, side.data) || contentHash(side.data) != side.hash {
					return fmt.Errorf("pending ownership/hash mismatch: %s", path)
				}
			}
			current, exists, err := readOutput(path)
			if err != nil {
				return err
			}
			if !matchesOutput(current, exists, change.Before) && !matchesOutput(current, exists, change.After) {
				return fmt.Errorf("%s: edited during pending publication; preserve journal and restore owned bytes", path)
			}
			virtual[identity] = change.Before
		}
		previous = pending.Before
	}
	old, err := parseManifest(previous)
	if err != nil {
		return err
	}
	oldEntries := map[string]ownedEntry{}
	for _, entry := range old.Files {
		oldEntries[key(entry)] = entry
		entries[key(entry)] = entry
	}
	if err := validateOutputGraph([]string{moduleRoot, tsRoot}, physicalFiles); err != nil {
		return err
	}
	if err := filepath.WalkDir(tsRoot, func(path string, item fs.DirEntry, walkErr error) error {
		if !typescript {
			// The module root is not a TypeScript inventory.
			return filepath.SkipAll
		}
		if errors.Is(walkErr, os.ErrNotExist) && path == tsRoot {
			return nil
		}
		if walkErr != nil {
			return walkErr
		}
		if item.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("%s: symlink in output inventory", path)
		}
		if item.IsDir() || !strings.HasSuffix(path, ".ts") {
			return nil
		}
		relative, err := filepath.Rel(tsRoot, path)
		if err != nil {
			return err
		}
		identity := "ts:" + filepath.ToSlash(relative)
		if _, known := entries[identity]; known {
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
	}); err != nil {
		return err
	}
	identities := make([]string, 0, len(entries))
	for identity := range entries {
		identities = append(identities, identity)
	}
	sort.Strings(identities)
	changes := []pendingChange{}
	differences := []string{}
	for _, identity := range identities {
		entry := entries[identity]
		path, err := destination(entry)
		if err != nil {
			return err
		}
		current, exists, err := readOutput(path)
		if err != nil {
			return err
		}
		if data, overridden := virtual[identity]; overridden {
			current = data
			exists = data != nil
		}
		expected, wasOwned := oldEntries[identity]
		if exists && !wasOwned {
			return fmt.Errorf("%s: no manifest ownership; preserve and move the existing file after review, or use fresh consumer/output roots", path)
		}
		if exists {
			if !ownedArtifact(entry.Root, current) || contentHash(current) != expected.Hash {
				return fmt.Errorf("%s: unowned or modified generated output", path)
			}
		}
		desired := planned[identity]
		if bytes.Equal(current, desired) {
			continue
		}
		label := "changed"
		if !exists {
			label = "missing"
		} else if desired == nil {
			label = "stale"
		}
		differences = append(differences, label+": "+path)
		changes = append(changes, pendingChange{Entry: entry, Before: current, After: desired})
	}
	nextBytes, err := json.MarshalIndent(next, "", "  ")
	if err != nil {
		return err
	}
	nextBytes = append(nextBytes, '\n')
	if check {
		if !bytes.Equal(previous, nextBytes) {
			differences = append(differences, "changed: "+manifestPath)
		}
		if len(differences) > 0 {
			sort.Strings(differences)
			return fmt.Errorf("generated output differs:\n%s", strings.Join(differences, "\n"))
		}
		return nil
	}
	if !pendingExists && len(changes) == 0 && bytes.Equal(previous, nextBytes) {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	goRoot, err := openOutputRoot(moduleRoot, moduleRoot)
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, goRoot.Close()) }()
	tsHandle, err := openOutputRoot(tsBase, tsRoot)
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, tsHandle.Close()) }()
	// Artifact entries are module-relative, like Go adapters.
	handles := map[string]*os.Root{"go": goRoot, "ts": tsHandle, openAPIRoot: goRoot, screenplayRoot: goRoot}
	apply := func(entry ownedEntry, data []byte) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		path, err := destination(entry)
		if err != nil {
			return err
		}
		operation := "write"
		if data == nil {
			operation = "delete"
		}
		if fail != nil {
			if err := fail(operation, path); err != nil {
				return err
			}
		}
		if data == nil {
			if err := safeOutputPath(roots[entry.Root], path); err != nil {
				return err
			}
			err = handles[entry.Root].Remove(filepath.FromSlash(entry.Path))
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
			return err
		}
		if err := handles[entry.Root].MkdirAll(filepath.Dir(filepath.FromSlash(entry.Path)), 0755); err != nil {
			return err
		}
		if fail != nil {
			if err := fail("rename", path); err != nil {
				return err
			}
		}
		if err := safeOutputPath(roots[entry.Root], path); err != nil {
			return err
		}
		return writeRootOutput(handles[entry.Root], filepath.FromSlash(entry.Path), data)
	}
	if pendingExists {
		// Recover by rollback. Every live byte was checked before any mutation. A
		// failed rollback retains the same journal and is safely repeatable.
		for _, change := range pending.Changes {
			if err := apply(change.Entry, change.Before); err != nil {
				return fmt.Errorf("publication rollback failed; retain %s: %w", journalPath, err)
			}
		}
		if pending.Before == nil {
			if err := tsHandle.Remove(manifestName); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		} else if err := writeRootOutput(tsHandle, manifestName, pending.Before); err != nil {
			return err
		}
		if err := tsHandle.Remove(journalName); err != nil {
			return err
		}
	}
	if len(changes) == 0 && bytes.Equal(previous, nextBytes) {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	journal, err := json.MarshalIndent(pendingPlan{Format: outputFormat, Before: previous, After: nextBytes, Changes: changes}, "", "  ")
	if err != nil {
		return err
	}
	if err := writeRootOutput(tsHandle, journalName, append(journal, '\n')); err != nil {
		return err
	}
	for _, change := range changes {
		if err := apply(change.Entry, change.After); err != nil {
			return fmt.Errorf("publication failed; retained recovery journal %s: %w", journalPath, err)
		}
	}
	if fail != nil {
		if err := fail("manifest", manifestPath); err != nil {
			return fmt.Errorf("publication failed; retained recovery journal %s: %w", journalPath, err)
		}
	}
	if err := writeRootOutput(tsHandle, manifestName, nextBytes); err != nil {
		return fmt.Errorf("publication manifest failed; retained %s: %w", journalPath, err)
	}
	if err := tsHandle.Remove(journalName); err != nil {
		return fmt.Errorf("publication journal cleanup failed: %w", err)
	}
	return nil
}
