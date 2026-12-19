// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package artifacts

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

func (p outputPlan) unchanged() bool {
	return len(p.changes) == 0 && bytes.Equal(p.previous, p.next)
}

func (p outputPlan) apply(ctx context.Context, layout outputLayout, fail func(string, string) error) (result error) {
	if p.pending == nil && p.unchanged() {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	goRoot, err := openOutputRoot(layout.moduleRoot, layout.moduleRoot)
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, goRoot.Close()) }()
	tsHandle, err := openOutputRoot(layout.tsBase, layout.tsRoot)
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, tsHandle.Close()) }()
	// Artifact entries are module-relative, like Go adapters.
	writer := outputWriter{
		layout:   layout,
		manifest: tsHandle,
		handles:  map[string]*os.Root{"go": goRoot, "ts": tsHandle, openAPIRoot: goRoot, screenplayRoot: goRoot},
		fail:     fail,
	}
	return writer.publish(ctx, p)
}

type outputWriter struct {
	layout   outputLayout
	manifest *os.Root
	handles  map[string]*os.Root
	fail     func(string, string) error
}

func (w outputWriter) publish(ctx context.Context, plan outputPlan) error {
	if plan.pending != nil {
		if err := w.rollback(ctx, plan.pending); err != nil {
			return err
		}
	}
	if plan.unchanged() {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	journal, err := json.MarshalIndent(pendingPlan{Format: outputFormat, Before: plan.previous, After: plan.next, Changes: plan.changes}, "", "  ")
	if err != nil {
		return err
	}
	if err := writeRootOutput(w.manifest, journalName, append(journal, '\n')); err != nil {
		return err
	}
	for _, change := range plan.changes {
		if err := w.apply(ctx, change.Entry, change.After); err != nil {
			return fmt.Errorf("publication failed; retained recovery journal %s: %w", w.layout.journalPath, err)
		}
	}
	return w.finish(plan.next)
}

func (w outputWriter) finish(next []byte) error {
	if err := w.beforeOperation("manifest", w.layout.manifestPath); err != nil {
		return fmt.Errorf("publication failed; retained recovery journal %s: %w", w.layout.journalPath, err)
	}
	if err := writeRootOutput(w.manifest, manifestName, next); err != nil {
		return fmt.Errorf("publication manifest failed; retained %s: %w", w.layout.journalPath, err)
	}
	if err := w.manifest.Remove(journalName); err != nil {
		return fmt.Errorf("publication journal cleanup failed: %w", err)
	}
	return nil
}

func (w outputWriter) rollback(ctx context.Context, pending *pendingPlan) error {
	// Recover by rollback. Every live byte was checked before any mutation. A
	// failed rollback retains the same journal and is safely repeatable.
	for _, change := range pending.Changes {
		if err := w.apply(ctx, change.Entry, change.Before); err != nil {
			return fmt.Errorf("publication rollback failed; retain %s: %w", w.layout.journalPath, err)
		}
	}
	if err := w.restoreManifest(pending.Before); err != nil {
		return err
	}
	return w.manifest.Remove(journalName)
}

func (w outputWriter) restoreManifest(before []byte) error {
	if before != nil {
		return writeRootOutput(w.manifest, manifestName, before)
	}
	err := w.manifest.Remove(manifestName)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

func (w outputWriter) beforeOperation(operation, path string) error {
	if w.fail != nil {
		return w.fail(operation, path)
	}
	return nil
}

func (w outputWriter) apply(ctx context.Context, entry ownedEntry, data []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	path, err := w.layout.destination(entry)
	if err != nil {
		return err
	}
	operation := "write"
	if data == nil {
		operation = "delete"
	}
	if err := w.beforeOperation(operation, path); err != nil {
		return err
	}
	if data == nil {
		return w.remove(entry, path)
	}
	return w.write(entry, path, data)
}

func (w outputWriter) remove(entry ownedEntry, path string) error {
	if err := safeOutputPath(w.layout.roots[entry.Root], path); err != nil {
		return err
	}
	err := w.handles[entry.Root].Remove(filepath.FromSlash(entry.Path))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

func (w outputWriter) write(entry ownedEntry, path string, data []byte) error {
	if err := w.handles[entry.Root].MkdirAll(filepath.Dir(filepath.FromSlash(entry.Path)), 0755); err != nil {
		return err
	}
	if err := w.beforeOperation("rename", path); err != nil {
		return err
	}
	if err := safeOutputPath(w.layout.roots[entry.Root], path); err != nil {
		return err
	}
	return writeRootOutput(w.handles[entry.Root], filepath.FromSlash(entry.Path), data)
}
