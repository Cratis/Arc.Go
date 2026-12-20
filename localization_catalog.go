// Copyright (c) Cratis. All rights reserved.
// Licensed under the MIT license. See LICENSE file in the project root for full license information.

package arc

import (
	"context"
	"fmt"
	"maps"
	"strings"

	"github.com/cratis/arc.go/internal/localization"
)

// MessageCatalog maps UI tags to message IDs and their text or templates.
// Arc does not interpret template syntax or supply language packs.
type MessageCatalog map[string]map[string]string

// AddCatalog registers an app or pack catalog before Build. Registration
// copies all entries and rejects overlapping language/ID pairs atomically.
func (b *Builder) AddCatalog(catalog MessageCatalog) error {
	if b.attempted {
		return ErrFrozen
	}
	additions := make(MessageCatalog, len(catalog))
	for tag, entries := range catalog {
		if err := b.stageCatalogLanguage(additions, tag, entries); err != nil {
			return err
		}
	}
	b.mergeCatalog(additions)
	return nil
}

func (b *Builder) stageCatalogLanguage(additions MessageCatalog, tag string, entries map[string]string) error {
	canonical, ok := localization.CanonicalBase(tag)
	key := strings.ToLower(canonical)
	if !ok {
		return fmt.Errorf("%w: invalid catalog language %q", ErrInvalidOptions, tag)
	}
	if additions[key] == nil {
		additions[key] = make(map[string]string, len(entries))
	}
	for id, text := range entries {
		if !b.isNewCatalogMessage(additions, key, id) {
			return fmt.Errorf("%w: empty or duplicate catalog message ID %q for %q", ErrInvalidOptions, id, tag)
		}
		additions[key][id] = text
	}
	return nil
}

func (b *Builder) isNewCatalogMessage(additions MessageCatalog, key, id string) bool {
	_, duplicate := additions[key][id]
	_, registered := b.messageCatalog[key][id]
	if id == "" {
		return false
	}
	return !duplicate && !registered
}

func (b *Builder) mergeCatalog(additions MessageCatalog) {
	if b.messageCatalog == nil {
		b.messageCatalog = make(MessageCatalog)
	}
	for tag, entries := range additions {
		if b.messageCatalog[tag] == nil {
			b.messageCatalog[tag] = entries
			continue
		}
		maps.Copy(b.messageCatalog[tag], entries)
	}
}

// Message looks up a registered ID using the configured language policy, then
// the default. Without a policy, it looks up the context tag directly.
// Concurrent lookups are safe; Arc never mutates the catalog after Build.
func (a *Application) Message(ctx context.Context, id string) (string, bool) {
	tag := UILanguage(ctx)
	if a.localization != nil {
		policy := a.localization.policy
		tag = policy.MatchAvailable(tag, func(base string) bool {
			_, found := a.messageCatalog[base][id]
			return found
		})
		if tag == "" {
			tag = policy.Default
		}
	}
	text, found := a.messageCatalog[strings.ToLower(tag)][id]
	return text, found
}
