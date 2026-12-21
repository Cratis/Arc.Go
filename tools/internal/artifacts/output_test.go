// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package artifacts

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type outputPathCase struct {
	name        string
	basePath    string
	outputPath  string
	setup       func(t *testing.T, parent, base, outside string)
	wantErr     bool
	errContains string
}

func TestSafeOutputPath(t *testing.T) {
	for _, test := range safeOutputPathCases() {
		t.Run(test.name, func(t *testing.T) {
			assertSafeOutputPath(t, test)
		})
	}
}

func safeOutputPathCases() []outputPathCase {
	return []outputPathCase{
		{
			name:       "normal_path_inside_base",
			outputPath: "web/nested/A.ts",
			setup: func(t *testing.T, _, base, _ string) {
				makeOutputTestDirectory(t, filepath.Join(base, "web"))
			},
		},
		{name: "base_itself"},
		{
			name:       "symlink_leaf",
			outputPath: "A.ts",
			setup: func(t *testing.T, _, base, outside string) {
				target := filepath.Join(outside, "keep")
				put(t, target, "untouched")
				symlinkOutputFixture(t, target, filepath.Join(base, "A.ts"))
			},
			wantErr:     true,
			errContains: "symlink",
		},
		{
			name:       "symlink_ancestor_below_base",
			outputPath: "web/A.ts",
			setup: func(t *testing.T, _, base, outside string) {
				symlinkOutputFixture(t, outside, filepath.Join(base, "web"))
			},
			wantErr:     true,
			errContains: "symlink",
		},
		{
			name:       "symlink_ancestor_above_base",
			basePath:   "link/module",
			outputPath: "A.ts",
			setup: func(t *testing.T, parent, _, _ string) {
				symlinkOutputFixture(t, parent, filepath.Join(parent, "link"))
			},
			wantErr:     true,
			errContains: "symlink",
		},
		{
			name:       "non_directory_ancestor",
			outputPath: "web/A.ts",
			setup: func(t *testing.T, _, base, _ string) {
				put(t, filepath.Join(base, "web"), "user")
			},
			// The OS may report ENOTDIR before the explicit ancestor check runs.
			wantErr: true,
		},
		{
			name:       "case_collision_below_base",
			outputPath: "web/A.ts",
			setup: func(t *testing.T, _, base, _ string) {
				put(t, filepath.Join(base, "web", "a.ts"), "user")
			},
			wantErr:     true,
			errContains: "case-colliding",
		},
		{
			name:       "case_collision_directory_below_base",
			outputPath: "web/A.ts",
			setup: func(t *testing.T, _, base, _ string) {
				makeOutputTestDirectory(t, filepath.Join(base, "Web"))
			},
			wantErr:     true,
			errContains: "case-colliding",
		},
		{
			name:        "traversal_outside_base",
			outputPath:  "../escape.ts",
			wantErr:     true,
			errContains: "outside trusted root",
		},
		{
			name:       "case_variant_above_base_not_scanned",
			basePath:   "MODULE",
			outputPath: "A.ts",
		},
	}
}

func newOutputTestModule(t *testing.T) string {
	t.Helper()
	path, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return path
}

func makeOutputTestDirectory(t *testing.T, path string) {
	t.Helper()
	if err := os.Mkdir(path, 0755); err != nil {
		t.Fatal(err)
	}
}

func symlinkOutputFixture(t *testing.T, target, path string) {
	t.Helper()
	if err := os.Symlink(target, path); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
}

func assertSafeOutputPath(t *testing.T, test outputPathCase) {
	t.Helper()
	parent := newOutputTestModule(t)
	base := filepath.Join(parent, "module")
	makeOutputTestDirectory(t, base)
	outside := t.TempDir()
	if test.setup != nil {
		test.setup(t, parent, base, outside)
	}
	if test.basePath != "" {
		base = filepath.Join(parent, test.basePath)
	}
	path := base
	if test.outputPath != "" {
		// Leave any traversal for safeOutputPath to clean and reject.
		path += string(filepath.Separator) + filepath.FromSlash(test.outputPath)
	}
	assertSafeOutputPathError(t, safeOutputPath(base, path), test)
}

func assertSafeOutputPathError(t *testing.T, err error, test outputPathCase) {
	t.Helper()
	if test.wantErr {
		if err == nil || !strings.Contains(err.Error(), test.errContains) {
			t.Fatalf("safeOutputPath error = %v, want an error containing %q", err, test.errContains)
		}
		return
	}
	if err != nil {
		t.Fatal(err)
	}
}

func publication(t *testing.T) (string, string, ApplicationProfile, *Graph, []ownedOutput) {
	t.Helper()
	module := newOutputTestModule(t)
	root := filepath.Join(module, "web")
	profile := ApplicationProfile{FormatVersion: GraphVersion, Name: "test"}
	graph := &Graph{Fingerprint: "fixture", Packages: []PackageDescriptor{{GoPath: "example.test/shop"}}}
	outputs := []ownedOutput{{filepath.Join(module, Filename), []byte(Header + "package shop\n")}, {filepath.Join(root, "A.ts"), []byte(Header + "export class A {}\n")}, {filepath.Join(root, "nested", "B.ts"), []byte(Header + "export class B {}\n")}}
	return module, root, profile, graph, outputs
}

func TestOwnedPublicationRefusesModuleRootCaseAlias(t *testing.T) {
	parent := newOutputTestModule(t)
	module := filepath.Join(parent, "module-ς")
	makeOutputTestDirectory(t, module)
	root := moduleRootCaseAlias(t, parent, module)

	profile := ApplicationProfile{FormatVersion: GraphVersion, Name: "test"}
	graph := &Graph{Fingerprint: "fixture"}
	outputs := []ownedOutput{{filepath.Join(root, "A.ts"), []byte(Header + "export class A {}\n")}}
	fixture := outputPublicationFixture{module: module, root: root, profile: profile, graph: graph, outputs: outputs}
	if err := fixture.publishFixture(t.Context(), false, nil); err == nil {
		t.Fatal("published TypeScript with the module directory as its output root")
	}
	entries, err := os.ReadDir(module)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("refused publication wrote to the module directory: %v", entries)
	}
}

func moduleRootCaseAlias(t *testing.T, parent, module string) string {
	t.Helper()
	moduleInfo := mustOutputStat(t, module)
	// APFS folds the final sigma to capital sigma, which strings.ToLower
	// does not fold back to final sigma. Exercise that alias so the graph's
	// lowercase collision check cannot mask a missing module-root check.
	root := filepath.Join(parent, "MODULE-Σ")
	rootInfo, err := os.Stat(root)
	if errors.Is(err, os.ErrNotExist) {
		root = filepath.Join(parent, "MODULE-ς")
		rootInfo, err = os.Stat(root)
		if errors.Is(err, os.ErrNotExist) {
			t.Skip("temporary filesystem is case-sensitive")
		}
	}
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(moduleInfo, rootInfo) {
		t.Fatalf("output root %q does not alias the module root %q", root, module)
	}

	return root
}

type outputPublicationFixture struct {
	module, root string
	profile      ApplicationProfile
	graph        *Graph
	outputs      []ownedOutput
}

func captureOutputPublication(t *testing.T, newFixture func(*testing.T) (string, string, ApplicationProfile, *Graph, []ownedOutput)) outputPublicationFixture {
	t.Helper()
	module, root, profile, graph, outputs := newFixture(t)
	return outputPublicationFixture{module: module, root: root, profile: profile, graph: graph, outputs: outputs}
}

func (p outputPublicationFixture) publishFixture(ctx context.Context, check bool, fail func(string, string) error) error {
	return publishOwned(ctx, p.module, p.root, p.profile, p.graph, "", p.outputs, check, fail)
}

func (p outputPublicationFixture) mustPublish(t *testing.T, check bool) {
	t.Helper()
	if err := p.publishFixture(t.Context(), check, nil); err != nil {
		t.Fatal(err)
	}
}

func assertOutputError(t *testing.T, err error, text string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), text) {
		t.Fatal(err)
	}
}

func assertOutputAbsent(t *testing.T, path, message string) {
	t.Helper()
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal(message, err)
	}
}

func mustOutputStat(t *testing.T, path string) os.FileInfo {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return info
}

func TestOwnedPublicationInventoryAndNoWriteCheck(t *testing.T) {
	fixture := captureOutputPublication(t, publication)
	assertOutputError(t, fixture.publishFixture(t.Context(), true, nil), "missing")
	assertOutputAbsent(t, fixture.root, "check created directory")
	fixture.mustPublish(t, false)
	first := get(t, filepath.Join(fixture.root, manifestName))
	assertUnchangedOutputPublication(t, fixture)
	assertPublicationRemovesOnlyStaleOutput(t, fixture, first)
}

func assertUnchangedOutputPublication(t *testing.T, fixture outputPublicationFixture) {
	t.Helper()
	before := mustOutputStat(t, fixture.outputs[1].Path)
	fixture.mustPublish(t, true)
	fixture.mustPublish(t, false)
	after, err := os.Stat(fixture.outputs[1].Path)
	if err != nil || before.ModTime() != after.ModTime() {
		t.Fatal("unchanged output rewritten", err)
	}
}

func assertPublicationRemovesOnlyStaleOutput(t *testing.T, fixture outputPublicationFixture, first []byte) {
	t.Helper()
	put(t, filepath.Join(fixture.root, "user", "keep.ts"), "export const keep = true;\n")
	stale := fixture.outputs[2].Path
	fixture.outputs = fixture.outputs[:2]
	assertOutputError(t, fixture.publishFixture(t.Context(), true, nil), "stale")
	if !bytes.Equal(first, get(t, filepath.Join(fixture.root, manifestName))) || len(get(t, stale)) == 0 {
		t.Fatal("check mutated inventory")
	}
	fixture.mustPublish(t, false)
	if _, err := os.Stat(stale); !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	if string(get(t, filepath.Join(fixture.root, "user", "keep.ts"))) != "export const keep = true;\n" {
		t.Fatal("deleted user file")
	}
	if err := os.Remove(fixture.outputs[1].Path); err != nil {
		t.Fatal(err)
	}
	assertOutputError(t, fixture.publishFixture(t.Context(), true, nil), "missing")
}

func TestOwnedPublicationRejectsByteIdenticalUnmanifestedDestinations(t *testing.T) {
	for _, target := range []string{"adapter", "model", "barrel"} {
		for _, hasManifest := range []bool{false, true} {
			name := target + map[bool]string{false: "/first-publication", true: "/new-manifest-entry"}[hasManifest]
			t.Run(name, func(t *testing.T) {
				fixture := captureOutputPublication(t, publication)
				barrel := ownedOutput{filepath.Join(fixture.root, "index.ts"), []byte(Header + "export * from './A';\n")}
				fixture.outputs = append(fixture.outputs, barrel)
				index := map[string]int{"adapter": 0, "model": 1, "barrel": 3}[target]
				unmanifested := fixture.outputs[index]
				if hasManifest {
					initial := append([]ownedOutput{}, fixture.outputs[:index]...)
					initial = append(initial, fixture.outputs[index+1:]...)
					seed := fixture
					seed.outputs = initial
					seed.mustPublish(t, false)
					// A refusal to add ownership must also preserve stale files.
					fixture.outputs = append(fixture.outputs[:2], fixture.outputs[3:]...)
				}
				put(t, unmanifested.Path, string(unmanifested.Content))
				before := outputInventory(t, fixture.module)
				for _, check := range []bool{false, true} {
					err := fixture.publishFixture(t.Context(), check, nil)
					if !hasUnownedPublicationRemedy(err) {
						t.Fatal("automatic adoption accepted or missing remedy", err)
					}
					assertOutputInventory(t, fixture.module, before)
				}
			})
		}
	}
}

func hasUnownedPublicationRemedy(err error) bool {
	if err == nil {
		return false
	}
	return strings.Contains(err.Error(), "no manifest ownership") && strings.Contains(err.Error(), "preserve and move")
}

func TestOwnedPublicationRejectsEditedAndUnownedFilesBeforeWrites(t *testing.T) {
	seeded := publishedFixture(t)
	for _, stale := range []bool{false, true} {
		t.Run(map[bool]string{false: "active", true: "stale"}[stale], func(t *testing.T) {
			fixture := captureOutputPublication(t, seeded)
			original := get(t, fixture.outputs[0].Path)
			put(t, fixture.outputs[1].Path, Header+"// user edit\n")
			fixture.outputs[0].Content = []byte(Header + "package changed\n")
			if stale {
				fixture.outputs = append(fixture.outputs[:1], fixture.outputs[2:]...)
			}
			if err := fixture.publishFixture(t.Context(), false, nil); err == nil || !strings.Contains(err.Error(), "modified") {
				t.Fatal(err)
			}
			if !bytes.Equal(original, get(t, fixture.outputs[0].Path)) || !bytes.Contains(get(t, filepath.Join(fixture.root, "A.ts")), []byte("user edit")) {
				t.Fatal("partial write or user edit overwritten")
			}
		})
	}
}

func TestOwnedPublicationFailureJournalAndRecovery(t *testing.T) {
	seeded := publishedFixture(t)
	for _, operation := range []string{"write", "rename", "delete", "manifest"} {
		t.Run(operation, func(t *testing.T) {
			fixture := captureOutputPublication(t, seeded)
			put(t, filepath.Join(fixture.root, "keep.ts"), "// handwritten\n")
			fixture.outputs[0].Content = []byte(Header + "package newer\n")
			fixture.outputs[1].Content = []byte(Header + "export class A { value = 1; }\n")
			fixture.outputs = fixture.outputs[:2]
			planted := errors.New("planted failure")
			if err := fixture.publishFixture(t.Context(), false, outputPublishFailure(operation, planted)); !errors.Is(err, planted) {
				t.Fatal("false success", err)
			}
			assertPublicationCheckDoesNotRepair(t, fixture)
			assertSuccessfulPublicationRecovery(t, fixture)
		})
	}
}

func outputPublishFailure(operation string, planted error) func(string, string) error {
	return func(op, path string) error {
		if op != operation {
			return nil
		}
		if operation == "manifest" || strings.HasSuffix(path, ".ts") {
			return planted
		}
		return nil
	}
}

func assertPublicationCheckDoesNotRepair(t *testing.T, fixture outputPublicationFixture) {
	t.Helper()
	journal := get(t, filepath.Join(fixture.root, journalName))
	if err := fixture.publishFixture(t.Context(), true, nil); err == nil || !strings.Contains(err.Error(), "pending") {
		t.Fatal(err)
	}
	if !bytes.Equal(journal, get(t, filepath.Join(fixture.root, journalName))) {
		t.Fatal("check repaired journal")
	}
}

func assertSuccessfulPublicationRecovery(t *testing.T, fixture outputPublicationFixture) {
	t.Helper()
	if err := fixture.publishFixture(t.Context(), false, nil); err != nil {
		t.Fatal("recovery failed", err)
	}
	fixture.mustPublish(t, true)
	if string(get(t, filepath.Join(fixture.root, "keep.ts"))) != "// handwritten\n" {
		t.Fatal("user file changed")
	}
	assertOutputAbsent(t, filepath.Join(fixture.root, journalName), "journal retained after success")
}

func TestOwnedPublicationRejectsEscapesAndUnsafeInventory(t *testing.T) {
	seeded := publishedFixture(t)
	for _, kind := range []string{"root-link", "parent-link", "stale-link", "stale-parent-link", "traversal", "case", "orphan", "scope", "unsafe-parent"} {
		t.Run(kind, func(t *testing.T) {
			fixture, sentinel := applyUnsafeOutputFixture(t, seeded, kind)
			if err := fixture.publishFixture(t.Context(), false, nil); err == nil {
				t.Fatal("unsafe publication accepted")
			}
			if string(get(t, sentinel)) != "untouched" {
				t.Fatal("escaped root")
			}
		})
	}
}

func applyUnsafeOutputFixture(t *testing.T, seeded func(*testing.T) (string, string, ApplicationProfile, *Graph, []ownedOutput), kind string) (outputPublicationFixture, string) {
	t.Helper()
	newFixture := publication
	switch kind {
	case "stale-link", "stale-parent-link", "scope":
		newFixture = seeded
	}
	fixture := captureOutputPublication(t, newFixture)
	outside := t.TempDir()
	sentinel := filepath.Join(outside, "keep")
	put(t, sentinel, "untouched")
	fixture.configureUnsafeOutput(t, kind, sentinel)
	return fixture, sentinel
}

func (fixture *outputPublicationFixture) configureUnsafeOutput(t *testing.T, kind, sentinel string) {
	t.Helper()
	outside := filepath.Dir(sentinel)
	switch kind {
	case "root-link", "parent-link", "stale-parent-link":
		fixture.linkUnsafeDirectory(t, kind, outside)
	case "stale-link":
		mustRemoveOutputFixtureFile(t, fixture.outputs[2].Path)
		mustCreateUnsafeOutputLink(t, sentinel, fixture.outputs[2].Path)
		fixture.outputs = fixture.outputs[:2]
	case "traversal":
		fixture.outputs[1].Path = filepath.Join(fixture.root, "..", "escape.ts")
	case "case":
		put(t, filepath.Join(fixture.root, "a.ts"), "user")
	case "orphan":
		put(t, filepath.Join(fixture.root, "orphan.ts"), Header+"export {};\n")
	case "scope":
		fixture.graph.Packages = append(fixture.graph.Packages, PackageDescriptor{GoPath: "extra"})
	case "unsafe-parent":
		put(t, fixture.root, "user")
	}
}

func (fixture *outputPublicationFixture) linkUnsafeDirectory(t *testing.T, kind, outside string) {
	t.Helper()
	nested := filepath.Join(fixture.root, "nested")
	switch kind {
	case "root-link":
		mustCreateUnsafeOutputLink(t, outside, fixture.root)
	case "parent-link":
		put(t, filepath.Join(fixture.root, "keep"), "user")
		mustCreateUnsafeOutputLink(t, outside, nested)
	case "stale-parent-link":
		mustRenameOutputFixtureFile(t, nested, filepath.Join(fixture.module, "saved"))
		mustCreateUnsafeOutputLink(t, outside, nested)
		fixture.outputs = fixture.outputs[:2]
	}
}

func mustCreateUnsafeOutputLink(t *testing.T, target, path string) {
	t.Helper()
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
}

func mustRemoveOutputFixtureFile(t *testing.T, path string) {
	t.Helper()
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
}

func mustRenameOutputFixtureFile(t *testing.T, from, to string) {
	t.Helper()
	if err := os.Rename(from, to); err != nil {
		t.Fatal(err)
	}
}

func TestOwnedPublicationRejectsPhysicalFileDirectoryCollisions(t *testing.T) {
	seeded := publishedFixture(t)
	for _, kind := range []string{"adapter-root", "adapter-root-ancestor", "active-ancestor", "case-ancestor", "case-directory", "stale-ancestor", "stale-case", "manifest-ancestor", "journal-ancestor"} {
		t.Run(kind, func(t *testing.T) {
			fixture := collisionOutputFixture(t, seeded, kind)
			before := outputInventory(t, fixture.module)
			for _, check := range []bool{false, true} {
				err := fixture.publishFixture(t.Context(), check, nil)
				if err == nil || !strings.Contains(err.Error(), "collision") {
					t.Fatal("physical collision accepted", err)
				}
				assertOutputInventory(t, fixture.module, before)
			}
		})
	}
}

func collisionOutputFixture(t *testing.T, seeded func(*testing.T) (string, string, ApplicationProfile, *Graph, []ownedOutput), kind string) outputPublicationFixture {
	t.Helper()
	newFixture := publication
	if strings.HasPrefix(kind, "stale-") {
		newFixture = seeded
	}
	fixture := captureOutputPublication(t, newFixture)
	if strings.HasPrefix(kind, "stale-") {
		// Missing stale files remain in the physical ownership graph.
		mustRemoveOutputFixtureFile(t, fixture.outputs[1].Path)
	}
	fixture.configureCollision(kind)
	return fixture
}

func (fixture *outputPublicationFixture) configureCollision(kind string) {
	switch kind {
	case "adapter-root", "adapter-root-ancestor":
		fixture.collideWithAdapter(kind == "adapter-root-ancestor")
	case "active-ancestor", "case-ancestor":
		ancestor := map[string]string{"active-ancestor": "A.ts", "case-ancestor": "a.ts"}[kind]
		fixture.outputs[2].Path = filepath.Join(fixture.root, ancestor, "B.ts")
	case "case-directory":
		fixture.outputs[1].Path = filepath.Join(fixture.root, "One", "A.ts")
		fixture.outputs[2].Path = filepath.Join(fixture.root, "one", "B.ts")
	case "stale-ancestor":
		fixture.outputs = append(fixture.outputs[:1], fixture.outputs[2:]...)
		fixture.outputs[1].Path = filepath.Join(fixture.root, "A.ts", "B.ts")
	case "stale-case":
		fixture.outputs[1].Path = filepath.Join(fixture.root, "a.ts")
	case "manifest-ancestor":
		fixture.outputs[1].Path = filepath.Join(fixture.root, manifestName, "A.ts")
	case "journal-ancestor":
		fixture.outputs[1].Path = filepath.Join(fixture.root, journalName, "A.ts")
	}
}

func (fixture *outputPublicationFixture) collideWithAdapter(ancestor bool) {
	fixture.root = filepath.Join(fixture.module, Filename)
	if ancestor {
		fixture.root = filepath.Join(fixture.root, "web")
	}
	fixture.outputs[1].Path = filepath.Join(fixture.root, "A.ts")
	fixture.outputs[2].Path = filepath.Join(fixture.root, "B.ts")
}

func TestOwnedPublicationCancelledBeforeAnyWrite(t *testing.T) {
	fixture := captureOutputPublication(t, publication)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := fixture.publishFixture(ctx, false, nil); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	assertOutputAbsent(t, fixture.root, "cancelled publication created directories")
}

func TestOwnedPublicationRecoveryPreservesInterveningEmptyFile(t *testing.T) {
	for _, target := range []string{"output", "manifest"} {
		t.Run(target, func(t *testing.T) {
			fixture := captureOutputPublication(t, publication)
			failure := func(op, path string) error {
				if op == "write" && strings.HasSuffix(path, "B.ts") {
					return errors.New("stop after creating A.ts")
				}
				return nil
			}
			if err := fixture.publishFixture(t.Context(), false, failure); err == nil {
				t.Fatal("false success")
			}
			if !bytes.Equal(get(t, fixture.outputs[1].Path), fixture.outputs[1].Content) {
				t.Fatal("failure did not create A.ts")
			}
			assertRecoveryPreservesEmptyOutput(t, fixture, target)
		})
	}
}

func assertRecoveryPreservesEmptyOutput(t *testing.T, fixture outputPublicationFixture, target string) {
	t.Helper()
	path := fixture.outputs[1].Path
	if target == "manifest" {
		path = filepath.Join(fixture.root, manifestName)
	}
	put(t, path, "")
	before := outputInventory(t, fixture.module)
	journal := get(t, filepath.Join(fixture.root, journalName))
	err := fixture.publishFixture(t.Context(), false, nil)
	if err == nil || !strings.Contains(err.Error(), map[string]string{"output": "edited during pending", "manifest": "manifest changed"}[target]) {
		t.Fatal("recovery accepted intervening empty file", err)
	}
	if !bytes.Equal(journal, get(t, filepath.Join(fixture.root, journalName))) {
		t.Fatal("journal changed")
	}
	assertOutputInventory(t, fixture.module, before)
	if info, err := os.Stat(path); err != nil || info.Size() != 0 {
		t.Fatal("intervening empty file removed or overwritten", err)
	}
}

// Inventory includes directories and bytes so failed preflight cannot hide a
// newly created directory, metadata file, or deleted stale output.
func outputInventory(t *testing.T, root string) map[string]string {
	t.Helper()
	inventory := map[string]string{}
	if err := filepath.WalkDir(root, func(path string, item os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		relative, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		if item.IsDir() {
			inventory[relative] = "directory"
		} else {
			inventory[relative] = "file:" + string(get(t, path))
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return inventory
}

func assertOutputInventory(t *testing.T, root string, before map[string]string) {
	t.Helper()
	after := outputInventory(t, root)
	if len(after) != len(before) {
		t.Fatalf("inventory changed: before %v, after %v", before, after)
	}
	for path, data := range before {
		if actual, exists := after[path]; !exists || actual != data {
			t.Fatalf("inventory changed at %s: before %q, after %q (exists %v)", path, data, actual, exists)
		}
	}
}

func TestOwnedPublicationRecoveryPreservesInterveningEdit(t *testing.T) {
	fixture := captureOutputPublication(t, publication)
	failure := func(op, path string) error {
		if op == "write" && strings.HasSuffix(path, "B.ts") {
			return errors.New("stop")
		}
		return nil
	}
	if err := fixture.publishFixture(t.Context(), false, failure); err == nil {
		t.Fatal("false success")
	}
	put(t, fixture.outputs[1].Path, Header+"// user edit after failure\n")
	journal := get(t, filepath.Join(fixture.root, journalName))
	if err := fixture.publishFixture(t.Context(), false, nil); err == nil {
		t.Fatal("recovery overwrote user edit")
	}
	if !bytes.Equal(journal, get(t, filepath.Join(fixture.root, journalName))) || !strings.Contains(string(get(t, fixture.outputs[1].Path)), "user edit") {
		t.Fatal("recovery destroyed evidence")
	}
}
