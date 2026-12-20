// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package queries

import (
	"bytes"
	"encoding/json"
	"reflect"
	"strings"

	"github.com/cratis/arc.go/serialization"
)

type collectionIdentity struct {
	itemType reflect.Type
	get      func(any) (any, error)
}
type collectionShape struct {
	typ      reflect.Type
	identity *collectionIdentity
}
type frozenItem struct {
	key  string
	json json.RawMessage
}
type collectionSnapshot struct {
	items []frozenItem
	// bytes includes serialized identities/items and conservative indexing overhead.
	bytes int64
	hints collectionHints
}

func compileCollection(t reflect.Type, explicit *collectionIdentity) (*collectionShape, error) {
	if t.Kind() != reflect.Slice && t.Kind() != reflect.Array {
		if explicit != nil {
			return nil, ErrResponseType
		}
		return nil, nil
	}
	item := t.Elem()
	shape := &collectionShape{typ: t, identity: explicit}
	if explicit == nil {
		shape.identity = findCollectionIdentity(item)
		return shape, nil
	}
	if explicit.itemType != item {
		return nil, ErrResponseType
	}
	return shape, nil
}

func findCollectionIdentity(item reflect.Type) *collectionIdentity {
	base := item
	if base.Kind() == reflect.Pointer {
		base = base.Elem()
	}
	if base.Kind() != reflect.Struct {
		return nil
	}
	for _, field := range reflect.VisibleFields(base) {
		if field.PkgPath != "" || !strings.EqualFold(field.Name, "id") {
			continue
		}
		index := append([]int{}, field.Index...)
		return &collectionIdentity{itemType: item, get: func(value any) (any, error) {
			return readCollectionIdentity(value, index), nil
		}}
	}
	return nil
}

func readCollectionIdentity(value any, index []int) any {
	v := reflect.ValueOf(value)
	if nilValue(value) {
		return nil
	}
	if v.Kind() == reflect.Pointer {
		v = v.Elem()
	}
	for _, i := range index {
		if v.Kind() == reflect.Pointer {
			if v.IsNil() {
				return nil
			}
			v = v.Elem()
		}
		v = v.Field(i)
	}
	return v.Interface()
}

func identityKey(value any) (string, error) {
	if nilValue(value) {
		return "", nil
	}
	encoded, err := serialization.Marshal(value)
	if err != nil {
		return "", err
	}
	if bytes.Equal(encoded, []byte("null")) {
		return "", nil
	}
	return string(encoded), nil
}

func (s *collectionShape) freeze(value any) (*collectionSnapshot, error) {
	if value == nil {
		return nil, nil
	}
	v := reflect.ValueOf(value)
	if v.Type() != s.typ {
		return nil, ErrResponseType
	}
	snapshot := &collectionSnapshot{items: make([]frozenItem, 0, v.Len())}
	for i := 0; i < v.Len(); i++ {
		item, err := s.freezeItem(v.Index(i).Interface())
		if err != nil {
			return nil, err
		}
		snapshot.items = append(snapshot.items, item)
		snapshot.bytes += int64(len(item.key)) + int64(len(item.json)) + 128
	}
	return snapshot, nil
}

func (s *collectionShape) freezeItem(item any) (frozenItem, error) {
	encoded, err := serialization.Marshal(item)
	if err != nil {
		return frozenItem{}, err
	}
	key := string(encoded)
	if s.identity == nil {
		return frozenItem{key, encoded}, nil
	}
	id, err := s.identity.get(item)
	if err != nil {
		return frozenItem{}, err
	}
	key, err = identityKey(id)
	if err != nil {
		return frozenItem{}, err
	}
	return frozenItem{key, encoded}, nil
}

func indexItems(s *collectionSnapshot, identity bool) (map[string]json.RawMessage, []string) {
	items := map[string]json.RawMessage{}
	order := []string{}
	if s == nil {
		return items, order
	}
	for _, item := range s.items {
		if identity && item.key == "" {
			continue
		}
		if _, exists := items[item.key]; !exists {
			order = append(order, item.key)
		}
		items[item.key] = item.json // Last duplicate wins; first encounter fixes order.
	}
	return items, order
}

func (s *collectionShape) changes(previous, current *collectionSnapshot) *ChangeSet {
	changes := &ChangeSet{}
	if current == nil {
		return changes
	}
	if previous == nil {
		for _, item := range current.items {
			changes.Added = append(changes.Added, json.RawMessage(bytes.Clone(item.json)))
		}
		return changes
	}
	identity := s.identity != nil
	old, oldOrder := indexItems(previous, identity)
	next, nextOrder := indexItems(current, identity)
	if !identity {
		// Reference JSON-set comparison preserves repeated additions/removals.
		changes.Added = appendMissingItems(changes.Added, current.items, old)
		changes.Removed = appendMissingItems(changes.Removed, previous.items, next)
		return changes
	}
	addIdentityUpdates(changes, nextOrder, old, next)
	addIdentityRemovals(changes, oldOrder, old, next)
	return changes
}

func appendMissingItems(result []any, items []frozenItem, other map[string]json.RawMessage) []any {
	for _, item := range items {
		if _, exists := other[item.key]; !exists {
			result = append(result, json.RawMessage(bytes.Clone(item.json)))
		}
	}
	return result
}

func addIdentityUpdates(changes *ChangeSet, nextOrder []string, old, next map[string]json.RawMessage) {
	for _, key := range nextOrder {
		before, exists := old[key]
		if !exists {
			changes.Added = append(changes.Added, json.RawMessage(bytes.Clone(next[key])))
		} else if !bytes.Equal(before, next[key]) {
			changes.Replaced = append(changes.Replaced, json.RawMessage(bytes.Clone(next[key])))
		}
	}
}

func addIdentityRemovals(changes *ChangeSet, oldOrder []string, old, next map[string]json.RawMessage) {
	for _, key := range oldOrder {
		if _, exists := next[key]; !exists {
			changes.Removed = append(changes.Removed, json.RawMessage(bytes.Clone(old[key])))
		}
	}
}

// ComputeChanges freezes both snapshots through the Arc codec and computes item
// additions, replacements, and removals. A nil previous slice is the initial
// snapshot (all current items are added). ID/Id exported members select identity
// comparison; otherwise JSON-set comparison produces no replacements. Later
// duplicate IDs use the last value in first-encounter order; null IDs are skipped.
// Returned items are immutable serialized values, not aliases of either input.
func ComputeChanges[T any](previous, current []T) (*ChangeSet, error) {
	shape, err := compileCollection(reflect.TypeFor[[]T](), nil)
	if err != nil {
		return nil, err
	}
	next, err := shape.freeze(current)
	if err != nil {
		return nil, err
	}
	var old *collectionSnapshot
	if previous != nil {
		old, err = shape.freeze(previous)
		if err != nil {
			return nil, err
		}
	}
	return shape.changes(old, next), nil
}

// knownChanges uses hints only on delivered source continuity and only when their
// resolved result equals the independently computed intercepted diff. This is
// intentionally conservative: transformations and malformed hints cannot drop data.
func (s *collectionShape) knownChanges(previous, current *collectionSnapshot) *ChangeSet {
	ordinary := s.changes(previous, current)
	if previous == nil || s.identity == nil {
		return ordinary
	}
	if !hasContinuousHints(previous, current) {
		return ordinary
	}
	known := changesFromHints(previous, current)
	if known != nil && equalChangeSets(known, ordinary) {
		return known
	}
	return ordinary
}

func hasContinuousHints(previous, current *collectionSnapshot) bool {
	if current.hints.changes == nil || current.hints.generation == "" {
		return false
	}
	if current.hints.generation != previous.hints.generation || current.hints.previous == 0 {
		return false
	}
	if current.hints.previous != previous.hints.version {
		return false
	}
	return current.hints.version > current.hints.previous
}

func changesFromHints(previous, current *collectionSnapshot) *ChangeSet {
	old, _ := indexItems(previous, true)
	next, _ := indexItems(current, true)
	known := &ChangeSet{}
	for _, change := range current.hints.changes {
		key, err := identityKey(change.ID)
		if err != nil || !appendHint(known, change.Kind, key, old, next) {
			return nil
		}
	}
	return known
}

func appendHint(known *ChangeSet, kind CollectionChangeKind, key string, old, next map[string]json.RawMessage) bool {
	switch kind {
	case CollectionAdded:
		appendIndexedItem(&known.Added, next, key)
	case CollectionReplaced:
		appendIndexedItem(&known.Replaced, next, key)
	case CollectionRemoved:
		appendIndexedItem(&known.Removed, old, key)
	default:
		return false
	}
	return true
}

func appendIndexedItem(items *[]any, index map[string]json.RawMessage, key string) {
	if item, ok := index[key]; ok {
		*items = append(*items, json.RawMessage(bytes.Clone(item)))
	}
}

func equalChangeSets(a, b *ChangeSet) bool {
	return equalChangeItems(a.Added, b.Added) && equalChangeItems(a.Replaced, b.Replaced) && equalChangeItems(a.Removed, b.Removed)
}

func equalChangeItems(a, b []any) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if !bytes.Equal(a[i].(json.RawMessage), b[i].(json.RawMessage)) {
			return false
		}
	}
	return true
}
