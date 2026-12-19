// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package artifacts

import (
	"fmt"
	"strings"
)

type outputBaseline struct {
	previous []byte
	pending  *pendingPlan
	virtual  map[string][]byte
}

type outputSnapshot struct {
	data   []byte
	exists bool
}

func (s outputSnapshot) matches(before, after []byte) bool {
	return matchesOutput(s.data, s.exists, before) || matchesOutput(s.data, s.exists, after)
}

func (i *publicationInventory) readBaseline(check bool) (outputBaseline, error) {
	previous, manifestExists, err := readOutput(i.layout.manifestPath)
	if err != nil {
		return outputBaseline{}, err
	}
	pendingBytes, pendingExists, err := readOutput(i.layout.journalPath)
	if err != nil {
		return outputBaseline{}, err
	}
	if !pendingExists {
		return outputBaseline{previous: previous, virtual: map[string][]byte{}}, nil
	}
	if check {
		return outputBaseline{}, fmt.Errorf("pending publication requires reconciliation; check mode never repairs it")
	}
	return i.readPendingBaseline(pendingBytes, outputSnapshot{previous, manifestExists})
}

func (i *publicationInventory) parseManifest(data []byte) (ownedManifest, error) {
	old := ownedManifest{Files: []ownedEntry{}}
	if len(data) == 0 {
		return old, nil
	}
	if err := decodeOwned(data, &old); err != nil {
		return old, fmt.Errorf("invalid ownership manifest: %w", err)
	}
	if !i.matchesScope(old) {
		return old, fmt.Errorf("output root belongs to a different profile/package/build scope")
	}
	return old, i.addManifestPaths(old.Files)
}

func (i *publicationInventory) matchesScope(old ownedManifest) bool {
	return old.Format == outputFormat && old.Owner == i.next.Owner && old.Scope == i.next.Scope
}

func (i *publicationInventory) addManifestPaths(entries []ownedEntry) error {
	seen := map[string]bool{}
	for _, entry := range entries {
		path, err := i.layout.destination(entry)
		if err != nil {
			return err
		}
		folded := strings.ToLower(path)
		if seen[folded] || len(entry.Hash) != 64 {
			return fmt.Errorf("invalid or duplicate manifest entry %q", entry.Path)
		}
		seen[folded] = true
		i.physicalFiles = append(i.physicalFiles, path)
	}
	return nil
}

func (i *publicationInventory) readPendingBaseline(data []byte, current outputSnapshot) (outputBaseline, error) {
	var pending pendingPlan
	if err := decodeOwned(data, &pending); err != nil {
		return outputBaseline{}, fmt.Errorf("invalid pending publication: %w", err)
	}
	if pending.Format != outputFormat {
		return outputBaseline{}, fmt.Errorf("unsupported pending publication")
	}
	before, err := i.parseManifest(pending.Before)
	if err != nil {
		return outputBaseline{}, err
	}
	after, err := i.parseManifest(pending.After)
	if err != nil {
		return outputBaseline{}, err
	}
	if !current.matches(pending.Before, pending.After) {
		return outputBaseline{}, fmt.Errorf("manifest changed during pending publication")
	}
	entriesBefore, entriesAfter := indexOwnedEntries(before.Files), indexOwnedEntries(after.Files)
	base := outputBaseline{previous: pending.Before, pending: &pending, virtual: map[string][]byte{}}
	for _, change := range pending.Changes {
		identity := change.Entry.key()
		hashes := journalHashes{before: entriesBefore[identity].Hash, after: entriesAfter[identity].Hash}
		if err := i.verifyPendingChange(base.virtual, change, hashes); err != nil {
			return outputBaseline{}, err
		}
	}
	return base, nil
}

type journalHashes struct{ before, after string }

func (i *publicationInventory) verifyPendingChange(virtual map[string][]byte, change pendingChange, hashes journalHashes) error {
	path, err := i.layout.destination(change.Entry)
	if err != nil {
		return err
	}
	i.physicalFiles = append(i.physicalFiles, path)
	identity := change.Entry.key()
	if _, duplicate := virtual[identity]; duplicate {
		return fmt.Errorf("duplicate pending path")
	}
	if !matchesJournalHash(change.Entry.Root, change.Before, hashes.before) ||
		!matchesJournalHash(change.Entry.Root, change.After, hashes.after) {
		return fmt.Errorf("pending ownership/hash mismatch: %s", path)
	}
	current, exists, err := readOutput(path)
	if err != nil {
		return err
	}
	if !(outputSnapshot{current, exists}).matches(change.Before, change.After) {
		return fmt.Errorf("%s: edited during pending publication; preserve journal and restore owned bytes", path)
	}
	virtual[identity] = change.Before
	return nil
}

func matchesJournalHash(root string, data []byte, hash string) bool {
	if data == nil && hash == "" {
		return true
	}
	return ownedArtifact(root, data) && contentHash(data) == hash
}
